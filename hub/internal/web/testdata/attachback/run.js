"use strict";
// Drives the real hub page in headless Chrome. A turn runs; a message with a
// picture is sent to it, the reader goes to another chat and comes back (and
// again, and reloads). Asserts the message shows once, in order.
// usage: node run.js CHROME HUB_URL PROFILE_DIR
const assert = require("assert");
const [bin, url, dir, poke] = process.argv.slice(2);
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
  const users = () => ev(`Array.from(document.querySelectorAll("#log .msg.user")).map((n) => n.innerText.replace(/\\s+/g, " ").trim())`);
  const go = async (id, ready) => {
    await ev(`location.hash = "#/s/pc/${id}"`);
    await until(`location.hash === "#/s/pc/${id}" && document.getElementById("log").innerText.includes(${JSON.stringify(ready)}) && !document.querySelector("#log .loading")`, id);
    await sleep(400);
  };
  const check = async (what) => {
    const got = await users();
    assert.deepStrictEqual(got.filter((t) => t.includes("reverse order?")).length, 1, what + ": shows once: " + JSON.stringify(got));
    assert.ok(got.findIndex((t) => t.includes("reverse order?")) > got.findIndex((t) => t.includes("earlier")), what + ": in order");
  };

  await until(`document.querySelectorAll('#sessions a.go[href="#/s/pc/busy"]').length === 1`, "the chat list");
  await go("busy", "earlier answer");
  await ev(`(() => { const b = atob("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="); const a = new Uint8Array(b.length); for (let i = 0; i < b.length; i++) a[i] = b.charCodeAt(i); const dt = new DataTransfer(); dt.items.add(new File([a], "shot.png", { type: "image/png" })); const f = document.getElementById("files"); f.files = dt.files; f.dispatchEvent(new Event("change", { bubbles: true })); const i = document.getElementById("input"); i.focus(); i.value = "reverse order?"; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
  await until(`!document.getElementById("send").disabled`, "the send button");
  await ev(`document.getElementById("send").click()`);
  await until(`document.getElementById("input").value === ""`, "the box to empty");
  await sleep(600);
  await check("live");
  for (let i = 0; i < 3; i++) {
    await go("other", "other answer");
    await go("busy", "earlier answer");
    await check("back " + (i + 1));
  }
  // The turn ends while the reader is elsewhere.
  await go("other", "other answer");
  assert.strictEqual((await fetch(poke + "/finish/busy")).status, 204);
  await sleep(500);
  await go("busy", "earlier answer");
  await check("after the turn ended");
  await ev(`location.reload()`);
  await until(`document.getElementById("log").innerText.includes("earlier answer")`, "the chat after a reload");
  await sleep(500);
  await check("reload");
  console.log("ok");
  open.proc.kill();
  process.exit(0);
})().catch((e) => { console.error(e); try { open.proc.kill(); } catch (_) {} process.exit(1); });
