"use strict";
// One browser (headless Chrome over CDP, or Firefox over BiDi when the path has
// "firefox" in it) with the few inputs the last-read cases need.
const fs = require("fs");
const path = require("path");
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

exports.sleep = sleep;

const { spawn, spawnSync } = require("child_process");
const hasXvfb = () => spawnSync("sh", ["-c", "command -v Xvfb >/dev/null"]).status === 0;
// startXvfb starts an X server on a free display and resolves once it says which.
const startXvfb = () => new Promise((res, rej) => {
  const proc = spawn("Xvfb", ["-displayfd", "3", "-screen", "0", "1400x1000x24", "-nolisten", "tcp"], { stdio: ["ignore", "ignore", "ignore", "pipe"] });
  process.on("exit", () => { try { proc.kill("SIGKILL"); } catch (_) { /* gone */ } });
  let got = "";
  const t = setTimeout(() => rej(new Error("Xvfb did not report its display")), 15000);
  proc.stdio[3].on("data", (b) => { got += b; if (got.includes("\n")) { clearTimeout(t); res({ proc, display: ":" + got.trim() }); } });
  proc.on("exit", () => { clearTimeout(t); rej(new Error("Xvfb exited")); });
});
exports.launch = async (bin, dir, opts = {}) => {
  const kind = /firefox/.test(bin) ? "firefox" : "chrome";
  fs.mkdirSync(dir, { recursive: true });
  let proc, c;
  if (kind === "firefox") {
    fs.writeFileSync(path.join(dir, "user.js"), 'user_pref("dom.w3c_touch_events.enabled", 1);\n' + "");
    // Focus needs a real window: headed Firefox on an Xvfb this script owns
    // (Xvfb picks a free display and reports it on its own pipe, so no other
    // display can be touched). The unfocused case stays headless.
    let x = null, env = process.env;
    if (!opts.noFocus && hasXvfb()) {
      x = await startXvfb();
      env = { ...process.env, DISPLAY: x.display, MOZ_ENABLE_WAYLAND: "0", GDK_BACKEND: "x11" };
      delete env.WAYLAND_DISPLAY;
    }
    const l = require("../bidi.js").launch(bin, dir, x ? { headed: true, env } : {});
    proc = l.proc;
    c = await l.connect();
    return {
      kind, proc, ev: c.ev, close: c.close,
      nav: (u) => c.goto(u),
      size: (w, h) => c.send("browsingContext.setViewport", { context: c.context, viewport: { width: w, height: h } }),
      wheel: (x, y, dy) => c.send("input.performActions", { context: c.context, actions: [{ type: "wheel", id: "wheel", actions: [{ type: "scroll", x: Math.round(x), y: Math.round(y), deltaX: 0, deltaY: Math.round(dy), origin: "viewport" }] }] }),
      activate: () => c.send("browsingContext.activate", { context: c.context }).catch(() => {}),
      // xclick is a real X click on the owned display; it refuses unless that Xvfb is still ours and alive.
      xclick: async () => {
        if (!x) return;
        if (x.proc.exitCode !== null || x.proc.signalCode) throw new Error("the owned Xvfb is gone");
        // Firefox already requires libXtst; do not require a separate desktop automation tool in CI.
        require("child_process").execFileSync("python3", ["-I", "-c", `
import ctypes as c
lib = c.CDLL('libX11.so.6')
test = c.CDLL('libXtst.so.6')
lib.XOpenDisplay.restype = c.c_void_p
display = c.c_void_p(lib.XOpenDisplay(None))
if not display: raise RuntimeError('isolated display unavailable')
test.XTestFakeMotionEvent(display, -1, 640, 450, 0)
for down in (1, 0): test.XTestFakeButtonEvent(display, 1, down, 0)
lib.XSync(display, 0)
lib.XCloseDisplay(display)
`], { timeout: 5000, env: { DISPLAY: x.display, PATH: process.env.PATH } });
      },
      click: (px, py) => c.send("input.performActions", { context: c.context, actions: [{ type: "pointer", id: "mouse", parameters: { pointerType: "mouse" }, actions: [{ type: "pointerMove", x: Math.round(px), y: Math.round(py) }, { type: "pointerDown", button: 0 }, { type: "pointerUp", button: 0 }] }] }),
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
    android: async () => {
      await c.send("Emulation.setUserAgentOverride", { userAgent: "Mozilla/5.0 (Linux; Android 14; Mobile) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/153.0.0.0 Mobile Safari/537.36", platform: "Android" });
      await c.send("Emulation.setTouchEmulationEnabled", { enabled: true });
    },
    size: (w, h, mobile) => c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: 1, mobile: !!mobile }),
    wheel: (x, y, dy) => c.send("Input.dispatchMouseEvent", { type: "mouseWheel", x, y, deltaX: 0, deltaY: dy }),
    activate: async () => {},
    xclick: async () => {},
    click: async (x, y) => { const m = (type) => c.send("Input.dispatchMouseEvent", { type, x, y, button: "left", buttons: type === "mousePressed" ? 1 : 0, clickCount: 1 }); await m("mouseMoved"); await m("mousePressed"); await m("mouseReleased"); },
    shot: async () => (await c.send("Page.captureScreenshot", { format: "png" })).data,
    dark: (on) => c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: on ? "dark" : "light" }] }),
  };
};
