"use strict";
// Saves the toolbar popup's Passkeys view at the popup size (24rem x 32rem at the page's 14px root: 336 x 448),
// light and dark, for each state, into PKPOPUP_SHOTS, next to the approved
// mockup's own render of the same state. The popup is the real thing: the
// extension's pagechat.html, pagechat.js and popup.js, framing the hub's real
// /pagechat. Only the `browser` API is stubbed (the tabs and the background's
// passkey_ui answers), and the hub frame is told the message came from a
// moz-extension page, which a plain Chrome page cannot be.
// usage: PKPOPUP_MOCKUP=path PKPOPUP_SHOTS=dir node run.js CHROME HUB_URL PROFILE_DIR EXTENSION_CORE_DIR
const fs = require("fs");
const path = require("path");
const [bin, url, dir, core] = process.argv.slice(2);
const mockup = process.env.PKPOPUP_MOCKUP;
if (!mockup) throw new Error("PKPOPUP_MOCKUP must point to the mockup HTML file");
const shots = process.env.PKPOPUP_SHOTS;
fs.mkdirSync(shots, { recursive: true });
const { connect } = require("../cdp.js").launch(bin, dir);

const NOW = Math.floor(Date.now() / 1000);
const two = [
  { rp_id: "login.example.com", rp_name: "Example Cloud", origin: "https://login.example.com", account: "sam@example.com", created: NOW - 9e5,
    last_backup: NOW - 12 * 86400, sync: "synced", last_sync: NOW - 240, staged: false },
  { rp_id: "mail.example.com", rp_name: "Example Mail", origin: "https://mail.example.com", account: "pat@example.com", created: NOW - 9e5,
    last_backup: 0, sync: "off", last_sync: 0, staged: false },
];
const states = {
  entry: null,
  list: { creds: two, has_store: true },
  empty: { creds: [], has_store: true },
  locked: { creds: [], locked: true, has_store: true },
};

const stub = `(() => {
  if (window !== window.top) {
    // The hub frame: its message from the extension page counts as a moz-extension one.
    const add = window.addEventListener.bind(window);
    window.addEventListener = (t, fn, o) => add(t, t !== "message" ? fn : (e) => fn(new Proxy(e, { get: (x, k) => (k === "origin" ? "moz-extension://pk" : typeof x[k] === "function" ? x[k].bind(x) : x[k]) })), o);
    return;
  }
  const ev = () => ({ addListener() {} });
  const tabs = Array.from({ length: 11 }, (_, i) => ({ id: i + 1, url: "https://example.com/" + i, title: "Page " + i, active: i === 0 }));
  window.__pk = { state: null, sent: [] };
  window.browser = {
    extension: { getViews: () => [window] },
    windows: { getCurrent: async () => ({ id: 1 }) },
    tabs: { query: async () => tabs, executeScript: async () => [""], create: async () => ({}), onCreated: ev(), onRemoved: ev(), onActivated: ev(), onAttached: ev(), onDetached: ev(), onUpdated: ev() },
    storage: { onChanged: ev() },
    sidebarAction: { open: async () => {}, close: async () => {} }, browserAction: { openPopup: async () => {} },
    runtime: { sendMessage: async (m) => {
      if (m.type === "page_open") return { connected: true, hub_url: location.origin, device_id: "d_1", version: "1" };
      if (m.type === "page_grant") return { tabs: m.tabs };
      window.__pk.sent.push(m);
      if (m.cmd === "list") return window.__pk.state;
      if (m.cmd === "lock") { window.__pk.state = { creds: [], locked: true, has_store: true }; return { ok: true }; }
      return { ok: true };
    } },
  };
})()`;

