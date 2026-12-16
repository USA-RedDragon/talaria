// Building blocks of the managed-policy Chrome fixture (CI only; see managed.mjs).
// Pure helpers are exported so managed_test.mjs can exercise them without a browser.
import crypto from "node:crypto";
import fs from "node:fs";
import https from "node:https";
import path from "node:path";
import zlib from "node:zlib";

// ---- extension ID --------------------------------------------------------------------------

export function spkiOf(publicKey) {
  return publicKey.export({ type: "spki", format: "der" });
}

// Chrome's extension ID: first 16 bytes of SHA-256(SPKI DER), hex digits shifted to a-p.
export function extensionId(spki) {
  const hex = crypto.createHash("sha256").update(spki).digest("hex").slice(0, 32);
  return [...hex].map(c => String.fromCharCode("a".charCodeAt(0) + parseInt(c, 16))).join("");
}

// ---- ZIP (stored directory tree, deflate) ---------------------------------------------------

function listFiles(dir, base = dir, out = []) {
  for (const e of fs.readdirSync(dir, { withFileTypes: true }).sort((a, b) => (a.name < b.name ? -1 : 1))) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) listFiles(p, base, out);
    else if (e.isFile()) out.push([path.relative(base, p).split(path.sep).join("/"), p]);
  }
  return out;
}

export function zipDir(dir) {
  const locals = [];
  const centrals = [];
  let offset = 0;
  const entries = listFiles(dir);
  if (entries.length === 0) throw new Error(`no files under ${dir}`);
  for (const [name, file] of entries) {
    const data = fs.readFileSync(file);
    const comp = zlib.deflateRawSync(data);
    const nameBuf = Buffer.from(name);
    const crc = zlib.crc32(data);
    const lh = Buffer.alloc(30);
    lh.writeUInt32LE(0x04034b50, 0);
    lh.writeUInt16LE(20, 4); // version needed
    lh.writeUInt16LE(0x0800, 6); // UTF-8 names
    lh.writeUInt16LE(8, 8); // deflate
    lh.writeUInt16LE(0, 10); // time
    lh.writeUInt16LE(0x21, 12); // date: 1980-01-01
    lh.writeUInt32LE(crc, 14);
    lh.writeUInt32LE(comp.length, 18);
    lh.writeUInt32LE(data.length, 22);
    lh.writeUInt16LE(nameBuf.length, 26);
    lh.writeUInt16LE(0, 28);
    locals.push(lh, nameBuf, comp);
    const ch = Buffer.alloc(46);
    ch.writeUInt32LE(0x02014b50, 0);
    ch.writeUInt16LE(20, 4);
    ch.writeUInt16LE(20, 6);
    ch.writeUInt16LE(0x0800, 8);
    ch.writeUInt16LE(8, 10);
    ch.writeUInt16LE(0, 12);
    ch.writeUInt16LE(0x21, 14);
    ch.writeUInt32LE(crc, 16);
    ch.writeUInt32LE(comp.length, 20);
    ch.writeUInt32LE(data.length, 24);
    ch.writeUInt16LE(nameBuf.length, 28);
    ch.writeUInt32LE(offset, 42);
    centrals.push(ch, nameBuf);
    offset += lh.length + nameBuf.length + comp.length;
  }
  const central = Buffer.concat(centrals);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(entries.length, 8);
  end.writeUInt16LE(entries.length, 10);
  end.writeUInt32LE(central.length, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...locals, central, end]);
}

// ---- CRX3 ----------------------------------------------------------------------------------

function varint(n) {
  const out = [];
  while (n > 0x7f) {
    out.push((n & 0x7f) | 0x80);
    n = Math.floor(n / 128);
  }
  out.push(n);
  return Buffer.from(out);
}

// Length-delimited protobuf field.
function field(num, buf) {
  return Buffer.concat([varint((num << 3) | 2), varint(buf.length), buf]);
}

export function packCrx3(zip, privateKey) {
  const spki = spkiOf(crypto.createPublicKey(privateKey));
  const crxId = crypto.createHash("sha256").update(spki).digest().subarray(0, 16);
  const signedHeader = field(1, crxId); // SignedData { crx_id }
  const lenLE = Buffer.alloc(4);
  lenLE.writeUInt32LE(signedHeader.length);
  const toSign = Buffer.concat([Buffer.from("CRX3 SignedData\0"), lenLE, signedHeader, zip]);
  const signature = crypto.sign("sha256", toSign, privateKey); // RSASSA-PKCS1-v1_5
  const proof = Buffer.concat([field(1, spki), field(2, signature)]);
  const header = Buffer.concat([field(2, proof), field(10000, signedHeader)]);
  const pre = Buffer.alloc(12);
  pre.write("Cr24", 0, "latin1");
  pre.writeUInt32LE(3, 4);
  pre.writeUInt32LE(header.length, 8);
  return Buffer.concat([pre, header, zip]);
}

