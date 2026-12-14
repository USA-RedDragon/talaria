"use strict";
// Drives the real hub page in headless Chrome. Hermes is slow to answer slash.exec, so the hub
// says the command is unconfirmed; Hermes runs it after all and stores the row, which the hub reads
// again 5 s later. The command and its result show once, in send order, before and after the stored
// row came: live, after leaving the chat and coming back, and after a reload.
// usage: node run.js CHROME HUB_URL PROFILE_DIR
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const open = require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  await c.send("Page.enable");
  await c.load(url + "/auth/login?next=/", "true", "the page");
  const until = async (expr, what, n = 800) => {
    for (let i = 0; i < n; i++) {
      if (await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`)) return;
      await sleep(25);
    }
    throw new Error("timed out waiting for " + what + "; log " + await ev(`document.getElementById("log").innerText.slice(0, 1200)`));
  };
  const rows = () => ev(`(() => Array.from(document.querySelectorAll("#log .msg.user.command, #log .msg.result, #log .cmdline, #log .msg.user")).map((n) => (n.classList.contains("result") ? "result:" : n.classList.contains("cmdline") ? "line:" : "") + n.innerText.trim()).filter((t) => !/earlier|question/.test(t)))()`);
  const send = async (text) => {
    await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = ${JSON.stringify(text)}; i.dispatchEvent(new Event("input", { bubbles: true })); document.getElementById("send").click(); return 1; })()`);
    await until(`document.getElementById("input").value === ""`, "the box to empty");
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

  await until(`document.querySelectorAll('#sessions a.go[href="#/s/pc/busy"]').length === 1`, "the chat list");
  await ev(`location.hash = "#/s/pc/busy"`);
  await until(`document.getElementById("log").innerText.includes("earlier answer") && !document.getElementById("composer").hidden`, "the chat");
  await send("/title one");
  await until(`/did not answer/i.test(document.getElementById("log").innerText)`, "the unconfirmed line");
  let rs = await rows();
  assert.strictEqual(count(rs, /^\/title one$/), 1, "unconfirmed: the command shows once: " + JSON.stringify(rs));
  await send("/title two");
  await until(`document.querySelectorAll("#log .msg.result").length >= 2 || (document.getElementById("log").innerText.match(/did not answer/gi) || []).length >= 2`, "the second answer");
  await check("unconfirmed");

  // The hub reads the chat again after 5 s: Hermes stored both rows meanwhile.
  await sleep(6500);
  rs = await check("after the hub read the chat again");
  await ev(`location.hash = "#/s/pc/other"`);
  await until(`document.getElementById("log").innerText.includes("other answer")`, "the other chat");
  await ev(`location.hash = "#/s/pc/busy"`);
  await until(`document.getElementById("log").innerText.includes("earlier answer")`, "the chat again");
  await sleep(500);
  await check("after leaving and coming back");
  await ev(`(window.__old = true)`);
  await ev(`location.reload()`);
  await sleep(500);
  await until(`!window.__old && document.getElementById("log").innerText.includes("earlier answer")`, "the chat after a reload");
  await sleep(500);
  rs = await check("after a reload");
  console.log("ok " + JSON.stringify(rs));
  open.proc.kill();
  process.exit(0);
})().catch((e) => { console.error(e); try { open.proc.kill(); } catch (_) {} process.exit(1); });
