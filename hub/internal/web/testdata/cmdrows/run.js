"use strict";
// Drives the real hub page in headless Chrome after a reload.
// usage: node run.js CHROME HUB_URL PROFILE_DIR
// The chat "Command rows" holds stored slash commands with their output and a
// lifecycle notice (rows Hermes wrote, never the user's). Asserts they draw as
// live (command bubble, result line, note), in send order between the typed
// messages, and that no plain user bubble carries machine text.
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
  await until(`document.querySelectorAll('#sessions a.go[href="#/s/pc/cmdrows"]').length === 1`, "the chat list");
  await ev(`location.hash = "#/s/pc/cmdrows"`);
  await until(`document.getElementById("log").innerText.includes("last question")`, "the rows");
  const got = await ev(`(() => Array.from(document.querySelectorAll("#log .msg, #log .note")).map((n) => ({
    kind: n.classList.contains("result") ? "result" : n.classList.contains("note") ? "note" : n.classList.contains("user") ? (n.classList.contains("command") ? "command" : "user") : "assistant",
    text: n.innerText.trim() })))()`);
  assert.deepStrictEqual(got, [
    { kind: "user", text: "first question" },
    { kind: "assistant", text: "first answer" },
    { kind: "command", text: "/compress" },
    { kind: "result", text: "Compressed: 900 tokens to 120" },
    { kind: "user", text: "second question" },
    { kind: "note", text: "The model declined to respond to this request (safety refusal)." },
    { kind: "command", text: "/goal clear" },
    { kind: "result", text: "Goal cleared" },
    { kind: "user", text: "last question" },
  ]);
  console.log("ok");
  open.proc.kill();
  process.exit(0);
})().catch((e) => { console.error(e); try { open.proc.kill(); } catch (_) {} process.exit(1); });
