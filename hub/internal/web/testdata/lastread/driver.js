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
    let xbin = bin, xnum = 0;
    if (process.env.LR_XVFB) {
      // Real (headed) Firefox on its own Xvfb display, so focus is real.
      globalThis.__xn = (globalThis.__xn || 0) + 1; const num = 200 + ((process.pid + globalThis.__xn * 37) % 700); xnum = num;
      const x = require("child_process").spawn("Xvfb", [":" + num, "-screen", "0", "1400x1000x24", "-nolisten", "tcp"], { stdio: "ignore" });
      process.on("exit", () => { try { x.kill("SIGKILL"); } catch (_) { /* gone */ } });
      await sleep(800);
      const wrap = path.join(dir, "ff.sh");
      fs.writeFileSync(wrap, `#!/bin/sh\nexport DISPLAY=:${num} MOZ_ENABLE_WAYLAND=0 GDK_BACKEND=x11\nunset MOZ_HEADLESS WAYLAND_DISPLAY\nargs=""\nfor a in "$@"; do [ "$a" = "--headless" ] || args="$args $a"; done\nexec ${bin} $args\n`, { mode: 0o755 });
      xbin = wrap + "?firefox";
      fs.writeFileSync(path.join(dir, "firefox"), fs.readFileSync(wrap), { mode: 0o755 });
      xbin = path.join(dir, "firefox");
    }
    const l = require("../bidi.js").launch(xbin, dir);
    proc = l.proc;
    c = await l.connect();
    return {
      kind, proc, ev: c.ev, close: c.close,
      nav: (u) => c.goto(u),
      size: (w, h) => c.send("browsingContext.setViewport", { context: c.context, viewport: { width: w, height: h } }),
      wheel: (x, y, dy) => c.send("input.performActions", { context: c.context, actions: [{ type: "wheel", id: "wheel", actions: [{ type: "scroll", x: Math.round(x), y: Math.round(y), deltaX: 0, deltaY: Math.round(dy), origin: "viewport" }] }] }),
      activate: async () => {
        await c.send("browsingContext.activate", { context: c.context }).catch(() => {});
        if (process.env.LR_XVFB) { const env = { ...process.env, DISPLAY: ":" + xnum }; delete env.WAYLAND_DISPLAY;
          try { const w = require("child_process").execFileSync("xdotool", ["search", "--onlyvisible", "--class", "firefox"], { env }).toString().trim().split("\n").pop(); require("child_process").execFileSync("xdotool", ["windowfocus", w], { env }); } catch (e) { console.log("xdotool", String(e.message).slice(0, 120)); } }
      },
      xclick: async () => { if (!process.env.LR_XVFB) return; const env = { ...process.env, DISPLAY: ":" + xnum }; delete env.WAYLAND_DISPLAY; require("child_process").execFileSync("xdotool", ["mousemove", "640", "450", "click", "1"], { env }); },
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
    xclick: async () => {},
    click: async (x, y) => { const m = (type) => c.send("Input.dispatchMouseEvent", { type, x, y, button: "left", buttons: type === "mousePressed" ? 1 : 0, clickCount: 1 }); await m("mouseMoved"); await m("mousePressed"); await m("mouseReleased"); },
    shot: async () => (await c.send("Page.captureScreenshot", { format: "png" })).data,
    dark: (on) => c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: on ? "dark" : "light" }] }),
  };
};
