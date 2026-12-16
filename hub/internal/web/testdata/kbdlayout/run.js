"use strict";
// Drives the real hub page as a phone with the on-screen keyboard open (the
// window shrinks to what is left above the keyboard) and drags a finger on
// the message box, the to-do strip and the log (at its top, at its end, and
// past both) while rows stream in. The page itself must never move: the
// document's scrollTop and the visual viewport's offset stay 0, the header
// and the log stay on screen, and the message box sits right above the
// keyboard. Chrome uses touch events from the DevTools protocol; Firefox
// (picked when the path has "firefox" in it) uses BiDi touch pointers.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR START_FILE STOP_FILE
// KBD_SHOTS=dir saves Chrome screenshots there (390 wide, light and dark,
// keyboard closed and open).
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const [bin, url, dir, start, stop, mode = "resize"] = process.argv.slice(2);
// mode "resize": the window shrinks to what is above the keyboard (a browser that
// honors interactive-widget=resizes-content). mode "overlay" (Chrome): the
// keyboard covers the window, so the visual viewport is smaller than the
// layout viewport and a drag can pan it; modeled by a pinch zoom, the one
// way headless Chrome gets a visual viewport smaller than the layout one.
const overlay = mode === "overlay";
const firefox = /firefox/.test(bin);
const shots = process.env.KBD_SHOTS ? path.join(process.env.KBD_SHOTS, mode) : "";
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const W = 390, FULL = 800, KB = 330;

