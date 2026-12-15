"use strict";
// One browser (headless Chrome over CDP, or Firefox over BiDi when the path has
// "firefox" in it) with the few inputs the last-read cases need.
const fs = require("fs");
const path = require("path");
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

exports.sleep = sleep;
exports.launch = async (bin, dir, opts = {}) => {
  const kind = /firefox/.test(bin) ? "firefox" : "chrome";
  fs.mkdirSync(dir, { recursive: true });
  let proc, c;
  if (kind === "firefox") {
    fs.writeFileSync(path.join(dir, "user.js"), 'user_pref("dom.w3c_touch_events.enabled", 1);\n' + (opts.noFocus ? "" : 'user_pref("focusmanager.testmode", true);\n'));
    const l = require("../bidi.js").launch(bin, dir);
    proc = l.proc;
    c = await l.connect();
    return {
      kind, proc, ev: c.ev, close: c.close,
      nav: (u) => c.goto(u),
      size: (w, h) => c.send("browsingContext.setViewport", { context: c.context, viewport: { width: w, height: h } }),
      wheel: (x, y, dy) => c.send("input.performActions", { context: c.context, actions: [{ type: "wheel", id: "wheel", actions: [{ type: "scroll", x: Math.round(x), y: Math.round(y), deltaX: 0, deltaY: Math.round(dy), origin: "viewport" }] }] }),
      activate: () => c.send("browsingContext.activate", { context: c.context }).catch(() => {}),
      click: (x, y) => c.send("input.performActions", { context: c.context, actions: [{ type: "pointer", id: "mouse", parameters: { pointerType: "mouse" }, actions: [{ type: "pointerMove", x: Math.round(x), y: Math.round(y) }, { type: "pointerDown", button: 0 }, { type: "pointerUp", button: 0 }] }] }),
      shot: async () => (await c.send("browsingContext.captureScreenshot", { context: c.context })).data,
      dark: async () => {},
    };
  }
  const l = require("../cdp.js").launch(bin, dir);
  proc = l.proc;
  c = await l.connect();
  await c.send("Page.enable");
  return {
    kind, proc, ev: c.ev, close: c.close,
    nav: (u) => c.send("Page.navigate", { url: u }),
    size: (w, h, mobile) => c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: 1, mobile: !!mobile }),
    wheel: (x, y, dy) => c.send("Input.dispatchMouseEvent", { type: "mouseWheel", x, y, deltaX: 0, deltaY: dy }),
    activate: async () => {},
    click: async (x, y) => { const m = (type) => c.send("Input.dispatchMouseEvent", { type, x, y, button: "left", buttons: type === "mousePressed" ? 1 : 0, clickCount: 1 }); await m("mouseMoved"); await m("mousePressed"); await m("mouseReleased"); },
    shot: async () => (await c.send("Page.captureScreenshot", { format: "png" })).data,
    dark: (on) => c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: on ? "dark" : "light" }] }),
  };
};
