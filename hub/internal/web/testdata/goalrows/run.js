"use strict";
// Drives the real hub page in headless Chrome. A turn runs; three /goal commands are sent within a
// moment. Asserts the commands and their results show once, in send order and as received: live,
// after the page draws the chat again from a snapshot (leaving the chat and coming back), and after
// a reload.
//
// Coming back, the chat's /read is held until the stream's snapshot has drawn the stored command
// rows: the log is still hidden while the chat opens (.log.opening), which is when the page must
// drop its own copies of those commands. Without the hold that order is a race the page lost now
// and then (the commands showed twice).
// usage: node run.js CHROME HUB_URL PROFILE_DIR
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const open = require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await open.connect();
  const { ev, target } = c;
  await c.send("Page.enable");
  await c.load(url + "/auth/login?next=/", "true", "the page");
  const log = `document.getElementById("log")`;
  // The commands and results in the log, in order, as the reader sees them.
  const rows = async () => (await target.texts("#log .msg.user.command, #log .msg.result")).map((s) => s.trim().replace(/\s+/g, " "));
  const send = async (text) => {
    await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = ${JSON.stringify(text)}; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
    await target.click("#send");
    await c.until(`document.getElementById("input").value === ""`, "the box to empty");
  };
  // The answers are the ones a real Hermes gave (gatewaytest goalResult): a goal is set already.
  const cmds = ["/goal step add two", "/goal pause", "/goal resume"];
  const want = ["/goal step add two", "✓ Step 1 added: two", "/goal pause", "⏸ Goal paused: ship it", "/goal resume",
    "▶ Goal resumed: ship it Continuing now — I'll take the next step right away."];
  const dim = () => ev(`document.querySelectorAll("#log .msg.user.pending").length`);
  // shown waits until the chat is open (its log no longer hidden) with its three results drawn.
  const shown = (what) => c.until(`!${log}.classList.contains("opening") && ${log}.innerText.includes("earlier answer") &&
    document.querySelectorAll("#log .msg.result").length >= 3`, what);

  await target.ready(`#sessions a.go[href="#/s/pc/goalbusy"]`);
  await ev(`location.hash = "#/s/pc/goalbusy"`);
  await c.until(`${log}.innerText.includes("earlier answer") && !document.getElementById("composer").hidden`, "the chat");
  for (const t of cmds) await send(t);
  await c.until(`document.querySelectorAll("#log .msg.result").length === 3`, "three results");
  assert.deepStrictEqual(await rows(), want, "live");
  assert.strictEqual(await dim(), 0, "live: no command reads as unsent");

  // Leave the chat and come back: the page draws it from a snapshot. The rows drawn so far are
  // tagged, so a row without the tag is one the snapshot drew.
  await ev(`(document.querySelectorAll("#log .msg").forEach((n) => { n.drawnBefore = true; }), 1)`);
  const read = await c.hold("*/api/sessions/pc/goalbusy/read*");
  await ev(`location.hash = "#/s/pc/other"`);
  await c.until(`${log}.innerText.includes("other answer")`, "the other chat");
  await ev(`location.hash = "#/s/pc/goalbusy"`);
  await read.paused();
  await c.until(`${log}.classList.contains("opening") &&
    [...document.querySelectorAll("#log .msg.user.command[data-stored]")].filter((n) => !n.drawnBefore).length === 3`,
  "the snapshot's stored commands drawn while the chat opens");
  await read.release();
  await shown("the chat again");
  assert.deepStrictEqual(await rows(), want, "after leaving and coming back");
  assert.strictEqual(await dim(), 0, "back: no command reads as unsent");

  // A reload draws the chat from what Hermes stored, as a page that never saw the commands: the turn
  // still runs, and each command shows once, with its reply, in send order and as received.
  await ev("window.__old = true");
  await c.send("Page.reload");
  await c.until(`!window.__old && document.getElementById("log")`, "the page again");
  await shown("the chat after a reload");
  assert.deepStrictEqual(await rows(), want, "after a reload");
  assert.strictEqual(await dim(), 0, "reload: no command reads as unsent");
  assert.strictEqual(await ev(`document.querySelectorAll("#log .msg.user").length`), 1 + 3, "reload: the earlier question and three commands, none twice");

  console.log("ok");
  open.proc.kill();
  process.exit(0);
})().catch((e) => { console.error(e); try { open.proc.kill(); } catch (_) {} process.exit(1); });
