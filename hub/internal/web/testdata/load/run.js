"use strict";
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR COUNTS_URL
// The real page (headless Chrome, or Firefox over WebDriver BiDi) on a hub with
// a big account (thousands of chats, many pins, running subagents). After the
// page has loaded it must not be busy: no window of 2 s after the first 6 s
// has the main thread more than half taken (measured by a 20 ms timer that
// runs in the page), and the hub must have seen one load of the page and no
// more than MAX_API API requests.
const assert = require("assert");
const [bin, url, dir, counts] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const maxApi = Number(process.env.MAX_API) || 40;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const launched = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const meter = `(() => { window.__ticks = 0; setInterval(() => { window.__ticks++; }, 20); return true; })()`;
(async () => {
  const c = await launched.connect();
  const ev = async (x) => { try { return await c.ev(x); } catch (_) { return undefined; } };
  const home = url + "/auth/login?next=" + encodeURIComponent("/#/s/pc/s1");
  if (firefox) {
    await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
    await c.goto(home);
  } else {
    await c.send("Page.enable");
    await c.send("Page.addScriptToEvaluateOnNewDocument", { source: meter });
    await c.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
    await c.send("Page.navigate", { url: home });
  }
  if (firefox) await ev(meter);
  const started = Date.now();
  // The page may be too busy to answer at all: that is the failure.
  const busy = [];
  let last = await ev(`window.__ticks`);
  for (let w = 0; w < 6; w++) {
    const t0 = Date.now();
    await sleep(2000);
    const now = await ev(`window.__ticks`);
    const took = Date.now() - t0;
    if (now === undefined || last === undefined) { busy.push({ w, frac: 1, at: Math.round((t0 - started) / 1000), why: "the page did not answer" }); last = now; continue; }
    const frac = 1 - Math.min(1, ((now - last) * 20) / took);
    busy.push({ w, frac: Math.round(frac * 100) / 100, at: Math.round((t0 - started) / 1000) });
    last = now;
  }
  console.log("busy windows", JSON.stringify(busy));
  const seen = await (await fetch(counts)).json();
  console.log("hub saw", JSON.stringify(seen));
  // The first windows are the load itself; the rest are the page at rest.
  for (const b of busy.filter((x) => x.w >= 2)) assert.ok(b.frac <= 0.5, `the page took ${Math.round(b.frac * 100)}% of the main thread in a 2 s window at +${b.at} s: ${JSON.stringify(busy)}`);
  assert.strictEqual(seen.pages, 1, "the page was loaded " + seen.pages + " times: " + JSON.stringify(seen));
  assert.ok(seen.api <= maxApi, `${seen.api} API requests at load (more than ${maxApi}): ${JSON.stringify(seen)}`);
  assert.ok(seen.streams <= 6, `${seen.streams} streams opened at load: ${JSON.stringify(seen)}`);
  assert.ok(await ev(`!!document.querySelector("#sessions .item")`), "no chat list drawn");
  c.close();
})().then(() => { launched.proc.kill(); process.exit(0); }, (e) => { console.error(e.message || e); launched.proc.kill(); process.exit(1); });
