// Offline tests of the managed-policy fixture: no browser, no policy, no network beyond loopback.
// Run: node --test internal/browser/managedtest/managed_test.mjs
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import https from "node:https";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { makeTls } from "./managed.mjs";
import {
  LINUX_POLICY_FILE, MAC_PLIST, WIN_KEY, classify, existenceChecks, extensionId, packCrx3, policyValues, readCrx3,
  removalCommands, requireHostedRunner, requireUnderTemp, spkiOf, startServer, updateXml, validateIdentity, zipDir,
} from "./lib.mjs";
import { chromeEnv } from "./managed.mjs";

function tmp() {
  return fs.mkdtempSync(path.join(os.tmpdir(), "managedtest-"));
}

test("extension id maps SHA-256 of the SPKI to letters a-p", () => {
  // sha256("") starts e3b0c44298fc1c149afbf4c8996fb924 (e -> o, 3 -> d, b -> l, 0 -> a ...).
  assert.equal(extensionId(Buffer.alloc(0)), "odlameecjipmbmbejkplpemijjgpljce");
  assert.match(extensionId(Buffer.from("x")), /^[a-p]{32}$/);
});

test("zip is readable by an independent reader", () => {
  const d = tmp();
  fs.mkdirSync(path.join(d, "sub"));
  fs.writeFileSync(path.join(d, "manifest.json"), "{\"a\":1}");
  fs.writeFileSync(path.join(d, "sub", "b.js"), "x".repeat(5000));
  const z = path.join(tmp(), "t.zip");
  fs.writeFileSync(z, zipDir(d));
  const out = execFileSync("python3", ["-I", "-c",
    "import sys,zipfile; z=zipfile.ZipFile(sys.argv[1]); assert z.testzip() is None; print(sorted(z.namelist()), len(z.read('sub/b.js')))", z], { encoding: "utf8" });
  assert.equal(out.trim(), "['manifest.json', 'sub/b.js'] 5000");
});

test("crx3 carries a valid signature over header and zip, and the ID derives from its key", () => {
  const d = tmp();
  fs.writeFileSync(path.join(d, "manifest.json"), "{}");
  const { privateKey, publicKey } = crypto.generateKeyPairSync("rsa", { modulusLength: 2048 });
  const zip = zipDir(d);
  const crx = packCrx3(zip, privateKey);
  const r = readCrx3(crx);
  assert.deepEqual(r.zip, zip);
  assert.deepEqual(r.spki, spkiOf(publicKey));
  const lenLE = Buffer.alloc(4);
  lenLE.writeUInt32LE(r.signedHeader.length);
  const signed = Buffer.concat([Buffer.from("CRX3 SignedData\0"), lenLE, r.signedHeader, zip]);
  assert.ok(crypto.verify("sha256", signed, publicKey, r.signature));
  // crx_id inside the signed header is the first 16 bytes of the key hash.
  assert.deepEqual(r.signedHeader.subarray(2), crypto.createHash("sha256").update(r.spki).digest().subarray(0, 16));
  // Tampered zip must not verify.
  const bad = Buffer.concat([Buffer.from("CRX3 SignedData\0"), lenLE, r.signedHeader, Buffer.concat([zip, Buffer.from("x")])]);
  assert.ok(!crypto.verify("sha256", bad, publicKey, r.signature));
});

test("update xml and policy documents", () => {
  const id = "a".repeat(32);
  const xml = updateXml(id, "1.0.1", "https://localhost:1/crx/1.0.1.crx");
  assert.match(xml, /appid='a{32}'/);
  assert.match(xml, /version='1\.0\.1'/);
  const p = policyValues(id, "https://localhost:1/updates.xml", "QUJD");
  assert.deepEqual(p.ExtensionInstallForcelist, [`${id};https://localhost:1/updates.xml`]);
  assert.deepEqual(p.CACertificates, ["QUJD"]);
  assert.equal(p.DeveloperToolsAvailability, undefined);
  assert.equal(policyValues(id, "https://localhost:1/updates.xml", "QUJD", "linux").DeveloperToolsAvailability, 1);
});

function get(port, ca, p, method = "GET") {
  return new Promise((res, rej) => {
    const r = https.request({ host: "127.0.0.1", servername: "localhost", port, path: p, method, ca, headers: { host: `localhost:${port}` } }, resp => {
      const chunks = [];
      resp.on("data", c => chunks.push(c));
      resp.on("end", () => res({ status: resp.statusCode, type: resp.headers["content-type"], body: Buffer.concat(chunks) }));
    });
    r.on("error", rej);
    r.end();
  });
}

