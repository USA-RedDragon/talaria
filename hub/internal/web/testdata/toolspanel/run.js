"use strict";
// Drives the real hub page in headless Chrome (a Pixel-sized phone, touch) or
// headless Firefox (WebDriver BiDi, a desktop window): the agent and the chat
// answer 3 s late, and the Tools, skills and safety panel must still show its
// lists from what the hub kept, without waiting for them. PANEL_MS is not a
// speed target: a cached open takes tens of ms, a network wait takes the whole
// SLOW_MS, so half of SLOW_MS separates the two and leaves a loaded runner's
// paint and scheduling noise (a few hundred ms) well inside it.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const SLOW_MS = 3000; // the delay the test sets on the agent (toolspanel_browser_test.go)
const PANEL_MS = SLOW_MS / 2;
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    for (;;) {
      if (await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`)) return;
      if (Date.now() > end) throw new Error("timed out waiting for " + what);
      await sleep(40);
    }
  };
  if (firefox) {
    await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
    await c.goto(url + "/auth/login?next=/");
  } else {
    await c.send("Page.enable");
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
    await c.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
    await c.load(url + "/auth/login?next=/", `document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`, "the page");
  }
  await until(`document.getElementById("sessions").children.length > 0`, "chats listed");
  await ev(`location.hash = "#/s/pc/s1"`);
  await until(`!document.getElementById("qpbtn").hidden`, "the tools button");
  // The panel's lists are read when the chat opens; let that finish.
  await until(`['/api/agent/pc/summary', '/api/sessions/pc/s1/yolo'].every(path =>
    performance.getEntriesByType('resource').some(entry => new URL(entry.name).pathname === path && entry.responseEnd > 0))`, "both panel reads to finish");
  // The backend turns slow only now (the test sets it when this prints).
  console.log("READY");
  await new Promise((res) => process.stdin.once("data", res));
  await ev(`(() => {
    const box = document.getElementById("qpanel");
    window.__tap = 0; window.__shown = 0;
    document.getElementById("qpbtn").addEventListener("click", () => { window.__tap = performance.now(); }, true);
    new MutationObserver(() => { if (!window.__shown && box.querySelector(".qsec")) window.__shown = performance.now(); }).observe(box, { childList: true, subtree: true });
  })()`);
  const p = await ev(`(() => { const r = document.getElementById("qpbtn").getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
  if (firefox) await c.click(p.x, p.y);
  else {
    await c.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: p.x, y: p.y }] });
    await sleep(40);
    await c.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
  }
  await until(`window.__shown > 0`, "the panel to show its lists", 20000);
  const ms = await ev(`window.__shown - window.__tap`);
  const text = await ev(`document.getElementById("qpanel").textContent`);
  assert.ok(ms < PANEL_MS, `panel took ${Math.round(ms)} ms with a slow backend, want under ${PANEL_MS}, the panel is waiting on the slow agent instead of the kept lists`);
  assert.ok(/Before risky commands/.test(text) && /Tools/.test(text) && /Skills/.test(text), "panel text: " + text);
  console.log("ok " + Math.round(ms) + " ms");
  c.close();
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
