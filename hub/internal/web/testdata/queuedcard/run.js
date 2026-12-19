"use strict";
// Drives the real hub page in headless Chrome (a phone) or headless Firefox
// (a desktop window): /compress sent while a turn runs is held by the hub and
// runs when the turn ends. Hermes then rewrites the transcript (the older rows
// become one handoff row). The page shows a card with the summary and no
// waiting line, and after a reload the card is still there.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR (the test writes "finish" for the turn's end)
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const WAIT = "The chat is working. It will compress when this turn ends.";
const SUMMARY = "Finish the render pass.";

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}; log ${await ev(`(document.getElementById("log") || {}).innerText`)}`);
      await sleep(40);
    }
  };
  if (firefox) await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  else {
    await c.send("Page.enable");
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
  }
  const ready = `!document.getElementById("composer").hidden && !document.getElementById("log").hidden && document.querySelectorAll("#log .msg.user").length >= 1`;
  const lines = `Array.from(document.querySelectorAll("#log .cmdline")).map((n) => n.textContent)`;
  const cards = `Array.from(document.querySelectorAll("#log [data-kind=compaction]")).filter((n) => n.textContent.includes(${JSON.stringify(SUMMARY)})).length`;
  const load = async () => {
    if (firefox) { await c.goto(url + "/auth/login?next=/"); await until(`document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`, "the chat list"); }
    else await c.load(url + "/auth/login?next=/", `document.getElementById("sessions").children.length > 0`, "the chat list");
  };
  await load();
  await ev(`(location.hash = "#/s/pc/q1", 1)`);
  await until(ready, "the running chat");
  await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = "/compress"; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
  await until(`!document.getElementById("send").disabled`, "the send button");
  if (!firefox) await ev(`(() => {
    const post = HubSend.post;
    HubSend.post = async (...args) => {
      const response = await post(...args);
      await new Promise(resolve => { window.releaseSend = resolve; });
      return response;
    };
    return true;
  })()`);
  await ev(`document.getElementById("send").click()`);
  if (!firefox) await until(`!!window.releaseSend`, "the deferred response");
  await until(`${lines}.length === 1`, "the waiting line");
  assert.strictEqual((await ev(lines))[0], WAIT);

  // The turn ends: the command runs and Hermes stores the summary.
  fs.writeFileSync(path.join(dir, "finish"), "1");
  await until(`document.querySelector("#log .msg.result")`, "the result");
  assert.match(await ev(`document.querySelector("#log .msg.result").textContent`), /^Compressed: \d+ tokens to \d+$/);
  assert.deepStrictEqual(await ev(lines), [], "no waiting line after the result");
  if (!firefox) {
    await ev(`window.releaseSend()`);
    assert.deepStrictEqual(await ev(lines), [], "a late response must not requeue a finished command");
  }
  await until(`${cards} === 1`, "the summary card after the compaction");

  // A reload shows the summary again.
  await ev(`(location.reload(), 1)`).catch(() => {});
  await sleep(500);
  await until(`!document.getElementById("composer").hidden && !document.getElementById("log").hidden && document.getElementById("log").children.length > 0 && !document.querySelector("#log .loading")`, "the chat after the reload");
  await until(`${cards} === 1`, "the summary card after the reload");
  assert.deepStrictEqual(await ev(lines), [], "no waiting line after the reload");
  console.log("ok");
  c.close();
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
