"use strict";
// Drives the real hub page in headless Chrome.
// usage: node run.js CHROME HUB_URL PROFILE_DIR
// The chat "Injected rows" holds rows that carry who wrote them. Asserts that
// only the rows the user typed are blue bubbles, each with only the words
// they typed, and that what Hermes wrote (the folded background results'
// batch header, an agent message steer, a project memory note, the queued
// batch) shows as cards. At 412 and 1280 px, light and dark; with
// INJECTED_SHOTS set it saves injected-<width>-<scheme>.png there.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir] = process.argv.slice(2);
const shots = process.env.INJECTED_SHOTS || "";
const open = require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}; log ${await ev(`document.getElementById("log").innerText.slice(0, 1200)`)}`);
      await sleep(25);
    }
  };
  await c.send("Page.enable");
  const want = ["please fix the build", "also run the race tests", "ship it"];
  const check = async (tag) => {
    await c.load(url + "/auth/login?next=/", "true", "the page");
    await until(`document.querySelectorAll('#sessions a.go[href="#/s/pc/injected"]').length === 1`, "the chat list");
    await ev(`location.hash = "#/s/pc/injected"`);
    await until(`document.querySelectorAll("#log .msg.user:not(.pending)").length >= 3 && document.querySelectorAll("#log .notice").length >= 4`, tag + ": the rows drawn");
    // The log stays hidden while the chat is placed, and innerText of hidden rows is empty.
    await c.target.ready("#log .msg.user:not(.pending)");
    const got = await ev(`(() => ({
      bubbles: Array.from(document.querySelectorAll("#log .msg.user:not(.pending)")).map((n) => n.innerText.trim()),
      queued: Array.from(document.querySelectorAll("#log .msg.user.pending")).map((n) => n.innerText.trim()),
      cards: Array.from(document.querySelectorAll("#log .notice")).map((n) => n.querySelector(".notice-title") ? n.querySelector(".notice-title").textContent.trim() : n.innerText.trim()),
      users: Array.from(document.querySelectorAll("#log .msg.user")).map((n) => n.innerText).join("\\n"),
    }))()`);
    assert.deepStrictEqual(JSON.parse(JSON.stringify(got.bubbles)), want, tag + ": the bubbles hold only what was typed: " + JSON.stringify(got));
    assert.deepStrictEqual(got.queued, [], tag + ": the queued batch is no bubble: " + JSON.stringify(got.queued));
    for (const bad of ["background process results arrived", "Agent message", "Project memory", "Runtime note", "OUT-OF-BAND"]) {
      assert.ok(!got.users.includes(bad), tag + ": " + bad + " is in a bubble: " + got.users);
    }
    const titles = got.cards.join(" | ");
    assert.ok(/Background process results/.test(titles), tag + ": the batch header is a card: " + titles);
    assert.ok(/Background command finished: make test/.test(titles) && /make lint/.test(titles), tag + ": each result is its card: " + titles);
    assert.ok(/build/.test(titles), tag + ": the agent message is a card naming its sender: " + titles);
    assert.ok(/Project memory/.test(titles), tag + ": the note is a card: " + titles);
    assert.ok(await ev(`!document.querySelector("#log .msg.user .notice")`), tag + ": no card inside a bubble");
    assert.ok(await ev(`document.documentElement.scrollWidth <= window.innerWidth + 1`), tag + ": no sideways scroll");
  };
  for (const [w, h] of [[412, 915], [1280, 900]]) {
    for (const scheme of ["light", "dark"]) {
      await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
      await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
      await sleep(200);
      await check(`chrome ${w} ${scheme}`);
      if (shots) {
        // The whole chat in one picture: a viewport as tall as the page.
        await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: w < 500 ? 2600 : 1900, deviceScaleFactor: 1, mobile: w < 500 });
        await sleep(500);
        const r = await c.send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(`${shots}/injected-${w}-${scheme}.png`, Buffer.from(r.data, "base64"));
      }
    }
  }
  open.proc.kill();
  process.exit(0);
})().catch((e) => { console.error(e && e.stack || e); process.exit(1); });
