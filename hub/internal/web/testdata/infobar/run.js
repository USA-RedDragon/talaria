"use strict";
// Drives the real hub page in headless Chrome (a Pixel-sized phone, touch) or
// headless Firefox (WebDriver BiDi, a desktop window) on the chat settings bar
// (the Model, Thinking and Subagents panel under the status line).
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR
// Asserts that the bar is closed until the reader opens it, that a closed bar
// stays closed in another chat, back in the first and after a reload, and that
// an open bar stays open the same way. With INFOBAR_SHOTS set to a folder
// (Chrome only) it saves screenshots of the closed bar there.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const shots = process.env.INFOBAR_SHOTS || "";

const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const { connect } = open;

(async () => {
  const c = await connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}`);
      await sleep(40);
    }
  };
  if (firefox) {
    await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  } else {
    await c.send("Page.enable");
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
    await c.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  }
  const goto = async (u, ready) => {
    if (firefox) { await c.goto(u); await until(ready, "the page"); } else await c.load(u, ready, "the page");
  };
  const tap = async (sel) => {
    await until(`(() => { const n = document.querySelector(${JSON.stringify(sel)}); return n && n.getBoundingClientRect().width > 0; })()`, "to see " + sel + " with a box");
    await sleep(120);
    const p = await ev(`(() => { const n = document.querySelector(${JSON.stringify(sel)}); n.scrollIntoView({ block: "center" }); const r = n.getBoundingClientRect(); return { x: r.x + Math.min(r.width / 2, 60), y: r.y + r.height / 2, w: r.width }; })()`);
    assert.ok(p && p.w, "no box for " + sel);
    if (firefox) await c.click(p.x, p.y);
    else {
      await c.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: p.x, y: p.y }] });
      await sleep(40);
      await c.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    }
  };
  const barOpen = () => ev(`document.getElementById("info").open`);
  const ready = (id) => `location.hash === "#/s/pc/${id}" && !document.getElementById("info").hidden && document.getElementById("infoline").textContent.length > 0 && !document.getElementById("composer").hidden`;
  const toChat = async (id) => {
    await ev(`(location.hash = "#/s/pc/${id}", 1)`);
    await until(ready(id), "chat " + id);
    await sleep(400); // let a late snapshot or status event land
  };
  const settle = async (want, what) => {
    await sleep(600);
    assert.strictEqual(await barOpen(), want, what);
  };
  const shot = async (name) => {
    if (!shots || firefox) return;
    for (const [w, h] of [[412, 915], [1280, 900]]) {
      await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
      await until(`innerWidth === ${w}`, "the width");
      await sleep(400);
      const r = await c.send("Page.captureScreenshot", { format: "png" });
      fs.writeFileSync(`${shots}/${name}-${w}.png`, Buffer.from(r.data, "base64"));
    }
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
  };

  await goto(url + "/auth/login?next=/", `document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`);
  await ev(`localStorage.clear()`);
  await toChat("s1");
  assert.strictEqual(await barOpen(), false, "the bar starts closed");

  // Closed stays closed: chat B, back to A, and a reload.
  await toChat("s2");
  await settle(false, "closed in chat B");
  await toChat("s1");
  await settle(false, "closed back in chat A");
  await shot("closed");
  await ev(`location.reload()`); await sleep(300); await until(ready("s1"), "the reloaded chat s1");
  await settle(false, "closed after a reload");

  // The reader opens it: it stays open in chat B, back in A and after a reload.
  await tap("#infoline");
  await until(`document.getElementById("info").open && document.getElementById("model").options.length > 0`, "the open bar with its models");
  await toChat("s2");
  await settle(true, "open in chat B");
  await toChat("s1");
  await settle(true, "open back in chat A");
  await ev(`location.reload()`); await sleep(300); await until(ready("s1"), "the reloaded chat s1");
  await settle(true, "open after a reload");

  // The reader closes it again, in chat B this time; chat A follows.
  await toChat("s2");
  await tap("#infoline");
  await until(`!document.getElementById("info").open`, "the closed bar");
  await toChat("s1");
  await settle(false, "closed in chat A after closing it in chat B");
  await toChat("s2");
  await ev(`location.reload()`); await sleep(300); await until(ready("s2"), "the reloaded chat s2");
  await settle(false, "closed after a reload in chat B");

  console.log("ok");
  await c.close();
})().catch((e) => { console.error(e); process.exit(1); });