(async () => {
  const c = await connect();
  const { ev, send } = c;
  await send("Page.enable");
  // The hub's service worker would answer /__ext/ itself, past the request hold below.
  await send("Network.enable");
  await send("Network.setBypassServiceWorker", { bypass: true });
  await send("Page.addScriptToEvaluateOnNewDocument", { source: stub });
  await c.load(url + "/auth/login?next=/", `document.getElementById("sessions").children.length > 0`, "the chat list");
  // The extension's own files, served at the hub's origin so the frame is first party, as in Firefox.
  await send("Fetch.enable", { patterns: [{ urlPattern: url + "/__ext/*", requestStage: "Request" }] });
  c.on("Fetch.requestPaused", (p) => {
    const name = new URL(p.request.url).pathname.replace("/__ext/", "");
    const file = path.join(core, name);
    const types = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css" };
    const ok = fs.existsSync(file);
    send("Fetch.fulfillRequest", { requestId: p.requestId, responseCode: ok ? 200 : 404,
      responseHeaders: [{ name: "Content-Type", value: types[path.extname(name)] || "text/plain" }],
      body: Buffer.from(ok ? fs.readFileSync(file) : "").toString("base64") }).catch(() => {});
  });

  const shot = async (name, clip) => {
    const r = await send("Page.captureScreenshot", { format: "png", clip: Object.assign({ scale: 1 }, clip) });
    fs.writeFileSync(path.join(shots, name + ".png"), Buffer.from(r.data, "base64"));
  };
  const frameJS = (js) => `(() => { const d = document.getElementById("frame").contentDocument; return (${js}); })()`;
  const fclick = (label) => ev(frameJS(`d.querySelector('[aria-label="${label}"]').click(), 1`));

  const all = Object.entries(states).concat([["scrolled", states.list]]);
  // The mockup's renders first (file pages), then the popup's (the hub origin), so the request hold below stays in force.
  for (const scheme of ["light", "dark"]) {
    await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
    for (const [state] of all) {
      await send("Emulation.setDeviceMetricsOverride", { width: 900, height: 700, deviceScaleFactor: 2, mobile: false });
      await c.load("file://" + mockup + `?t=${scheme}&s=${state === "scrolled" ? "list" : state}`, `document.querySelector(".popup")`, "the mockup");
      // The extension's pages run on a 14px root (pagechat.css), so the mockup's rem sizes draw at the real popup size.
      await ev(`(document.head.append(Object.assign(document.createElement("style"), { textContent: "html{font-size:14px}" })), 1)`);
      if (state === "scrolled") await ev(`(document.querySelector(".pk .scroll").scrollTo(0, 1e5), 1)`);
      await new Promise((r) => setTimeout(r, 200));
      if (process.env.PKPOPUP_MEASURE && state === "list" && scheme === "light") console.log("MOCK", await ev(`JSON.stringify([...document.querySelectorAll(".pk .window:first-child, .pk .window:first-child *")].slice(0, 14).map((n) => [n.tagName, n.className, Math.round(n.getBoundingClientRect().height * 10) / 10, getComputedStyle(n).lineHeight, getComputedStyle(n).display]))`));
      const [x, y, w, h] = JSON.parse(await ev(`(() => { const r = document.querySelector(".popup").getBoundingClientRect(); return JSON.stringify([r.x, r.y, r.width, r.height]); })()`));
      await shot(`${state}-${scheme}-mockup`, { x: x + 1, y: y + 1, width: w - 2, height: h - 2 });
    }
  }
  for (const scheme of ["light", "dark"]) {
    await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
    for (const [state, data] of all) {
      await send("Emulation.setDeviceMetricsOverride", { width: 336, height: 448, deviceScaleFactor: 2, mobile: false });
      await send("Page.navigate", { url: "about:blank" });
      await c.until(`location.href === "about:blank"`, "a blank page");
      await c.load(url + "/__ext/pagechat.html#" + state + scheme, `document.body.classList.contains("popup") && document.getElementById("frame").contentDocument && document.getElementById("frame").contentDocument.querySelector('[aria-label="Passkeys"]')`, "the popup").catch(async (e) => { console.error(await ev(`(() => { return JSON.stringify([location.href, document.documentElement.outerHTML.slice(0,300), 1]); })()`)); throw e; });
      await ev(`window.__pk.state = ${JSON.stringify(data)}, 1`);
      if (state !== "entry") {
        await fclick("Passkeys");
        await c.until(`!document.getElementById("pk").hidden && document.getElementById("pk").children.length`, "the view");
      }
      await new Promise((r) => setTimeout(r, 500));
      if (state === "scrolled") await ev(`(document.querySelector("#pk .scroll").scrollTop = 1e5, 1)`);
      await new Promise((r) => setTimeout(r, 200));
      if (process.env.PKPOPUP_MEASURE && state === "list" && scheme === "light") console.log("BUILD", await ev(`JSON.stringify([...document.querySelectorAll("#pk .window:first-child, #pk .window:first-child *")].slice(0, 14).map((n) => [n.tagName, n.className, Math.round(n.getBoundingClientRect().height * 10) / 10, getComputedStyle(n).lineHeight, getComputedStyle(n).display]))`));
      await shot(`${state}-${scheme}-build`, { x: 0, y: 0, width: 336, height: 448 });
    }
  }
  console.log("ok");
  c.close();
})().catch((e) => { console.error(e); process.exit(1); });
