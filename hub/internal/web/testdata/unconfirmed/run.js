"use strict";
// Drives the real hub page in headless Chrome. Hermes is slow to answer slash.exec, so the hub
// says the command is unconfirmed; Hermes runs it after all and stores the row, which the hub reads
// again 5 s later. The command and its result show once, in send order, before and after the stored
// row came: live, after leaving the chat and coming back, and after a reload.
//
// Coming back, the chat's /read is held until the stream's snapshot has drawn the stored command
// rows: the log is still hidden while the chat opens (.log.opening), which is when the page must
// drop its own unconfirmed copies of those commands. Without the hold that order is a race the page
// lost now and then (the commands showed twice).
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
  const rows = () => ev(`(() => Array.from(document.querySelectorAll("#log .msg.user.command, #log .msg.result, #log .cmdline, #log .msg.user")).map((n) => (n.classList.contains("result") ? "result:" : n.classList.contains("cmdline") ? "line:" : "") + n.innerText.trim()).filter((t) => !/earlier|question/.test(t)))()`);
  const send = async (text) => {
    await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = ${JSON.stringify(text)}; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
    await target.click("#send");
    await c.until(`document.getElementById("input").value === ""`, "the box to empty");
  };
  const count = (rs, re) => rs.filter((t) => re.test(t)).length;
  const check = async (what) => {
    const rs = await rows();
    assert.strictEqual(count(rs, /^\/title one$/), 1, what + ": the command shows once: " + JSON.stringify(rs));
    assert.strictEqual(count(rs, /^\/title two$/), 1, what + ": the second command shows once: " + JSON.stringify(rs));
    assert.ok(rs.indexOf("/title one") < rs.indexOf("/title two"), what + ": send order: " + JSON.stringify(rs));
    assert.strictEqual(count(rs, /summarized/i), 0, what + ": no compaction notice: " + JSON.stringify(rs));
    return rs;
  };
  // stored waits until the log shows both commands from the rows Hermes stored.
  const stored = `document.querySelectorAll("#log .msg.user.command[data-stored]").length === 2`;
  // shown waits until the chat is open (its log no longer hidden) with the stored commands drawn.
  const shown = (what) => c.until(`!${log}.classList.contains("opening") && ${log}.innerText.includes("earlier answer") && ${stored}`, what);

  await target.ready(`#sessions a.go[href="#/s/pc/busy"]`);
  await ev(`location.hash = "#/s/pc/busy"`);
  await c.until(`${log}.innerText.includes("earlier answer") && !document.getElementById("composer").hidden`, "the chat");
  await send("/title one");
  await c.until(`/did not answer/i.test(${log}.innerText)`, "the unconfirmed line");
  let rs = await rows();
  assert.strictEqual(count(rs, /^\/title one$/), 1, "unconfirmed: the command shows once: " + JSON.stringify(rs));
  await send("/title two");
  await c.until(`document.querySelectorAll("#log .msg.result").length >= 2 || (${log}.innerText.match(/did not answer/gi) || []).length >= 2`, "the second answer");
  await check("unconfirmed");

  // The hub reads the chat again after 5 s: Hermes stored both rows meanwhile.
  await c.until(stored, "the stored commands");
  rs = await check("after the hub read the chat again");

  // Leave the chat and come back: the page draws it from a snapshot. The rows drawn so far are
  // tagged, so a row without the tag is one the snapshot drew.
  await ev(`(document.querySelectorAll("#log .msg").forEach((n) => { n.drawnBefore = true; }), 1)`);
  const read = await c.hold("*/api/sessions/pc/busy/read*");
  await ev(`location.hash = "#/s/pc/other"`);
  await c.until(`${log}.innerText.includes("other answer")`, "the other chat");
  await ev(`location.hash = "#/s/pc/busy"`);
  await read.paused();
  await c.until(`${log}.classList.contains("opening") &&
    [...document.querySelectorAll("#log .msg.user.command[data-stored]")].filter((n) => !n.drawnBefore).length === 2`,
  "the snapshot's stored commands drawn while the chat opens");
  await read.release();
  await shown("the chat again");
  await check("after leaving and coming back");

  await ev("window.__old = true");
  await c.send("Page.reload");
  await c.until(`!window.__old && document.getElementById("log")`, "the page again");
  await shown("the chat after a reload");
  rs = await check("after a reload");
  console.log("ok " + JSON.stringify(rs));
  open.proc.kill();
  process.exit(0);
})().catch((e) => { console.error(e); try { open.proc.kill(); } catch (_) {} process.exit(1); });
