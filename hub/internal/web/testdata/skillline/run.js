"use strict";
// Drives the real hub page in headless Chrome (a Pixel-sized phone, touch)
// or headless Firefox (WebDriver BiDi, a desktop window).
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR
// Sends the skill command /docgen, whose turn runs and ends. The line
// "Running /docgen..." must be gone once the turn is done, and stay gone when
// the chat is drawn again from a fresh snapshot (another chat and back, a
// reconnect).
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const shots = process.env.SKILLLINE_SHOTS || "";

const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const { proc, connect } = open;

(async () => {
  const c = await connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}; hash ${await ev("location.hash")}; list ${await ev(`document.getElementById("sessions").innerText.slice(0, 600)`)}`);
      await sleep(25);
    }
  };
  let phone = false;
  if (firefox) {
    await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  } else {
    await c.send("Page.enable");
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
    await c.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
    phone = true;
  }
  const nav = async (u) => {
    if (firefox) await c.goto(u);
    else await c.load(u, "true", "the page");
  };
  const box = (sel) => ev(`(() => { const n = document.querySelector(${JSON.stringify(sel)}); if (!n) return null; n.scrollIntoView({ block: "center" }); const r = n.getBoundingClientRect(); return { x: r.x + Math.min(r.width / 2, 60), y: r.y + r.height / 2, w: r.width }; })()`);
  const tap = async (sel) => {
    await until(`document.querySelector(${JSON.stringify(sel)})`, "to see " + sel);
    await sleep(120);
    const p = await box(sel);
    assert.ok(p && p.w, "no box for " + sel);
    if (firefox) await c.click(p.x, p.y);
    else {
      await c.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: p.x, y: p.y }] });
      await sleep(40);
      await c.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    }
  };
  // side opens the chat list on a phone, where it is a panel.
  const side = async () => {
    if (!phone) return;
    if (!(await ev(`document.getElementById("side").classList.contains("open")`))) {
      await tap("#menu");
      await until(`document.getElementById("side").classList.contains("open") && document.getElementById("side").getAnimations().length === 0`, "the list to open");
    }
  };
  const lines = `Array.from(document.querySelectorAll("#log .cmdline, #log .status")).map((n) => n.textContent).filter(Boolean)`;
  await nav(url + "/auth/login?next=/");
  await until(`document.querySelectorAll("#sessions .item").length >= 1`, "the chats");
  await ev(`(location.hash = "#/s/pc/s9", 1)`);
  await until(`!document.getElementById("composer").hidden && document.querySelectorAll("#log .msg.user").length >= 1`, "the chat");
  await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = "/docgen check"; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
  await until(`!document.getElementById("send").disabled`, "the send button");
  await ev(`document.getElementById("send").click()`);
  // The skill's turn runs and its reply is shown.
  await until(`/Docs are current/.test(document.getElementById("log").innerText)`, "the reply of the skill's turn");
  await until(`!document.querySelector("#log .msg.pending") && !document.getElementById("stop")?.offsetParent`, "the turn to end").catch(() => {});
  const gone = async (what) => {
    // Give the page time to draw anything late.
    await sleep(1500);
    const l = await ev(lines);
    assert.ok(!l.some((x) => /Running \/docgen/.test(x)), `${what}: the skill's status line is still shown: ${JSON.stringify(l)}`);
  };
  await gone("after the reply");
  // Another chat and back: the chat is drawn again from a fresh snapshot.
  await ev(`(document.querySelector("#log .msg.user").hubDrawn = true, 1)`);
  await ev(`(location.hash = "#/s/pc/s8", 1)`);
  await until(`document.getElementById("title").textContent === "Other chat"`, "the other chat");
  await sleep(500);
  await ev(`(location.hash = "#/s/pc/s9", 1)`);
  await until(`document.getElementById("title").textContent === "Skill line" && /Docs are current/.test(document.getElementById("log").innerText)`, "the chat again");
  const redrawn = await ev(`!Array.from(document.querySelectorAll("#log .msg.user")).some((n) => n.hubDrawn)`);
  console.log("redrawn from a snapshot:", redrawn);
  await gone("after the chat was drawn again");
  assert.strictEqual(await ev(`document.querySelectorAll("#log .cmdline").length`), 0, "no command line");
  console.log("ok");
  c.close();
  process.exit(0);
})().catch((e) => { console.error(e); proc.kill(); process.exit(1); });
