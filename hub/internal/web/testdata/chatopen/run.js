"use strict";
// usage: node run.js CHROME_BIN HUB_URL PROFILE_DIR
// Opens a chat in the real page and counts the requests it makes by path
// (fetch is wrapped before the page's scripts run). Each read below must
// be asked once, however many times the page wants it.
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const preload = `() => {
  const F = window.fetch;
  window.__reqs = [];
  window.fetch = function (u, o) {
    try { window.__reqs.push(Math.round(performance.now()) + " " + ((o && o.method) || "GET") + " " + new URL(String(u), location.href).pathname); } catch (_) { /* not ours */ }
    return F.apply(this, arguments);
  };
}`;
let proc;
(async () => {
  const l = require("../cdp.js").launch(bin, dir);
  proc = l.proc;
  const c = await l.connect();
  await c.send("Page.enable");
  await c.send("Page.addScriptToEvaluateOnNewDocument", { source: "(" + preload + ")()" });
  await c.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
  await c.send("Page.navigate", { url: url + "/auth/login?next=/#/s/pc/o1" });
  const end = Date.now() + 20000;
  while (!(await c.ev(`!!document.querySelector("#log .msg")`))) {
    if (Date.now() > end) throw new Error("timed out waiting for the chat");
    await sleep(50);
  }
  // The repeats seen in the field came 2-3 s apart: wait past a few.
  await sleep(7000);
  const reqs = await c.ev(`window.__reqs`); if (process.env.CHATOPEN_DEBUG) console.log(reqs.join("\n"));
  for (let i = 0; i < reqs.length; i++) reqs[i] = reqs[i].replace(/^\d+ /, "");
  const count = {};
  for (const r of reqs) count[r] = (count[r] || 0) + 1;
  const once = [
    "GET /api/backends", "POST /api/places", "GET /api/sessions/pc/o1/rewound",
  ];
  const bad = [];
  for (const k of once) if ((count[k] || 0) !== 1) bad.push(`${k} x${count[k] || 0}`);
  if ((count["GET /api/sessions"] || 0) !== 1) bad.push(`GET /api/sessions x${count["GET /api/sessions"] || 0}`);
  if (bad.length) throw new Error("not once on open: " + bad.join(", ") + "\n" + JSON.stringify(count, null, 1));
  await c.close();
})().then(() => { if (proc) proc.kill(); process.exit(0); }, (e) => { console.error(e.message || e); if (proc) proc.kill(); process.exit(1); });
