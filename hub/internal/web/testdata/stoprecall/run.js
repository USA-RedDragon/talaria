"use strict";
// Drives the real hub page in headless Chrome. usage: node run.js CHROME HUB_URL PROFILE_DIR
// Two messages sent to a running turn wait unread; Stop takes them back:
// the message box holds both, in order after what it held, their bubbles go,
// and the hub queues nothing more. GET .../inputs is the hub's queue.
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const { proc, connect } = require("../cdp.js").launch(bin, dir);
const { until } = require("../cdp.js");

(async () => {
  const c = await connect();
  const { ev } = c;
  await c.send("Page.enable");
  await c.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
  await c.load(url + "/auth/login?next=/", `document.getElementById("sessions").children.length > 0`, "the chat list");
  await ev(`(location.hash = "#/s/pc/run", 1)`);
  await until(ev, `!document.getElementById("composer").hidden && document.getElementById("send").classList.contains("stopmode")`, "the running chat");
  const send = async (text) => {
    await ev(`(() => { const i = document.getElementById("input"); i.value = ${JSON.stringify(text)}; i.dispatchEvent(new Event("input")); document.getElementById("send").click(); return 1; })()`);
    await until(ev, `[...document.querySelectorAll("#log .msg.user")].some((b) => b.textContent.includes(${JSON.stringify(text)})) && ![...document.querySelectorAll("#log .msg.user.pending")].some((b) => /Not sent/.test(b.nextElementSibling ? b.nextElementSibling.textContent : ""))`, "the bubble of " + text);
  };
  await send("first unread message");
  await send("second unread message");
  await until(ev, `document.querySelectorAll("#log .queued").length >= 2`, "both to wait");
  // Something typed meanwhile stays first; Esc stops the turn.
  await ev(`(() => { const i = document.getElementById("input"); i.value = "typed before"; i.dispatchEvent(new Event("input")); document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); return 1; })()`);
  await until(ev, `document.getElementById("input").value.includes("second unread message")`, "the messages back in the box");
  assert.strictEqual(await ev(`document.getElementById("input").value`), "typed before\n\nfirst unread message\n\nsecond unread message");
  assert.strictEqual(await ev(`[...document.querySelectorAll("#log .msg.user")].filter((b) => /unread message/.test(b.textContent)).length`), 0, "their bubbles are gone");
  const queue = await ev(`fetch("/api/sessions/pc/run/inputs").then((r) => r.json()).then((j) => j.pending.length)`);
  assert.strictEqual(queue, 0, "the hub queues nothing");
  await new Promise((r) => setTimeout(r, 1500));
  assert.strictEqual(await ev(`[...document.querySelectorAll("#log .msg.user")].filter((b) => /unread message/.test(b.textContent)).length`), 0, "nothing came back");
  console.log("ok");
  c.close();
  await new Promise((r) => { if (proc.exitCode !== null) r(); else proc.once("exit", r); });
})().catch((e) => { console.error(e); proc.kill(); process.exit(1); });
