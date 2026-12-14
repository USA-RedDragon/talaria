"use strict";
// Opens a chat whose stored history holds a compaction (Hermes' session.transcript
// serves it as a row_kind "compaction" row), then reloads the page twice, as a
// refresh does. Each fresh load must draw one compaction card from the stored
// row, never the handoff as Jacob's bubble, and keep Jacob's real messages.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const until = async (expr, what, ms = 30000) => {
    const end = Date.now() + ms;
    for (;;) {
      const v = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`).catch(() => false);
      if (v) return v;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; log ${JSON.stringify(await ev(`document.getElementById("log").innerText.slice(-400)`).catch(() => ""))}`);
      await sleep(25);
    }
  };
  if (firefox) await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  else await c.send("Page.enable");
  const goto = async (u) => { if (firefox) await c.goto(u); else await c.load(u, `document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`, "the page"); };
  const snap = () => ev(`(() => ({
    cards: Array.from(document.querySelectorAll("#log .note, #log [data-kind=compaction]")).filter((n) => /summarized/i.test(n.innerText)).length,
    more: document.querySelectorAll("#log .notice-more").length,
    last: /LAST-SUMMARY-LINE/.test(document.getElementById("log").textContent),
    summary: /Finish the render pass/.test(document.getElementById("log").textContent),
    handoffBubbles: Array.from(document.querySelectorAll("#log .msg.user")).filter((n) => /CONTEXT COMPACTION|REFERENCE ONLY|END OF CONTEXT SUMMARY/.test(n.innerText)).length,
    users: Array.from(document.querySelectorAll("#log .msg.user")).map((n) => n.innerText.trim()),
  }))()`);

  await goto(url + "/auth/login?next=/");
  for (let load = 1; load <= 3; load++) {
    if (load > 1) { await ev(`(location.reload(), 1)`).catch(() => {}); await sleep(300); await goto(url + "/"); }
    await ev(`(location.hash = "#/s/pc/work", 1)`);
    await until(`location.hash === "#/s/pc/work" && document.querySelectorAll("#log .msg").length >= 3 && !document.querySelector("#log .loading")`, `the chat on load ${load}`);
    await until(`Array.from(document.querySelectorAll("#log .note, #log [data-kind=compaction]")).some((n) => /summarized/i.test(n.innerText))`, `the compaction card on load ${load}`);
    await sleep(400);
    const s = await snap();
    assert.strictEqual(s.cards, 1, `load ${load}: one compaction card: ${JSON.stringify(s)}`);
    assert.ok(s.summary, `load ${load}: the card carries the summary`);
    assert.ok(s.last && s.more === 0, `load ${load}: the card shows the whole summary, not a collapsed preview: ${JSON.stringify(s)}`);
    assert.strictEqual(s.handoffBubbles, 0, `load ${load}: the handoff is never a user bubble: ${JSON.stringify(s)}`);
    assert.ok(s.users.some((t) => t.includes("Question 3 after the compaction")), `load ${load}: Jacob's own message stays: ${JSON.stringify(s)}`);
  }
  console.log((firefox ? "firefox" : "chrome") + ": ok");
  c.close();
})().catch((e) => {
  console.error(e && e.stack ? e.stack : e);
  try { open.proc.kill(); } catch (_) { /* gone */ }
  process.exit(1);
});