test("fixture server: trusted TLS, update, crx, upgrade, state, and untrusted clients are logged", async () => {
  const root = tmp();
  makeTls(path.join(root, "tls"));
  fs.mkdirSync(path.join(root, "crx"));
  fs.writeFileSync(path.join(root, "crx", "1.0.0.crx"), "one");
  fs.writeFileSync(path.join(root, "crx", "1.0.1.crx"), "two");
  const id = "b".repeat(32);
  const tls = { key: fs.readFileSync(path.join(root, "tls", "leaf.key")), cert: fs.readFileSync(path.join(root, "tls", "leaf.pem")) };
  const { server, state } = await startServer({ root, id, tls, versions: ["1.0.0", "1.0.1"] });
  const port = server.address().port;
  const ca = fs.readFileSync(path.join(root, "tls", "ca.pem"));
  try {
    let r = await get(port, ca, "/updates.xml");
    assert.equal(r.status, 200);
    assert.match(r.body.toString(), /version='1\.0\.0'/);
    r = await get(port, ca, "/crx/1.0.0.crx");
    assert.equal(r.type, "application/x-chrome-extension");
    assert.equal(r.body.toString(), "one");
    assert.equal((await get(port, ca, "/upgrade")).status, 404);
    r = await get(port, ca, "/upgrade", "POST");
    assert.equal(JSON.parse(r.body).version, "1.0.1");
    assert.match((await get(port, ca, "/updates.xml")).body.toString(), /version='1\.0\.1'/);
    assert.equal(JSON.parse((await get(port, ca, "/state")).body).served, "1.0.1");
    // A client that does not trust the CA fails and the server records the TLS error.
    await assert.rejects(get(port, undefined, "/updates.xml"));
    for (let i = 0; i < 50 && state.tlsErrors.length === 0; i++) await new Promise(r2 => setTimeout(r2, 20));
    assert.ok(state.tlsErrors.length > 0, "TLS error from the untrusting client is recorded");
    assert.ok(state.log.some(e => e.path === "/crx/1.0.0.crx" && e.status === 200));
  } finally {
    server.close();
  }
});

const id = "c".repeat(32);
const base = { id, updateUrl: "https://localhost:1/updates.xml", requests: [], tlsErrors: [], adminInstall: false };

test("classify: Chrome prefixes an unmanaged off-store entry with [BLOCKED]", () => {
  const policyLines = ["ExtensionInstallForcelist", JSON.stringify([`[BLOCKED]${id};${base.updateUrl}`]), "Platform", "Machine", "Mandatory", "Error, Warning"];
  assert.equal(classify({ ...base, policyLines }).status, "denied");
  assert.equal(classify({ ...base, policyLines, id: "a".repeat(32) }).status, "policy-missing");
});

test("classify: missing policy is its own failing verdict, never a refusal", () => {
  const v = classify({ ...base, policyLines: ["ExtensionInstallBlocklist", "*"], internalsText: "" });
  assert.equal(v.status, "policy-missing");
});

test("classify: admin install wins; explicit refusal is denied; TLS and packaging are distinct", () => {
  const listed = ["ExtensionInstallForcelist", `${id};https://localhost:1/updates.xml`, "Status", "OK"];
  // A different ID or URL under the same policy name is not our entry.
  assert.equal(classify({ ...base, policyLines: ["ExtensionInstallForcelist", `${id};https://localhost:2/updates.xml`], adminInstall: true }).status, "policy-missing");
  assert.equal(classify({ ...base, policyLines: ["ExtensionInstallForcelist", `${"d".repeat(32)};https://localhost:1/updates.xml`], adminInstall: true }).status, "policy-missing");
  assert.equal(classify({ ...base, policyLines: listed, adminInstall: true }).status, "installed");
  const refused = ["ExtensionInstallForcelist", `${id};https://localhost:1/updates.xml`, "Error", "Extension is not allowed to be installed from this source"];
  assert.equal(classify({ ...base, policyLines: refused }).status, "denied");
  assert.equal(classify({ ...base, policyLines: listed, tlsErrors: [{ error: "bad certificate" }] }).status, "tls");
  assert.equal(classify({ ...base, policyLines: listed }).status, "tls");
  const fetched = [{ path: "/updates.xml", status: 200 }];
  assert.equal(classify({ ...base, policyLines: listed, requests: fetched }).status, "packaging");
  assert.equal(classify({ ...base, policyLines: listed, requests: [...fetched, { path: "/crx/1.0.0.crx", status: 200 }] }).status, "packaging");
});

