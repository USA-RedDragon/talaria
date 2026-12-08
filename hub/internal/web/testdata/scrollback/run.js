"use strict";
// Drives the real hub page in headless Chrome (a phone, touch) or headless
// Firefox (a desktop window) on a chat that Hermes compacted three times
// and whose resume left the older rows out (archived_truncated). The reader
// scrolls up with the wheel until the chat's first row shows. Asserts the
// rows before each compaction come in the one timeline, in order, each
// once, with the three compaction cards between them.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR
// With SCROLLBACK_SHOTS set to a folder (Chrome only) it saves screenshots
// of the scroll past the compactions at phone and desktop width, light and dark.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const shots = process.env.SCROLLBACK_SHOTS || "";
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
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}; log tail ${JSON.stringify(await ev(`document.getElementById("log").innerText.slice(0, 300)`).catch(() => ""))}`);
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
    for (const [w, h] of [[412, 915], [1280, 900]]) {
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
  const wheel = (dy) => (firefox
    ? c.send("input.performActions", { context: c.context, actions: [{ type: "wheel", id: "w", actions: [{ type: "scroll", x: 300, y: 300, deltaX: 0, deltaY: dy }] }] })
    : c.send("Input.dispatchMouseEvent", { type: "mouseWheel", x: 200, y: 300, deltaX: 0, deltaY: dy }));
  const cards = `Array.from(document.querySelectorAll("#log .note, #log [data-kind=compaction]")).filter((n) => /summarized/i.test(n.textContent))`;

  await goto(url + "/auth/login?next=/");
  await ev(`(location.hash = "#/s/pc/work", 1)`);
  await until(`location.hash === "#/s/pc/work" && document.querySelectorAll("#log .msg").length > 20 && !document.querySelector("#log .loading")`, "the chat");
  await frames();

  // The reader scrolls up, wheel by wheel, until the first row of the chat
  // shows or nothing more comes for a while.
  const first = `Array.from(document.querySelectorAll("#log .msg.user")).some((m) => m.textContent.includes("Question A0 about"))`;
  const seen = new Set();
  let still = 0, last = -1;
  const end = Date.now() + 60000;
  while (!(await ev(first)) && Date.now() < end) {
    await wheel(-1500);
    await sleep(60);
    const n = await ev(`document.querySelectorAll("#log .msg").length`);
    still = n === last ? still + 1 : 0;
    last = n;
    if (still > 60) break;
  }
  assert.ok(await ev(first), "scrolling up reached the first row of the chat");
  // The rows in between render in the background; wait for them.
  await until(`document.querySelectorAll("#log .msg.user").length >= 120`, "every question of the chat on the page", 20000).catch(() => {});
  await frames(6);

  const state = await ev(`(() => {
    const l = document.getElementById("log");
    const users = Array.from(l.querySelectorAll(".msg.user")).map((m) => (/Question ([A-D]\\d+)/.exec(m.textContent) || [])[1]).filter(Boolean);
    const order = Array.from(l.querySelectorAll(".msg.user, .note, [data-kind=compaction]")).map((m) => {
      const q = /Question ([A-D])\\d+/.exec(m.textContent);
      return q ? q[1] : /summarized/i.test(m.textContent) ? "|" : "";
    }).filter(Boolean);
    return { users, order: order.join("").replace(/(.)\\1+/g, "$1"), cards: ${cards}.length };
  })()`);
  assert.strictEqual(new Set(state.users).size, state.users.length, "no row twice: " + JSON.stringify(state.users));
  assert.strictEqual(state.users.length, 120, "every question of the chat is in the timeline: " + state.users.length);
  assert.strictEqual(state.order, "A|B|C|D", "the segments come in order with a card at each compaction: " + state.order);
  assert.strictEqual(state.cards, 3, "three compaction cards");

  // The card is a marker: scrolling on past it still works and the rows
  // before each one are above it.
  await ev(`(() => { const n = ${cards}[1]; n.scrollIntoView({ block: "center" }); return 1; })()`);
  await frames();
  await shot("compaction");
  await ev(`(() => { document.getElementById("log").scrollTop = 0; return 1; })()`);
  await frames();
  await shot("top");

  console.log((firefox ? "firefox" : "chrome") + ": ok");
  c.close();
})().catch((e) => {
  console.error(e && e.stack ? e.stack : e);
  try { open.proc.kill(); } catch (_) { /* gone */ }
  process.exit(1);
});
