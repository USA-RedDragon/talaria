"use strict";
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR CONTROL_DIR
// Opens the real page on chat s1 (headless Chrome, or Firefox over WebDriver BiDi),
// then counts the page's own requests. Writes CONTROL_DIR/open once the chat's stream
// is up; the test then makes a chat outside the hub, starts a turn elsewhere and writes
// CONTROL_DIR/made. Asserts the new chat shows in the sidebar within 2 s and the other
// chat shows running, both from the stream's push, with no GET of the chat list, the
// backends or the places, and that the pinned chat stays pinned throughout.
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const [bin, url, dir, ctl] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const launched = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
(async () => {
  const c = await launched.connect();
  const ev = c.ev;
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}`);
      await sleep(40);
    }
  };
  const home = url + "/auth/login?next=" + encodeURIComponent("/#/s/pc/s1");
  if (firefox) {
    await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
    await c.goto(home);
  } else {
    await c.send("Page.enable");
    await c.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
    await c.send("Page.navigate", { url: home });
  }
  const row = (id) => `document.querySelector('#sessions .item[data-key$="${id}"]')`;
  await until(`${row("s1")} && ${row("pinned-old")} && document.querySelector("#sessions .group.pinned .item")`, "the sidebar");
  // The chat is open once its title shows; its stream is up soon after.
  await until(`document.getElementById("title").textContent === "First" && !document.getElementById("log").hidden`, "the chat");
  await sleep(1500);
  await ev(`(() => {
    window.__asked = [];
    const f = window.fetch;
    window.fetch = function (u, o) { try { window.__asked.push(((o && o.method) || "GET") + " " + String(u)); } catch (_) {} return f.apply(this, arguments); };
    return true;
  })()`);
  fs.writeFileSync(path.join(ctl, "open"), "");
  const wait = Date.now() + 30000;
  while (!fs.existsSync(path.join(ctl, "made"))) {
    if (Date.now() > wait) throw new Error("the test never made the chat");
    await sleep(30);
  }
  const made = Date.now();
  await until(row("elsewhere"), "the chat made elsewhere in the sidebar", 4000);
  const took = Date.now() - made;
  assert.ok(took < 2000, `the new chat took ${took} ms to show`);
  await until(`${row("busy")} && ${row("busy")}.querySelector(".mark.running")`, "the chat running elsewhere to show running", 4000);
  const pinned = await ev(`Array.from(document.querySelectorAll("#sessions .group.pinned .item")).map((n) => n.dataset.key)`);
  assert.ok(pinned.some((k) => k.endsWith("pinned-old")), "the pinned chat left the pinned group: " + JSON.stringify(pinned));
  const asked = await ev(`window.__asked`);
  const listReads = asked.filter((a) => /^GET .*\/api\/(sessions(\?|$)|backends$)|^POST .*\/api\/places/.test(a));
  assert.deepStrictEqual(listReads, [], "the page asked for the list: " + JSON.stringify(asked));
  const polls = asked.filter((a) => /\/(activity|todos)(\?|$)/.test(a));
  assert.deepStrictEqual(polls, [], "the page polled the chat's activity: " + JSON.stringify(asked));
  c.close();
})().then(() => { launched.proc.kill(); process.exit(0); }, (e) => { console.error(e.message || e); launched.proc.kill(); process.exit(1); });
