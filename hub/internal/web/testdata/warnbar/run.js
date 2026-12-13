"use strict";
// A status.update with level "warn" shows in the top bar and stays through
// later status words; a status.update with no level stays in the status line.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR POKE_URL
// POKE_URL/status?kind=&text=&level= and /thinking?text= make Hermes send the
// event. With WARNBAR_SHOTS set to a folder (Chrome only) it saves screenshots.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir, poke] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const shots = process.env.WARNBAR_SHOTS || "";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const until = async (expr, what, ms = 30000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`).catch(() => false);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}; log tail ${JSON.stringify(await ev(`document.getElementById("log").innerText.slice(-300)`).catch(() => ""))}`);
      await sleep(25);
    }
  };
  if (firefox) await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  else {
    await c.send("Page.enable");
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
    await c.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  }
  const goto = async (u) => { if (firefox) await c.goto(u); else await c.load(u, `document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`, "the page"); };
  const shot = async (name) => {
    if (!shots || firefox) return;
    for (const [w, h] of [[390, 844], [1280, 900]]) {
      for (const scheme of ["light", "dark"]) {
        await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
        await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
        await until(`innerWidth === ${w}`, "the width");
        await sleep(400);
        const r = await c.send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(`${shots}/${name}-${w}-${scheme}.png`, Buffer.from(r.data, "base64"));
      }
    }
    await c.send("Emulation.setEmulatedMedia", { features: [] });
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
  };
  const frames = (n = 4) => ev(`new Promise((res) => { let k = ${n}; const f = () => (--k > 0 ? requestAnimationFrame(f) : res(true)); requestAnimationFrame(f); })`);

  await goto(url + "/auth/login?next=/");
  await ev(`(location.hash = "#/s/pc/work", 1)`);
  await until(`location.hash === "#/s/pc/work" && document.querySelectorAll("#log .msg").length >= 2 && !document.querySelector("#log .loading")`, "the chat");
  const send = async (path) => { const r = await fetch(poke + path); assert.strictEqual(r.status, 204, path); };
  const bar = `(() => { const b = document.getElementById("banner"); return b.hidden ? "" : b.querySelector("span").textContent; })()`;
  const slot = `(() => { const s = document.querySelector("#log .status"); return s ? s.textContent : ""; })()`;
  const warning = "\u26a0 This profile sets DEEPINFRA_API_KEY, but the deepinfra platform plugin is not installed.";

  // Progress words go to the status line and never to the bar.
  await send("/status?kind=status&text=" + encodeURIComponent("Checking the tools..."));
  await until(`${slot} === "Checking the tools..."`, "progress in the status line");
  assert.strictEqual(await ev(bar), "", "progress does not reach the top bar");

  // A warning goes to the top bar, red, with a dismiss button.
  await send("/status?kind=warn&level=warn&text=" + encodeURIComponent(warning));
  await until(`${bar} === ${JSON.stringify(warning)}`, "the warning in the top bar");
  const look = await ev(`(() => { const b = document.getElementById("banner"); return { bad: b.classList.contains("bad"), close: !!b.querySelector("button.close") }; })()`);
  assert.ok(look.bad && look.close, "the warning shows in the red bar with a dismiss button: " + JSON.stringify(look));
  assert.ok(!(await ev(slot)).includes("DEEPINFRA"), "the warning is not in the status line");

  // The next status ticks do not erase it.
  await send("/thinking?text=" + encodeURIComponent("(._.) pondering..."));
  await send("/status?kind=status&text=" + encodeURIComponent("Still working..."));
  await until(`${slot} === "Still working..."`, "the later status word");
  await sleep(1500);
  assert.strictEqual(await ev(bar), warning, "the warning survives later status ticks");
  await shot("warning");

  // Dismiss closes it.
  await ev(`(document.querySelector("#banner button.close").click(), 1)`);
  await until(`${bar} === ""`, "the dismissed bar");

  console.log((firefox ? "firefox" : "chrome") + ": ok");
  c.close();
})().catch((e) => {
  console.error(e && e.stack ? e.stack : e);
  try { open.proc.kill(); } catch (_) { /* gone */ }
  process.exit(1);
});
