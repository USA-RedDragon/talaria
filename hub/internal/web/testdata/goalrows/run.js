"use strict";
// Drives the real hub page in headless Chrome. A turn runs; three slash
// commands are sent within a moment (/title one, two, three). Asserts the
// commands and their results sit in send order, live, after the page draws
// the chat again from a snapshot (leaving the chat and coming back).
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
  const until = async (expr, what) => {
    for (let i = 0; i < 800; i++) {
      if (await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`)) return;
      await sleep(25);
    }
    throw new Error("timed out waiting for " + what + "; log " + await ev(`document.getElementById("log").innerText.slice(0, 1200)`));
  };
  const rows = () => ev(`(() => Array.from(document.querySelectorAll("#log .msg.user.command, #log .msg.result")).map((n) => n.classList.contains("result") ? "result:" + n.innerText.trim() : n.innerText.trim()))()`);
  const send = async (text) => {
    await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = ${JSON.stringify(text)}; i.dispatchEvent(new Event("input", { bubbles: true })); document.getElementById("send").click(); return 1; })()`);
    await until(`document.getElementById("input").value === ""`, "the box to empty");
  };
  const cmds = ["/goal ship it", "/goal step add two", "/goal resume"];
  const want = ["/goal ship it", "result:Goal set (no turn limit): ship it", "/goal step add two", "result:Goal step add two", "/goal resume", "result:Goal resume"];

  await until(`document.querySelectorAll('#sessions a.go[href="#/s/pc/busy"]').length === 1`, "the chat list");
  await ev(`location.hash = "#/s/pc/busy"`);
  await until(`document.getElementById("log").innerText.includes("earlier answer") && !document.getElementById("composer").hidden`, "the chat");
  for (const t of cmds) await send(t);
  await until(`document.querySelectorAll("#log .msg.result").length === 3`, "three results");
  assert.deepStrictEqual(await rows(), want, "live");
  const dim = () => ev(`document.querySelectorAll("#log .msg.user.pending").length`);
  assert.strictEqual(await dim(), 0, "live: no command reads as unsent");

  // Leave the chat and come back: the page draws it from a snapshot.
  await ev(`location.hash = "#/s/pc/other"`);
  await until(`document.getElementById("log").innerText.includes("other answer")`, "the other chat");
  await ev(`location.hash = "#/s/pc/busy"`);
  await until(`document.getElementById("log").innerText.includes("earlier answer")`, "the chat again");
  await sleep(500);
  assert.deepStrictEqual(await rows(), want, "after leaving and coming back");
  assert.strictEqual(await dim(), 0, "back: no command reads as unsent");

  console.log("ok");
  open.proc.kill();
  process.exit(0);
})().catch((e) => { console.error(e); try { open.proc.kill(); } catch (_) {} process.exit(1); });
