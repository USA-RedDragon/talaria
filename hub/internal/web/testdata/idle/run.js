"use strict";
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR POKE_URL
// The real page (headless Chrome, or Firefox over WebDriver BiDi) on chat s1:
//  1. idle for IDLE_MS, it asks the hub for nothing (no fetch at all; only its
//     page stream and chat stream are open);
//  2. a hub release (GET POKE_URL/new switches the hub to v-next and cuts every
//     stream) reaches the open page over its stream: with unsent text in the box
//     the page stays, and once the tab is hidden it reloads, and the draft it
//     had is back in the box (never lost).
const assert = require("assert");
const [bin, url, dir, poke] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const idleMs = Number(process.env.IDLE_MS) || 8000;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const launched = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
(async () => {
  const c = await launched.connect();
  const ev = async (x) => { try { return await c.ev(x); } catch (_) { return undefined; } };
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
  await until(`document.getElementById("title").textContent === "First" && !document.getElementById("log").hidden`, "the chat");
  // The page stream is up and has said hello once its chat is in view.
  await until(`performance.getEntriesByType("resource").some((r) => r.name.includes("/api/stream"))`, "the page stream");
  await sleep(2500);
  await ev(`(() => {
    window.__asked = [];
    const f = window.fetch;
    window.fetch = function (u, o) { try { window.__asked.push(((o && o.method) || "GET") + " " + String(u)); } catch (_) {} return f.apply(this, arguments); };
    window.__same = true;
    return true;
  })()`);
  await sleep(idleMs);
  const asked = await ev(`window.__asked`);
  assert.deepStrictEqual(asked, [], "an idle page asked the hub for something: " + JSON.stringify(asked));

  // What kept the page busy: a push of the chat list redrew it, and a redraw
  // read the slow lists again once they were a minute old. Five minutes pass
  // on the page's clock, then the list changes elsewhere (a pin from another
  // tab) and is pushed.
  await ev(`(() => { const d = Date.now; window.__skew = 300000; Date.now = () => d.call(Date) + window.__skew; return true; })()`);
  await (await fetch(poke + "/pin")).text();
  await until(`document.querySelector("#sessions .group.pinned .item")`, "the pin to show from the push", 8000);
  await sleep(1500);
  const after = await ev(`window.__asked`);
  assert.deepStrictEqual(after, [], "a pushed list made the page read something: " + JSON.stringify(after));

  // A draft that has not been saved yet, then a new release.
  await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = "keep me"; i.dispatchEvent(new Event("input", { bubbles: true })); return true; })()`);
  await (await fetch(poke + "/new")).text();
  // The page learns of the release; it is busy (text in the box), so it stays.
  await sleep(4000);
  assert.strictEqual(await ev(`window.__same`), true, "a page with unsent text reloaded");
  const mes = (await ev(`window.__asked.filter((a) => /\\/api\\/me$/.test(a))`)) || [];
  assert.deepStrictEqual(mes, [], "the page asked /api/me for the release instead of taking it from its stream");
  // The tab is hidden: the reload is safe, and the draft is saved first.
  await ev(`(() => { Object.defineProperty(document, "hidden", { get: () => true, configurable: true }); document.dispatchEvent(new Event("visibilitychange")); return true; })()`);
  await until(`window.__same !== true`, "the page to reload on the new release", 30000);
  await until(`document.getElementById("title").textContent === "First" && document.getElementById("input").value === "keep me"`, "the draft back in the box after the reload", 30000);
  const v = await ev(`fetch("/api/me").then((r) => r.json()).then((m) => m.version)`);
  assert.strictEqual(v, "v-next");
  c.close();
})().then(() => { launched.proc.kill(); process.exit(0); }, (e) => { console.error(e.message || e); launched.proc.kill(); process.exit(1); });