let shotFn = null;
(async () => {
  const c = await open.connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (expr, what) => {
    for (const end = Date.now() + 20000; ; await sleep(40)) {
      if (await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`)) return;
      if (Date.now() > end) throw new Error("timed out waiting for " + what);
    }
  };
  const frames = () => ev(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))`);
  let kbOpen = false;
  const size = async (h) => {
    if (firefox) await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: W, height: h } });
    else await c.send("Emulation.setDeviceMetricsOverride", { width: W, height: h, deviceScaleFactor: 2, mobile: true });
    await sleep(250);
  };
  const keyboard = async (on) => {
    kbOpen = on;
    if (overlay) {
      if (on) await c.send("Input.synthesizePinchGesture", { x: W / 2, y: 0, scaleFactor: 1.5 });
      else await c.send("Emulation.setPageScaleFactor", { pageScaleFactor: 1 });
      await sleep(300);
    } else await size(on ? FULL - KB : FULL);
  };
  if (!firefox) {
    await c.send("Page.enable");
    await c.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  }
  await size(FULL);
  if (firefox) await c.goto(url + "/auth/login?next=/"); else await c.send("Page.navigate", { url: url + "/auth/login?next=/" });
  await until(`document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`, "the chat list");
  await ev(`(location.hash = "#/s/pc/kb", 1)`);
  await until(`document.getElementById("log").textContent.includes("Answer 39 fills") && !document.getElementById("log").hidden && !document.getElementById("composer").hidden && !document.getElementById("todostrip").hidden`, "the chat");
  await until(`window.HubLogSettled()`, "the log to settle");

  const touch = async (pts) => {
    const top = await ev(`window.visualViewport.height * window.visualViewport.scale`);
    pts = pts.map(([x, y]) => [x, Math.max(1, Math.min(Math.floor(top) - 2, y))]);
    if (firefox) {
      const acts = [{ type: "pointerMove", x: pts[0][0], y: pts[0][1] }, { type: "pointerDown", button: 0 }];
      for (const [x, y] of pts.slice(1)) acts.push({ type: "pointerMove", x, y, duration: 16 });
      acts.push({ type: "pointerUp", button: 0 });
      await c.send("input.performActions", { context: c.context, actions: [{ type: "pointer", id: "f", parameters: { pointerType: "touch" }, actions: acts }] });
    } else {
      const pt = ([x, y]) => [{ x, y, id: 1, radiusX: 4, radiusY: 4, force: 1 }];
      await c.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: pt(pts[0]) });
      for (const p of pts.slice(1)) { await c.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: pt(p) }); await frames(); }
      await c.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    }
    await frames();
  };
  const vv = () => ev(`(() => { const v = window.visualViewport, r = (s) => { const b = document.querySelector(s).getBoundingClientRect(); return { top: Math.round(b.top), bottom: Math.round(b.bottom) }; };
    return { doc: Math.round(document.scrollingElement.scrollTop), win: Math.round(window.scrollY), off: Math.round(v.offsetTop), vh: Math.round(v.offsetTop + v.height), k: v.scale, ih: window.innerHeight,
      app: r(".app"), bar: r(".bar"), log: r("#log"), strip: r("#todostrip"), composer: r("#composer"), logTop: Math.round(document.getElementById("log").scrollTop),
      logGap: Math.round(document.getElementById("log").scrollHeight - document.getElementById("log").scrollTop - document.getElementById("log").clientHeight) }; })()`);
  // sel is the middle of an element in touch coordinates: what the screen
  // shows, which is the layout position less the visual viewport's offset.
  const sel = (s) => ev(`(() => { const v = window.visualViewport, b = document.querySelector(${JSON.stringify(s)}).getBoundingClientRect(); return [Math.round((Math.min(b.left + b.width / 2, v.offsetLeft + v.width - 20) - v.offsetLeft) * v.scale), Math.round((b.top + b.height / 2 - v.offsetTop) * v.scale)]; })()`);
  const check = async (what) => {
    const s = await vv();
    const ctx = what + ": " + JSON.stringify(s);
    assert.strictEqual(s.doc, 0, "the document scrolled; " + ctx);
    assert.strictEqual(s.win, 0, "the window scrolled; " + ctx);
    if (!overlay) assert.strictEqual(s.off, 0, "the visual viewport panned; " + ctx);
    assert.ok(Math.abs(s.app.top - s.off) <= 2, "the page is not at the top of the screen; " + ctx);
    assert.ok(Math.abs(s.composer.bottom - s.vh) <= 2, "the message box is not at the keyboard; " + ctx);
    assert.ok(s.bar.top >= s.off - 1 && s.bar.bottom > s.off, "the header is off screen; " + ctx);
    assert.ok(s.log.bottom - s.log.top > 100 && s.log.top >= s.off - 1, "the log is not on screen; " + ctx);
    assert.ok(s.log.bottom <= s.strip.top + 2 && s.strip.bottom <= s.composer.top + 2, "the log, strip and box are out of order; " + ctx);
  };
  const shot = async (name) => {
    if (!shots || firefox) return;
    fs.mkdirSync(shots, { recursive: true });
    for (const scheme of ["light", "dark"]) {
      await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
      await sleep(150);
      const r = await c.send("Page.captureScreenshot", { format: "png" });
      fs.writeFileSync(path.join(shots, `${name}-${scheme}.png`), Buffer.from(r.data, "base64"));
    }
  };

  shotFn = shot;
  await shot("closed");
  await keyboard(true);
  await ev(`(document.getElementById("input").focus({ preventScroll: true }), 1)`);
  await frames();
  await check("keyboard open");

  // Rows stream in for the rest of the run.
  fs.writeFileSync(start, "go");
  await until(`/tok30 /.test(document.getElementById("log").textContent)`, "the reply to stream");

  const drags = async (name, x, y, down, up) => {
    for (const [dir, n] of [["down", 1], ["up", -1]]) {
      const pts = [[x, y]];
      for (let k = 1; k <= 14; k++) pts.push([x, y + n * k * 20]);
      for (let rep = 0; rep < 3; rep++) { await touch(pts); await check(`${name} drag ${dir} #${rep}`); }
    }
  };
  const log = await sel("#log");
  const strip = await sel("#todostrip");
  const comp = await sel("#composer");
  const bar = await sel(".bar");
  await drags("composer", comp[0], comp[1] - 10);
  await drags("strip", strip[0], strip[1]);
  await drags("header", bar[0], bar[1]);
  await ev(`(document.getElementById("log").scrollTop = 0, 1)`);
  await frames();
  await drags("log at top", log[0], log[1] - 40);
  await ev(`(document.getElementById("log").scrollTop = 1e9, 1)`);
  await frames();
  await drags("log at end", log[0], log[1] - 40);
  // Rows that arrive while the view is shrunk do not move the page.
  await ev(`(document.getElementById("log").scrollTop = 1e9, 1)`);
  await sleep(1500);
  await check("after streaming");
  await shot("keyboard");
  await keyboard(false);
  await frames();
  const s = await vv();
  assert.strictEqual(s.doc, 0, "the document scrolled after the keyboard closed");
  assert.ok(s.bar.top >= 0, "the header is off screen after the keyboard closed: " + JSON.stringify(s));
  fs.writeFileSync(stop, "x");
  c.close();
  process.exit(0);
})().catch(async (e) => {
  console.error(e && e.stack || e);
  try { if (shotFn) await shotFn("failed"); } catch (_) { /* no picture */ }
  process.exit(1);
});
