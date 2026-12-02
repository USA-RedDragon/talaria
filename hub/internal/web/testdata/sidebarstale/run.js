"use strict";
// usage: node run.js CHROME_BIN HUB_URL PROFILE_DIR CONTROL_DIR
// Opens the real page, writes CONTROL_DIR/loaded with the rows it shows,
// waits for CONTROL_DIR/broken (the test has broken the gateway by then),
// makes the page read its chat list again, over and over, and checks that
// the sidebar never shows fewer chats than before.
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const [bin, url, dir, ctl] = process.argv.slice(2);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
let proc;
(async () => {
  const l = require("../cdp.js").launch(bin, dir);
  proc = l.proc;
  const c = await l.connect();
  await c.send("Page.enable");
  await c.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
  await c.send("Page.navigate", { url: url + "/auth/login?next=/" });
  const rows = () => c.ev(`({ all: document.querySelectorAll("#sessions .item").length, pinned: document.querySelectorAll("#sessions .group.pinned .item").length })`);
  const end = Date.now() + 30000;
  let base;
  for (;;) {
    base = await rows();
    if (base.pinned >= 4 && base.all > base.pinned) break;
    if (Date.now() > end) throw new Error("timed out waiting for the sidebar: " + JSON.stringify(base));
    await sleep(100);
  }
  await sleep(500);
  base = await rows();
  fs.writeFileSync(path.join(ctl, "loaded"), JSON.stringify(base));
  const wait = Date.now() + 30000;
  while (!fs.existsSync(path.join(ctl, "broken"))) {
    if (Date.now() > wait) throw new Error("the test never broke the gateway");
    await sleep(50);
  }
  // The same refreshes the hub's list-changed word and a regained network make.
  for (let i = 0; i < 6; i++) {
    await c.ev(`window.dispatchEvent(new Event("online")), true`);
    for (let j = 0; j < 10; j++) {
      await sleep(150);
      const now = await rows();
      assert.ok(now.all >= base.all && now.pinned >= base.pinned, `refresh ${i}: the sidebar shows ${JSON.stringify(now)}, had ${JSON.stringify(base)}`);
    }
  }
  await c.close();
})().then(() => { if (proc) proc.kill(); process.exit(0); }, (e) => { console.error(e.message || e); if (proc) proc.kill(); process.exit(1); });
