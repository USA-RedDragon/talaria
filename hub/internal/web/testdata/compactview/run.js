"use strict";
// Drives the real hub page in headless Chrome (a phone, touch) or headless
// Firefox (a desktop window) while a turn compacts its own context.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR POKE_URL
// POKE_URL/compact/<chat> makes Hermes store the compaction (the older rows
// become one handoff row), say it compacted, and drop the page's
// subscription, so the hub sends the page a new snapshot of the rewritten
// transcript. The reader is away from the end of the chat. Asserts that the
// rows on screen stay the same nodes, the reader's place does not move, one
// card tells of the compaction, and the steer the turn was handed still
// reads as sent to the running turn. With COMPACT_SHOTS set to a folder
// (Chrome only) it saves screenshots of the card and the steer label.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir, poke] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const shots = process.env.COMPACT_SHOTS || "";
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

  await goto(url + "/auth/login?next=/");
  await ev(`(location.hash = "#/s/pc/work", 1)`);
  await until(`location.hash === "#/s/pc/work" && document.querySelectorAll("#log .msg").length > 20 && !document.querySelector("#log .loading")`, "the chat");
  await until(`Array.from(document.querySelectorAll("#log .queued")).some((q) => q.textContent.includes("Sent to the running turn"))`, "the steer to read as sent to the running turn");
  await frames();

  // The reader scrolls up with the wheel, away from the end of the chat.
  const wheel = (dy) => (firefox
    ? c.send("input.performActions", { context: c.context, actions: [{ type: "wheel", id: "w", actions: [{ type: "scroll", x: 300, y: 300, deltaX: 0, deltaY: dy }] }] })
    : c.send("Input.dispatchMouseEvent", { type: "mouseWheel", x: 200, y: 300, deltaX: 0, deltaY: dy }));
  for (let i = 0; i < 4; i++) { await wheel(-600); await sleep(80); }
  await sleep(500);
  await frames();
  const before = await ev(`(() => { const l = document.getElementById("log"); window.__rows = Array.from(document.querySelectorAll("#log .msg")); window.__kept = Array.from(l.children).slice(0, 6); return { top: l.scrollTop, n: window.__rows.length, away: l.scrollHeight - l.scrollTop - l.clientHeight }; })()`);
  assert.ok(before.away > 200, "the reader is away from the end: " + JSON.stringify(before));

  const r = await fetch(poke + "/compact/work");
  assert.strictEqual(r.status, 204, "compact poke");
  await until(`Array.from(document.querySelectorAll("#log .note, #log [data-kind=compaction]")).filter((n) => /summarized/i.test(n.innerText)).length >= 1`, "the compaction card");
  await frames(8);
  await sleep(500);

  const after = await ev(`(() => { const l = document.getElementById("log"); return {
    kept: window.__rows.every((n) => n.isConnected) && window.__kept.every((n) => n.isConnected), top: l.scrollTop,
    cards: Array.from(document.querySelectorAll("#log .note, #log [data-kind=compaction]")).filter((n) => /summarized/i.test(n.innerText)).length,
    steer: Array.from(document.querySelectorAll("#log .queued")).filter((q) => q.textContent.includes("Sent to the running turn")).length,
    waiting: Array.from(document.querySelectorAll("#log .queued")).filter((q) => q.textContent.includes("Waiting to run")).length,
    loading: !!document.querySelector("#log .loading") }; })()`);
  assert.ok(after.kept, "the rows shown before the compaction are the same nodes after it");
  assert.ok(Math.abs(after.top - before.top) <= 3, `the reader's place did not move: ${before.top} -> ${after.top}`);
  assert.strictEqual(after.cards, 1, "one card tells of the compaction");
  assert.strictEqual(after.steer, 1, "the steer still reads as sent to the running turn");
  assert.strictEqual(after.waiting, 0, "nothing reads as waiting to run");
  assert.ok(!after.loading, "no loading state");

  await ev(`(() => { const q = Array.from(document.querySelectorAll("#log .queued")).find((x) => x.textContent.includes("Sent to the running turn")); q.scrollIntoView({ block: "center" }); return 1; })()`);
  await shot("steer");
  await ev(`(() => { const n = Array.from(document.querySelectorAll("#log .note, #log [data-kind=compaction]")).find((x) => /summarized/i.test(x.innerText)); n.scrollIntoView({ block: "center" }); return 1; })()`);
  await shot("compaction");

  console.log((firefox ? "firefox" : "chrome") + ": ok");
  c.close();
})().catch((e) => {
  console.error(e && e.stack ? e.stack : e);
  try { open.proc.kill(); } catch (_) { /* gone */ }
  process.exit(1);
});
