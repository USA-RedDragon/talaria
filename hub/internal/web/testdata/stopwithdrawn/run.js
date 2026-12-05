"use strict";
// Drives the real hub page (headless Chrome through the DevTools protocol, or
// headless Firefox through WebDriver BiDi; picked when the path has "firefox"
// in it). usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR (one step over
// stdin/stdout)
// A message waits behind a running turn from this page. Two more are queued
// from elsewhere: one posted to the hub from a second page (here a request of
// another client) and one the gateway queued that no stream has told the hub
// about (a message from another device). Stop must put every one of them in
// the message box, each once, after what the box held, and Hermes runs none.
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const kind = /firefox/.test(bin) ? "firefox" : "chrome";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const { proc, connect } = kind === "firefox" ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await connect();
  const { ev } = c;
  const until = async (expr, what, ms = 30000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`).catch(() => false);
      if (last) return last;
      if (Date.now() > end) throw new Error(`${kind}: timed out waiting for ${what}; last ${JSON.stringify(last)}`);
      await sleep(25);
    }
  };
  await (kind === "firefox" ? c.goto(url + "/auth/login?next=/") : (await c.send("Page.enable"), c.send("Page.navigate", { url: url + "/auth/login?next=/" })));
  await until(`document.getElementById("sessions").children.length > 0`, "the chat list");
  await ev(`(location.hash = "#/s/pc/run", 1)`);
  await until(`!document.getElementById("composer").hidden && document.getElementById("send").classList.contains("stopmode")`, "the running chat");
  await ev(`(() => { const i = document.getElementById("input"); i.value = "own queued message"; i.dispatchEvent(new Event("input")); document.getElementById("send").click(); return 1; })()`);
  await until(`document.querySelectorAll("#log .queued").length >= 1`, "the message to wait");
  const lines = require("readline").createInterface({ input: process.stdin })[Symbol.asyncIterator]();
  // The gateway queues a message no page has heard of.
  console.log("page-waits");
  await lines.next();
  // A second client posts a message to the chat.
  await ev(`fetch("/api/me").then((r) => r.json()).then((m) => fetch("/api/sessions/pc/run/prompt", { method: "POST", headers: { "Content-Type": "application/json", "X-CSRF-Token": m.csrf }, body: JSON.stringify({ text: "message from a second tab" }) })).then((r) => r.status)`);
  await sleep(500);
  // Something typed meanwhile stays first; Esc stops the turn.
  await ev(`(() => { const i = document.getElementById("input"); i.value = "typed before"; i.dispatchEvent(new Event("input")); document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); return 1; })()`);
  await until(`document.getElementById("input").value.includes("typed on the phone")`, "every message back in the box");
  await sleep(500);
  const box = await ev(`document.getElementById("input").value`);
  const parts = box.split("\n\n");
  assert.strictEqual(parts[0], "typed before", `${kind}: what the box held stays first: ${JSON.stringify(box)}`);
  assert.deepStrictEqual(parts.slice(1).sort(), ["message from a second tab", "own queued message", "typed on the phone"], `${kind}: each message once: ${JSON.stringify(box)}`);
  assert.strictEqual(await ev(`[...document.querySelectorAll("#log .msg.user")].filter((b) => /queued message|second tab/.test(b.textContent)).length`), 0, `${kind}: their bubbles are gone`);
  await sleep(1000);
  assert.strictEqual(await ev(`document.getElementById("input").value`), box, `${kind}: the box did not change again`);
  await c.close();
})().then(() => process.exit(0), (e) => { console.error(e.stack || e); process.exit(1); }).finally(() => { try { proc.kill(); } catch (_) { /* gone */ } });
