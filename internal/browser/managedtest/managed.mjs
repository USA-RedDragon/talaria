#!/usr/bin/env node
// Managed-policy Chrome fixture for CI (.github/workflows/firefox-e2e.yaml). It force-installs a
// self-hosted CRX through the OS's machine policy, serves it and its upgrade over trusted
// loopback TLS and reads what branded Chrome reports. It changes root-owned policy, so it is
// for disposable GitHub runners only; the CI workflow is the only caller.
//
// Every command that touches machine state first requires GITHUB_ACTIONS=true and
// RUNNER_ENVIRONMENT=github-hosted, and --root inside RUNNER_TEMP.
//   managed.mjs prepare --root ABS --repo ABS --os linux|darwin|win32
//   managed.mjs github-env --root ABS         (append env.json to $GITHUB_ENV)
//   managed.mjs serve   --root ABS            (internal: the detached fixture server)
//   managed.mjs observe --root ABS --expect installed|report [--timeout S]   (launch Chrome, diagnose)
//   managed.mjs diagnose --root ABS --port N [--require-installed]           (an already running Chrome)
//   managed.mjs cleanup --root ABS
import { execFileSync, spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import process from "node:process";
import { fileURLToPath } from "node:url";
import {
  LINUX_POLICY_DIR, LINUX_POLICY_FILE, MAC_PLIST, WIN_KEY, classify, existenceChecks, extensionId, packCrx3,
  policyValues, removalCommands, requireHostedRunner, requireUnderTemp, spkiOf, startServer,
  validateIdentity, zipDir,
} from "./lib.mjs";

const VERSIONS = ["1.0.0", "1.0.1"];

function die(msg) {
  console.error(`managed: ${msg}`);
  process.exit(1);
}

function args(argv) {
  const out = {};
  for (let i = 0; i < argv.length; i++) {
    if (!argv[i].startsWith("--")) die(`unexpected argument ${argv[i]}`);
    const k = argv[i].slice(2);
    const next = argv[i + 1];
    if (next === undefined || next.startsWith("--")) out[k] = true;
    else { out[k] = next; i++; }
  }
  return out;
}

function need(a, k) {
  if (typeof a[k] !== "string" || !a[k]) die(`--${k} is required`);
  return a[k];
}

function absolute(p, what) {
  if (!path.isAbsolute(p)) die(`${what} must be absolute: ${p}`);
  return p;
}

function run(cmd, argv, opts = {}) {
  return execFileSync(cmd, argv, { encoding: "utf8", stdio: ["ignore", "pipe", "inherit"], ...opts });
}

function sudo(cmd, argv, opts = {}) {
  return run("sudo", ["-n", cmd, ...argv], opts);
}

function guard(root) {
  try {
    requireHostedRunner(process.env);
    requireUnderTemp(root, process.env.RUNNER_TEMP);
  } catch (e) { die(e.message); }
}

const sleep = ms => new Promise(r => setTimeout(r, ms));

// ---- certificates (openssl) ------------------------------------------------------------------

function opensslBin() {
  // Apple's LibreSSL does not reliably emit the requested X.509 v3 CA
  // extensions. Use the runner's OpenSSL 3 for the test and the installer.
  if (process.platform === "darwin") return path.join(run("brew", ["--prefix", "openssl@3"]).trim(), "bin", "openssl");
  if (process.platform !== "win32") return "openssl";
  for (const p of ["C:\\Program Files\\Git\\usr\\bin\\openssl.exe", "C:\\Program Files\\Git\\mingw64\\bin\\openssl.exe", "C:\\Program Files\\OpenSSL-Win64\\bin\\openssl.exe", "C:\\Program Files\\OpenSSL\\bin\\openssl.exe"]) {
    if (fs.existsSync(p)) return p;
  }
  return "openssl";
}

export function makeTls(dir) {
  fs.mkdirSync(dir, { recursive: true });
  const o = (...a) => run(opensslBin(), a, { cwd: dir });
  fs.writeFileSync(path.join(dir, "leaf.ext"),
    "basicConstraints=CA:FALSE\nkeyUsage=digitalSignature\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:localhost,IP:127.0.0.1\n");
  o("ecparam", "-name", "prime256v1", "-genkey", "-noout", "-out", "ca.key");
  o("req", "-x509", "-new", "-key", "ca.key", "-sha256", "-days", "2", "-subj", "/CN=Talaria managed test CA",
    "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "keyUsage=critical,keyCertSign,cRLSign", "-out", "ca.pem");
  o("ecparam", "-name", "prime256v1", "-genkey", "-noout", "-out", "leaf.key");
  o("req", "-new", "-key", "leaf.key", "-subj", "/CN=localhost", "-out", "leaf.csr");
  o("x509", "-req", "-in", "leaf.csr", "-CA", "ca.pem", "-CAkey", "ca.key", "-CAcreateserial", "-days", "2",
    "-sha256", "-extfile", "leaf.ext", "-out", "leaf.pem");
  o("verify", "-CAfile", "ca.pem", "-purpose", "sslserver", "-verify_hostname", "localhost", "leaf.pem");
}

function caDerB64(dir) {
  const pem = fs.readFileSync(path.join(dir, "ca.pem"), "utf8");
  return pem.replace(/-----[A-Z ]+-----/g, "").replace(/\s+/g, "");
}

// ---- OS policy and trust -------------------------------------------------------------------

function fingerprintSha1(caPem) {
  const c = new crypto.X509Certificate(fs.readFileSync(caPem));
  return c.fingerprint.replace(/:/g, "").toUpperCase();
}

function refuseExisting(osName) {
  for (const c of existenceChecks(osName)) {
    if (c.path) {
      if (fs.existsSync(c.path)) die(`${c.path} already exists; refusing to overwrite policy this test did not create`);
      continue;
    }
    let found = true;
    try { execFileSync(c.cmd, c.args, { stdio: "ignore" }); } catch { found = false; }
    if (found) die(`policy already present (${c.cmd} ${c.args.join(" ")}); refusing to overwrite it`);
  }
}

function installPolicy(osName, values, caPem, home) {
  refuseExisting(osName);
  if (osName === "linux") {
    sudo("install", ["-d", "-m", "0755", LINUX_POLICY_DIR]);
    const tmp = path.join(home, "policy.json");
    fs.writeFileSync(tmp, JSON.stringify(values, null, 2));
    sudo("install", ["-m", "0644", "-o", "root", "-g", "root", tmp, LINUX_POLICY_FILE]);
    // Chrome on Linux trusts the NSS database of the HOME it runs with; the caller starts Chrome
    // with HOME=TALARIA_MANAGED_HOME. The CACertificates policy above is belt and braces.
    const db = `sql:${path.join(home, ".pki", "nssdb")}`;
    fs.mkdirSync(path.join(home, ".pki", "nssdb"), { recursive: true });
    run("certutil", ["-N", "-d", db, "--empty-password"]);
    run("certutil", ["-A", "-d", db, "-t", "C,,", "-n", "talaria-managed-ca", "-i", caPem]);
  } else if (osName === "darwin") {
    const plist = `${MAC_PLIST}.plist`;
    // defaults write is asynchronous and cannot create the managed parent.
    sudo("mkdir", ["-p", path.dirname(plist)]);
    if (fs.existsSync(plist)) die("refusing to replace an existing Chrome plist");
    const src = path.join(home, "policy.json");
    fs.writeFileSync(src, JSON.stringify(values));
    run("plutil", ["-convert", "xml1", "-o", `${src}.plist`, src]);
    sudo("install", ["-o", "root", "-g", "wheel", "-m", "0644", `${src}.plist`, plist]);
    sudo("plutil", ["-lint", plist]);
    sudo("security", ["add-trusted-cert", "-d", "-r", "trustRoot", "-k", "/Library/Keychains/System.keychain", caPem]);
  } else if (osName === "win32") {
    for (const [k, v] of Object.entries(values)) {
      v.forEach((item, i) => run("reg", ["add", `${WIN_KEY}\\${k}`, "/v", String(i + 1), "/t", "REG_SZ", "/d", item, "/f"]));
    }
    run("certutil", ["-addstore", "-f", "Root", caPem]);
  } else die(`unsupported OS ${osName}`);
}

function removePolicy(state) {
  for (const c of removalCommands(state.os, state.fingerprint)) {
    try {
      if (c.sudo) sudo(c.cmd, c.args); else run(c.cmd, c.args);
    } catch (e) { console.error(`managed: cleanup: ${c.cmd} ${c.args.join(" ")}: ${e.message}`); }
  }
}

// ---- Chrome ------------------------------------------------------------------------------------

function chromeBinary() {
  let bin = process.env.TALARIA_MANAGED_CHROME;
  if (!bin) {
    if (process.platform === "linux") bin = run("which", ["google-chrome-stable"]).trim();
    else if (process.platform === "darwin") bin = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
    else bin = "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe";
  }
  absolute(bin, "Chrome binary");
  if (!fs.existsSync(bin)) die(`branded Chrome not found at ${bin}`);
  if (process.platform !== "win32") {
    const v = run(bin, ["--version"]).trim();
    if (!/^Google Chrome \d/.test(v) || /Testing|Chromium/.test(v)) die(`not branded Google Chrome: ${v}`);
  }
  return bin;
}

// Minimal CDP client over the browser endpoint (Node >= 22 ships WebSocket).
async function cdpConnect(port) {
  const info = await (await fetch(`http://127.0.0.1:${port}/json/version`)).json();
  const ws = new WebSocket(info.webSocketDebuggerUrl);
  await new Promise((res, rej) => { ws.onopen = res; ws.onerror = () => rej(new Error("CDP websocket failed")); });
  let n = 0;
  const pending = new Map();
  ws.onmessage = ev => {
    const m = JSON.parse(ev.data);
    const p = pending.get(m.id);
    if (!p) return;
    pending.delete(m.id);
    if (m.error) p.rej(new Error(`${m.error.message}`));
    else p.res(m.result);
  };
  const send = (method, params = {}, sessionId) => new Promise((res, rej) => {
    const id = ++n;
    pending.set(id, { res, rej });
    ws.send(JSON.stringify({ id, method, params, sessionId }));
  });
  return { send, close: () => ws.close(), version: info.Browser };
}

const DEEP_TEXT = `(() => {
  const out = [];
  const walk = n => {
    if (n.nodeType === 3) { const t = n.textContent.trim(); if (t) out.push(t); return; }
    if (n.nodeType === 1 && /^(SCRIPT|STYLE)$/.test(n.tagName)) return;
    if (n.shadowRoot) walk(n.shadowRoot);
    for (const c of n.childNodes) walk(c);
  };
  walk(document.documentElement);
  return out;
})()`;

async function pageLines(cdp, url) {
  const { targetId } = await cdp.send("Target.createTarget", { url });
  const { sessionId } = await cdp.send("Target.attachToTarget", { targetId, flatten: true });
  try {
    let lines = [];
    for (let i = 0; i < 20; i++) {
      await sleep(500);
      const r = await cdp.send("Runtime.evaluate", { expression: DEEP_TEXT, returnByValue: true }, sessionId);
      lines = r.result.value || [];
      if (lines.length > 20) break;
    }
    return lines;
  } finally {
    await cdp.send("Target.closeTarget", { targetId }).catch(() => {});
  }
}

async function workerSelf(cdp, id) {
  const { targetInfos } = await cdp.send("Target.getTargets");
  const t = targetInfos.find(x => x.type === "service_worker" && x.url.startsWith(`chrome-extension://${id}/`));
  if (!t) return null;
  const { sessionId } = await cdp.send("Target.attachToTarget", { targetId: t.targetId, flatten: true });
  try {
    const r = await cdp.send("Runtime.evaluate", {
      expression: "chrome.management.getSelf().then(s => ({id: s.id, installType: s.installType, version: s.version, enabled: s.enabled, updateUrl: chrome.runtime.getManifest().update_url}))",
      awaitPromise: true, returnByValue: true,
    }, sessionId);
    if (r.exceptionDetails) throw new Error(`getSelf failed in worker: ${JSON.stringify(r.exceptionDetails)}`);
    return r.result.value;
  } finally {
    await cdp.send("Target.detachFromTarget", { sessionId }).catch(() => {});
  }
}

async function fixtureState(env) {
  const ca = fs.readFileSync(env.TALARIA_MANAGED_CA);
  const { default: https } = await import("node:https");
  const url = new URL(env.TALARIA_UPDATE_URL);
  return new Promise((res, rej) => {
    https.get({ host: "127.0.0.1", servername: "localhost", port: url.port, path: "/state", ca, headers: { host: `localhost:${url.port}` } }, r => {
      let b = "";
      r.on("data", d => (b += d));
      r.on("end", () => { try { res(JSON.parse(b)); } catch (e) { rej(e); } });
    }).on("error", rej);
  });
}

// The worker must be our exact extension, policy-installed, with the exact update URL in its manifest.
function isAdmin(self, env) {
  return !!self && self.installType === "admin" && self.id === env.TALARIA_MANAGED_ID && self.updateUrl === env.TALARIA_UPDATE_URL;
}

async function diagnose(env, port, { requireInstalled, self: knownSelf }) {
  const id = env.TALARIA_MANAGED_ID;
  try { validateIdentity(id, env.TALARIA_UPDATE_URL); } catch (e) { die(e.message); }
  const cdp = await cdpConnect(port);
  try {
    const policyLines = await pageLines(cdp, "chrome://policy");
    const internalsLines = await pageLines(cdp, "chrome://extensions-internals");
    const self = knownSelf || await workerSelf(cdp, id).catch(e => ({ error: e.message }));
    const st = await fixtureState(env).catch(e => ({ requests: [], tlsErrors: [{ error: `state: ${e.message}` }] }));
    const adminInstall = isAdmin(self, env);
    const verdict = classify({
      id, updateUrl: env.TALARIA_UPDATE_URL, policyLines, internalsText: internalsLines.join("\n"),
      requests: st.requests, tlsErrors: st.tlsErrors, adminInstall,
    });
    if (self?.error) throw new Error(`managed worker inspection: ${self.error}`);
    const report = { browser: cdp.version, verdict, getSelf: self, served: st.served, requests: st.requests, tlsErrors: st.tlsErrors };
    const diagDir = path.join(env.TALARIA_MANAGED_ROOT, "diag");
    fs.mkdirSync(diagDir, { recursive: true });
    fs.writeFileSync(path.join(diagDir, "chrome-policy.txt"), policyLines.join("\n"));
    fs.writeFileSync(path.join(diagDir, "chrome-extensions-internals.txt"), internalsLines.join("\n"));
    fs.writeFileSync(path.join(diagDir, "report.json"), JSON.stringify(report, null, 2));
    return { report, policyLines, internalsLines, ok: verdict.status === "installed" || (!requireInstalled && verdict.status === "denied") };
  } finally {
    cdp.close();
  }
}

function printDiag({ report, policyLines, internalsLines }) {
  const at = policyLines.findIndex(l => l.includes("ExtensionInstallForcelist"));
  console.log("== chrome://policy (ExtensionInstallForcelist) ==");
  console.log(at < 0 ? "(policy not listed)" : policyLines.slice(at, at + 12).join("\n"));
  console.log("== chrome://extensions-internals (our entry) ==");
  const joined = internalsLines.join("\n");
  const i = joined.indexOf(report.getSelf?.id || "");
  console.log(i < 0 || !report.getSelf ? "(not present)" : joined.slice(Math.max(0, i - 100), i + 1200));
  console.log("== report ==");
  console.log(JSON.stringify(report, null, 2));
}

// Private HOME/XDG so Chrome reads the NSS database made in prepare, never the runner user's own.
export function chromeEnv(env, base = process.env) {
  const home = env.TALARIA_MANAGED_HOME;
  const out = { ...base, HOME: home, XDG_CONFIG_HOME: path.join(home, ".config"), XDG_CACHE_HOME: path.join(home, ".cache"), XDG_DATA_HOME: path.join(home, ".local", "share") };
  for (const k of ["XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"]) fs.mkdirSync(out[k], { recursive: true });
  return out;
}

function readEnv(root) {
  const f = path.join(root, "env.json");
  if (!fs.existsSync(f)) die(`${f} missing: run prepare first`);
  return JSON.parse(fs.readFileSync(f, "utf8"));
}

// ---- commands ----------------------------------------------------------------------------------

async function prepare(a) {
  const root = absolute(need(a, "root"), "--root");
  const repo = absolute(need(a, "repo"), "--repo");
  const osName = a.os || process.platform;
  if (!["linux", "darwin", "win32"].includes(osName) && osName !== "windows" && osName !== "macos") die(`unsupported --os ${osName}`);
  const os = { windows: "win32", macos: "darwin" }[osName] || osName;
  if (os !== process.platform) die(`--os ${os} does not match this runner (${process.platform})`);
  guard(root);
  refuseExisting(os);
  fs.mkdirSync(root, { recursive: true });
  const home = path.join(root, "home");
  fs.mkdirSync(home, { recursive: true });

  // Key exists in CI only; the CRX3 proof carries the public key so Chrome derives the ID.
  const { privateKey, publicKey } = crypto.generateKeyPairSync("rsa", { modulusLength: 2048 });
  const id = extensionId(spkiOf(publicKey));
  const tlsDir = path.join(root, "tls");
  makeTls(tlsDir);

  const bin = chromeBinary();
  fs.rmSync(path.join(root, "port"), { force: true });
  const log = fs.openSync(path.join(root, "server.log"), "a");
  const child = spawn(process.execPath, [fileURLToPath(import.meta.url), "serve", "--root", root, "--id", id],
    { detached: true, stdio: ["ignore", log, log] });
  child.unref();
  fs.writeFileSync(path.join(root, "server.pid"), String(child.pid));
  const portFile = path.join(root, "port");
  for (let i = 0; i < 100 && !fs.existsSync(portFile); i++) await sleep(100);
  if (!fs.existsSync(portFile)) die(`fixture server did not start; see ${path.join(root, "server.log")}`);
  const port = fs.readFileSync(portFile, "utf8").trim();
  const updateUrl = `https://localhost:${port}/updates.xml`;

  fs.mkdirSync(path.join(root, "crx"), { recursive: true });
  for (const v of VERSIONS) {
    const out = path.join(root, "ext", v);
    run("go", ["run", "./internal/browser/managedbuild", out, v, updateUrl], { cwd: repo, stdio: ["ignore", "inherit", "inherit"] });
    fs.writeFileSync(path.join(root, "crx", `${v}.crx`), packCrx3(zipDir(out), privateKey));
  }

  installPolicy(os, policyValues(id, updateUrl, caDerB64(tlsDir), os), path.join(tlsDir, "ca.pem"), home);

  fs.writeFileSync(path.join(root, "state.json"), JSON.stringify({ os, fingerprint: fingerprintSha1(path.join(tlsDir, "ca.pem")) }));
  const env = {
    TALARIA_MANAGED_BIN: bin,
    TALARIA_MANAGED_ID: id,
    TALARIA_UPDATE_URL: updateUrl,
    TALARIA_MANAGED_ROOT: root,
    TALARIA_MANAGED_HOME: home,
    TALARIA_MANAGED_VERSION: VERSIONS[0],
    TALARIA_MANAGED_NEXT_VERSION: VERSIONS[1],
    TALARIA_MANAGED_UPGRADE_URL: `https://localhost:${port}/upgrade`,
    TALARIA_MANAGED_STATE_URL: `https://localhost:${port}/state`,
    TALARIA_MANAGED_CA: path.join(tlsDir, "ca.pem"),
    TALARIA_MANAGED_CHROME_ARGS: JSON.stringify(["--no-first-run", "--no-default-browser-check", "--disable-default-apps"]),
  };
  fs.writeFileSync(path.join(root, "env.json"), JSON.stringify(env, null, 2));
  console.log(JSON.stringify(env));
}

async function serve(a) {
  const root = absolute(need(a, "root"), "--root");
  const id = need(a, "id");
  const tls = { key: fs.readFileSync(path.join(root, "tls", "leaf.key")), cert: fs.readFileSync(path.join(root, "tls", "leaf.pem")) };
  const { server } = await startServer({ root, id, tls, versions: VERSIONS });
  fs.writeFileSync(path.join(root, "port"), String(server.address().port));
  console.log(`fixture server on ${server.address().port}`);
}

// Starts branded Chrome on a private profile, waits for the forced install and reports.
async function observe(a) {
  const root = absolute(need(a, "root"), "--root");
  guard(root);
  const env = readEnv(root);
  const expect = a.expect || "installed";
  if (!["installed", "report"].includes(expect)) die("--expect must be installed or report");
  const deadline = Date.now() + 1000 * Number(a.timeout || 240);
  const profile = path.join(root, "observe-profile");
  fs.rmSync(profile, { recursive: true, force: true });
  fs.mkdirSync(profile, { recursive: true });
  const child = spawn(env.TALARIA_MANAGED_BIN, ["--user-data-dir=" + profile, "--remote-debugging-port=0", "--headless=new",
    ...JSON.parse(env.TALARIA_MANAGED_CHROME_ARGS)], { stdio: ["ignore", "inherit", "inherit"], env: chromeEnv(env) });
  let exited = false;
  child.on("exit", () => { exited = true; });
  try {
    const portFile = path.join(profile, "DevToolsActivePort");
    while (!fs.existsSync(portFile)) {
      if (exited || Date.now() > deadline) { child.kill(); die("Chrome did not expose DevTools"); }
      await sleep(200);
    }
    const port = Number(fs.readFileSync(portFile, "utf8").split("\n")[0]);
    const startedAt = Date.now();
    const requireInstalled = expect === "installed";
    const cdp = await cdpConnect(port);
    let last;
    let lastFull = 0;
    try {
      while (true) {
        // The worker target only exists while the worker runs, so poll it cheaply and often.
        const self = await workerSelf(cdp, env.TALARIA_MANAGED_ID).catch(() => null);
        const elapsed = Date.now() - startedAt;
        if (isAdmin(self, env)) {
          last = await diagnose(env, port, { requireInstalled, self });
          break;
        }
        if (Date.now() > deadline || (elapsed > 30000 && Date.now() - lastFull > 30000)) {
          lastFull = Date.now();
          last = await diagnose(env, port, { requireInstalled, self });
          const st = last.report.verdict.status;
          if (st === "denied" || Date.now() > deadline || (st !== "policy-missing" && elapsed > 120000) || (st === "policy-missing" && elapsed > 60000)) break;
        }
        await sleep(2000);
      }
    } finally {
      cdp.close();
    }
    printDiag(last);
    const s = last.report.verdict.status;
    if (s === "installed") return;
    if (s === "denied" && expect === "report") {
      console.log(`managed: measured policy refusal: ${last.report.verdict.detail}`);
      return;
    }
    child.kill();
    die(`install not observed: ${s}: ${last.report.verdict.detail || ""}`);
  } finally {
    child.kill();
  }
}

async function diagnoseCmd(a) {
  const root = absolute(need(a, "root"), "--root");
  guard(root);
  const r = await diagnose(readEnv(root), Number(need(a, "port")), { requireInstalled: !!a["require-installed"] });
  printDiag(r);
  if (!r.ok) die(`verdict ${r.report.verdict.status}: ${r.report.verdict.detail || ""}`);
}

function githubEnv(a) {
  const root = absolute(need(a, "root"), "--root");
  guard(root);
  if (!process.env.GITHUB_ENV) die("GITHUB_ENV is not set");
  const env = readEnv(root);
  fs.appendFileSync(process.env.GITHUB_ENV, Object.entries(env).map(([k, v]) => `${k}=${v}\n`).join(""));
}

// Stops our server and removes exactly the values this run installed (state.json), nothing else.
function cleanup(a) {
  const root = absolute(need(a, "root"), "--root");
  guard(root);
  try {
    process.kill(Number(fs.readFileSync(path.join(root, "server.pid"), "utf8")));
  } catch (e) { console.error(`managed: server: ${e.message}`); }
  const f = path.join(root, "state.json");
  if (!fs.existsSync(f)) { console.error("managed: no state.json: nothing was installed"); return; }
  removePolicy(JSON.parse(fs.readFileSync(f, "utf8")));
}

const [, , cmd, ...rest] = process.argv;
if (process.argv[1] && fileURLToPath(import.meta.url) === path.resolve(process.argv[1])) {
  const a = args(rest);
  const table = { prepare, serve, observe, diagnose: diagnoseCmd, cleanup, "github-env": githubEnv };
  if (!table[cmd]) die(`usage: managed.mjs prepare|serve|observe|diagnose|cleanup ... (got ${cmd})`);
  Promise.resolve(table[cmd](a)).catch(e => die(e.stack || e.message));
}