test("machine changes need a GitHub-hosted runner, not merely CI", () => {
  assert.throws(() => requireHostedRunner({ CI: "true" }));
  assert.throws(() => requireHostedRunner({ GITHUB_ACTIONS: "true" }));
  assert.throws(() => requireHostedRunner({ GITHUB_ACTIONS: "true", RUNNER_ENVIRONMENT: "self-hosted" }));
  assert.throws(() => requireHostedRunner({ GITHUB_ACTIONS: "false", RUNNER_ENVIRONMENT: "github-hosted" }));
  requireHostedRunner({ GITHUB_ACTIONS: "true", RUNNER_ENVIRONMENT: "github-hosted" });
});

test("the root must be strictly inside RUNNER_TEMP", () => {
  requireUnderTemp("/home/runner/work/_temp/managed", "/home/runner/work/_temp", "linux");
  assert.throws(() => requireUnderTemp("/home/runner/work/_temp", "/home/runner/work/_temp", "linux"));
  assert.throws(() => requireUnderTemp("/home/runner/work/_temp/../x", "/home/runner/work/_temp", "linux"));
  assert.throws(() => requireUnderTemp("/home/runner/work/_tempx/m", "/home/runner/work/_temp", "linux"));
  assert.throws(() => requireUnderTemp("/home/runner/work/_temp/m", "", "linux"));
  requireUnderTemp("D:\\a\\_temp/managed", "D:\\a\\_temp", "win32");
  requireUnderTemp("d:\\A\\_TEMP\\managed", "D:\\a\\_temp", "win32");
  assert.throws(() => requireUnderTemp("C:\\Windows", "D:\\a\\_temp", "win32"));
});

test("cleanup commands remove only this test's values and never whole policy trees", () => {
  const all = ["linux", "darwin", "win32"].flatMap(o => removalCommands(o, "AB12").map(c => ({ o, ...c })));
  for (const c of all) {
    assert.notEqual(c.cmd, "killall");
    assert.ok(!(c.cmd === "rm" && c.args.some(a => a.includes(MAC_PLIST))), "plist must not be removed");
    assert.ok(!(c.cmd === "reg" && c.args[1] === WIN_KEY), "the whole policy key must not be deleted");
    if (c.cmd === "reg") assert.deepEqual(c.args.slice(2), ["/v", "1", "/f"]);
    if (c.cmd === "rm") assert.deepEqual(c.args, ["-f", LINUX_POLICY_FILE]);
  }
  assert.deepEqual(removalCommands("darwin", "AB12").filter(c => c.cmd === "defaults").map(c => c.args[2]), ["ExtensionInstallForcelist", "CACertificates"]);
  assert.deepEqual(removalCommands("win32", "AB12").filter(c => c.cmd === "reg").map(c => c.args[1]),
    [`${WIN_KEY}\\ExtensionInstallForcelist`, `${WIN_KEY}\\CACertificates`]);
  assert.deepEqual(removalCommands("win32", "AB12").at(-1), { cmd: "certutil", args: ["-delstore", "Root", "AB12"] });
});

test("prepare refuses to start over foreign policy", () => {
  assert.deepEqual(existenceChecks("linux"), [{ path: LINUX_POLICY_FILE }]);
  assert.equal(existenceChecks("darwin").length, 2);
  assert.equal(existenceChecks("win32").length, 2);
});

test("identity must be an exact ID and loopback https update URL", () => {
  validateIdentity("a".repeat(32), "https://localhost:8443/updates.xml");
  for (const [i, u] of [["a".repeat(31), "https://localhost:1/updates.xml"], ["q".repeat(32), "https://localhost:1/updates.xml"],
    ["a".repeat(32), "http://localhost:1/updates.xml"], ["a".repeat(32), "https://example.com/updates.xml"],
    ["a".repeat(32), "https://localhost:1/updates.xml?x=1"], ["a".repeat(32), "https://localhost:0/updates.xml"]]) {
    assert.throws(() => validateIdentity(i, u), `${i} ${u}`);
  }
});

test("Chrome runs under the private HOME and XDG directories", () => {
  const home = path.join(tmp(), "home");
  const e = chromeEnv({ TALARIA_MANAGED_HOME: home }, { HOME: "/home/runner", XDG_CONFIG_HOME: "/home/runner/.config", PATH: "/bin" });
  assert.equal(e.HOME, home);
  for (const k of ["XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"]) {
    assert.ok(e[k].startsWith(home + path.sep), k);
    assert.ok(fs.statSync(e[k]).isDirectory());
  }
  assert.equal(e.PATH, "/bin");
});