// Parse a CRX3 file back: used by the unit tests as an independent reader of packCrx3.
export function readCrx3(buf) {
  if (buf.toString("latin1", 0, 4) !== "Cr24" || buf.readUInt32LE(4) !== 3) throw new Error("not CRX3");
  const hlen = buf.readUInt32LE(8);
  const header = buf.subarray(12, 12 + hlen);
  const zip = buf.subarray(12 + hlen);
  const fields = (b) => {
    const out = [];
    let i = 0;
    while (i < b.length) {
      let tag = 0, shift = 0;
      while (b[i] & 0x80) { tag |= (b[i++] & 0x7f) << shift; shift += 7; }
      tag |= b[i++] << shift;
      let len = 0; shift = 0;
      while (b[i] & 0x80) { len += (b[i++] & 0x7f) * 2 ** shift; shift += 7; }
      len += b[i++] * 2 ** shift;
      out.push([tag >> 3, b.subarray(i, i + len)]);
      i += len;
    }
    return out;
  };
  const top = fields(header);
  const proof = fields(top.find(([n]) => n === 2)[1]);
  return {
    zip,
    signedHeader: top.find(([n]) => n === 10000)[1],
    spki: proof.find(([n]) => n === 1)[1],
    signature: proof.find(([n]) => n === 2)[1],
  };
}

// ---- gupdate XML ---------------------------------------------------------------------------

export function updateXml(id, version, codebase) {
  return `<?xml version='1.0' encoding='UTF-8'?>
<gupdate xmlns='http://www.google.com/update2/response' protocol='2.0'>
  <app appid='${id}'>
    <updatecheck codebase='${codebase}' version='${version}' />
  </app>
</gupdate>
`;
}

// ---- policy documents ----------------------------------------------------------------------

export function policyValues(id, updateUrl, caDerB64, osName) {
  return {
    // Chrome defaults to denying debugger attachment to policy workers.
    // Only the disposable Linux runner inspects the worker to prove getSelf.
    ...(osName === "linux" ? { DeveloperToolsAvailability: 1 } : {}),
    ExtensionInstallForcelist: [`${id};${updateUrl}`],
    CACertificates: [caDerB64],
  };
}

export const LINUX_POLICY_DIR = "/etc/opt/chrome/policies/managed";
export const LINUX_POLICY_FILE = `${LINUX_POLICY_DIR}/talaria-managed-test.json`;
export const MAC_PLIST = "/Library/Managed Preferences/com.google.Chrome";
export const WIN_KEY = "HKLM\\SOFTWARE\\Policies\\Google\\Chrome";

// ---- fixture HTTPS server ------------------------------------------------------------------

export function startServer({ root, id, port = 0, tls, versions }) {
  const state = { served: versions[0], log: [], tlsErrors: [] };
  const crxDir = path.join(root, "crx");
  const base = () => `https://localhost:${server.address().port}`;
  const server = https.createServer({ key: tls.key, cert: tls.cert }, (req, res) => {
    const url = new URL(req.url, "https://localhost");
    const entry = { method: req.method, path: url.pathname, at: new Date().toISOString() };
    state.log.push(entry);
    const send = (code, type, body) => {
      entry.status = code;
      res.writeHead(code, { "content-type": type, "cache-control": "no-store" });
      res.end(body);
    };
    if (req.method === "GET" && url.pathname === "/updates.xml") {
      return send(200, "text/xml", updateXml(id, state.served, `${base()}/crx/${state.served}.crx`));
    }
    const m = /^\/crx\/(\d+\.\d+\.\d+)\.crx$/.exec(url.pathname);
    if (req.method === "GET" && m) {
      const file = path.join(crxDir, `${m[1]}.crx`);
      if (!fs.existsSync(file)) return send(404, "text/plain", "no such crx\n");
      return send(200, "application/x-chrome-extension", fs.readFileSync(file));
    }
    if (req.method === "POST" && url.pathname === "/upgrade") {
      req.resume();
      state.served = versions[versions.length - 1];
      return send(200, "application/json", JSON.stringify({ version: state.served }));
    }
    if (req.method === "GET" && url.pathname === "/state") {
      return send(200, "application/json", JSON.stringify({ served: state.served, id, requests: state.log, tlsErrors: state.tlsErrors }));
    }
    return send(404, "text/plain", "not found\n");
  });
  server.on("tlsClientError", (err) => state.tlsErrors.push({ at: new Date().toISOString(), error: String(err.message || err) }));
  return new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(port, "127.0.0.1", () => resolve({ server, state }));
  });
}

// ---- classification of what Chrome reported -------------------------------------------------

