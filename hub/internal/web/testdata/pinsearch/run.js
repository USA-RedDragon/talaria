"use strict";
// Drives the real hub page in headless Chrome (a Pixel-sized phone, touch)
// or headless Firefox (WebDriver BiDi, a desktop window).
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR
// The fake Hermes lists 260 newer chats and three pinned chats older than
// that page, while the Go test keeps changing other chats (new chats, a
// running turn). Asserts that the pinned chats never leave the sidebar, and
// that the first result of a search for words in an old, unpinned chat
// opens that chat and stays open (no "no longer exists") through list
// refreshes. With PINSEARCH_SHOTS set (Chrome only) it saves screenshots.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const shots = process.env.PINSEARCH_SHOTS || "";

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
  const hrefs = () => ev(`Array.from(document.querySelectorAll("#sessions a.go")).map((a) => a.getAttribute("href"))`);
  const pins = ["pin-a", "pin-b", "pin-c"];
  const pinsShown = async () => { const h = await hrefs(); return pins.every((p) => h.includes("#/s/pc/" + p)); };
  const shot = async (name) => {
    if (!shots || firefox) return;
    for (const [w, h] of [[412, 915], [1280, 900]]) {
      await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
      phone = w < 500;
      await nav(url + "/?shot=" + w + (await ev("location.hash")));
      await until(`document.querySelectorAll("#sessions .item").length >= 3`, "the chats in the screenshot");
      if (w < 500) await side();
      await sleep(500);
      const r = await c.send("Page.captureScreenshot", { format: "png" });
      fs.writeFileSync(`${shots}/${name}-${w}.png`, Buffer.from(r.data, "base64"));
    }
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
    phone = true;
  };

  // A chat is open, as in a session: its stream tells the page when the
  // list changed.
  await nav(url + "/auth/login?next=/");
  await until(`document.querySelectorAll("#sessions .item").length >= 3`, "the chats");
  await ev(`(location.hash = "#/s/pc/n005", 1)`);
  await until(`!document.getElementById("log").hidden`, "a chat to open");
  await side();
  await until(`document.querySelector('#sessions a.go[href="#/s/pc/pin-a"]')`, "the pinned chat older than the listed page");
  assert.ok(await pinsShown(), "all three pinned chats are in the sidebar at load: " + (await hrefs()).slice(0, 8));
  await shot("pinned");

  // Other chats change for a while: the list comes again and again (pushed
  // over the chat's stream). The pinned chats are in the sidebar at every look.
  const lives = () => ev(`document.querySelectorAll('#sessions a.go[href^="#/s/pc/live-"]').length`);
  const first = await lives();
  const end = Date.now() + 9000;
  let looks = 0;
  while (Date.now() < end || (await lives()) < first + 3) {
    if (Date.now() > end + 20000) throw new Error("the list did not come again: " + (await lives()) + " new chats from " + first);
    const h = await hrefs();
    for (const p of pins) assert.ok(h.includes("#/s/pc/" + p), `${p} left the sidebar after ${looks} looks; ${h.length} chats listed`);
    looks++;
    await sleep(40);
  }
  assert.ok(await ev(`!!document.querySelector('#sessions a.go[href^="#/s/pc/live-"]')`), "the live updates reached the sidebar");

  // A search for words in an old chat that is not pinned and not on the
  // list's first page: the first result opens that chat, and it stays.
  await side();
  await ev(`(() => { const i = document.getElementById("search"); i.focus(); i.value = "zebrafruit"; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
  await until(`document.querySelector("#sessions a.hit")`, "the first search result");
  assert.strictEqual(await ev(`document.querySelector("#sessions a.hit").getAttribute("href")`), "#/s/pc/old-find", "the first result is the old chat");
  const livesBefore = await lives();
  await tap("#sessions a.hit");
  await until(`location.hash === "#/s/pc/old-find"`, "the result to open");
  await until(`document.getElementById("title").textContent === "Old finding"`, "the old chat's title");
  await until(`!document.getElementById("log").hidden && /zebrafruit/.test(document.getElementById("log").innerText)`, "the old chat's messages");
  // The list comes again, as the live updates do, and the chat stays.
  const stay = Date.now() + 6000;
  while (Date.now() < stay) {
    const gone = await ev(`/no longer exists|not found/i.test(document.getElementById("welcome").innerText) && !document.getElementById("welcome").hidden`);
    assert.ok(!gone, "the opened search result was shown as gone");
    assert.strictEqual(await ev("location.hash"), "#/s/pc/old-find");
    await sleep(100);
  }
  assert.ok(!(await ev(`document.getElementById("log").hidden`)), "the chat is still shown");
  await ev(`(() => { const i = document.getElementById("search"); i.value = ""; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
  await until(`document.querySelector('#sessions a.go[href="#/s/pc/pin-a"]')`, "the sidebar after the search");
  await until(`document.querySelectorAll('#sessions a.go[href^="#/s/pc/live-"]').length >= ${livesBefore + 2}`, "the list to come again after the search result opened");
  assert.ok(await ev(`!!document.querySelector('#sessions .item.active a.go[href="#/s/pc/old-find"]') || location.hash === "#/s/pc/old-find"`), "the opened chat left");
  assert.ok(await pinsShown(), "the pinned chats are still in the sidebar");
  await shot("opened");
  console.log("ok");
  c.close();
  process.exit(0);
})().catch((e) => { console.error(e); proc.kill(); process.exit(1); });