// Maps the observations to one verdict. Only an explicit policy refusal is "denied"; a missing
// policy, TLS failure or bad package is its own failing verdict, never a measured refusal.
export function classify(o) {
  const { id, updateUrl, policyLines, internalsText, requests, tlsErrors, adminInstall } = o;
  const lines = policyLines || [];
  const entry = `${id};${updateUrl}`;
  const at = lines.findIndex(l => l.includes("ExtensionInstallForcelist"));
  const section = at < 0 ? "" : lines.slice(at, at + 12).join("\n");
  // The exact value, not just the policy name: another entry or URL must not count.
  if (at < 0 || !lines.slice(at, at + 12).some(l => l.includes(entry))) {
    return { status: "policy-missing", detail: `chrome://policy does not list ExtensionInstallForcelist entry ${entry}` };
  }
  if (section.includes(`"[BLOCKED]${entry}"`)) return { status: "denied", detail: "Chrome marked the exact policy entry [BLOCKED]" };
  if (adminInstall) return { status: "installed" };
  const refusal = /not allowed|is blocked|cannot be installed|not supported on this|not managed|isn.t managed|only (be )?(set|applied|available) on managed/i;
  const internals = internalsText || "";
  const idAt = internals.indexOf(id);
  const instSection = idAt < 0 ? "" : internals.slice(Math.max(0, idAt - 200), idAt + 1500);
  const policyRefusal = refusal.exec(section) || (instSection && /disable_reasons|blocked/i.test(instSection) && refusal.exec(instSection));
  if (policyRefusal) return { status: "denied", detail: policyRefusal[0] };
  if ((tlsErrors || []).length) return { status: "tls", detail: tlsErrors[0].error };
  const fetched = (requests || []).some(r => r.path === "/updates.xml" && r.status === 200);
  if (!fetched) return { status: "tls", detail: `Chrome never fetched ${updateUrl}` };
  const crx = (requests || []).some(r => r.path.startsWith("/crx/") && r.status === 200);
  if (!crx) return { status: "packaging", detail: "Chrome fetched updates.xml but not the CRX" };
  return { status: "packaging", detail: "CRX served but extension not installed and no policy refusal reported" };
}

// ---- guards and machine-change plans (pure, so the tests can inspect every command) --------

// Machine policy may only change on a GitHub-hosted runner, never on a developer or self-hosted box.
export function requireHostedRunner(env) {
  if (env.GITHUB_ACTIONS !== "true" || env.RUNNER_ENVIRONMENT !== "github-hosted") {
    throw new Error("refusing to touch machine state: needs GITHUB_ACTIONS=true and RUNNER_ENVIRONMENT=github-hosted");
  }
}

// root must be a strict descendant of the runner's temp dir.
export function requireUnderTemp(root, temp, platform = process.platform) {
  if (!temp) throw new Error("RUNNER_TEMP is not set");
  const p = platform === "win32" ? path.win32 : path.posix;
  const norm = x => (platform === "win32" ? p.resolve(x).toLowerCase() : p.resolve(x));
  const r = norm(root);
  const t = norm(temp);
  if (!p.isAbsolute(root) || !r.startsWith(t + p.sep) || r === t) throw new Error(`--root ${root} must be inside RUNNER_TEMP ${temp}`);
}

export const POLICY_KEYS = ["ExtensionInstallForcelist", "CACertificates"];

// Commands that report whether any of our policy names already exist; every one must fail
// (non-zero) or prepare refuses to continue, so we never overwrite or later delete foreign values.
export function existenceChecks(osName) {
  if (osName === "linux") return [{ path: LINUX_POLICY_FILE }];
  if (osName === "darwin") return POLICY_KEYS.map(k => ({ cmd: "defaults", args: ["read", MAC_PLIST, k] }));
  return POLICY_KEYS.map(k => ({ cmd: "reg", args: ["query", `${WIN_KEY}\\${k}`] }));
}

// Exactly what cleanup may run; nothing here deletes a whole policy tree or plist.
export function removalCommands(osName, fingerprintSha1) {
  if (osName === "linux") return [{ sudo: true, cmd: "rm", args: ["-f", LINUX_POLICY_FILE] }];
  if (osName === "darwin") {
    return [
      ...POLICY_KEYS.map(k => ({ sudo: true, cmd: "defaults", args: ["delete", MAC_PLIST, k] })),
      { sudo: true, cmd: "security", args: ["delete-certificate", "-Z", fingerprintSha1, "/Library/Keychains/System.keychain"] },
    ];
  }
  return [
    ...POLICY_KEYS.map(k => ({ cmd: "reg", args: ["delete", `${WIN_KEY}\\${k}`, "/v", "1", "/f"] })),
    { cmd: "certutil", args: ["-delstore", "Root", fingerprintSha1] },
  ];
}

// Values of the form this test installs: validated before anything is trusted from env.json.
export function validateIdentity(id, updateUrl) {
  if (!/^[a-p]{32}$/.test(id || "")) throw new Error(`invalid extension ID ${id}`);
  if (!/^https:\/\/localhost:[1-9][0-9]{0,4}\/updates\.xml$/.test(updateUrl || "")) throw new Error(`invalid update URL ${updateUrl}`);
}
