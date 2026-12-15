"use strict";
const assert = require("node:assert/strict");
const [bin, url, dir] = process.argv.slice(2);
const firefox = bin.includes("firefox");
const browser = require(firefox ? "../bidi.js" : "../cdp.js").launch(bin, dir);

(async () => {
  const c = await browser.connect();
  const go = (u) => firefox ? c.goto(u) : c.load(u, 'document.readyState === "complete"', "page load");
  await go(url + "/auth/login?next=/");
  const bound = 2000;
  const render = async (id, click) => {
    if (!click) await go(url + "/?open=" + id + "#/s/pc/" + id);
    return c.ev(`new Promise(resolve => {
      const t = ${click ? "performance.now()" : "0"};
      if (${click}) document.querySelector('a[href="#/s/pc/${id}"]').click();
      function check() {
        const log = document.getElementById("log");
        if (log && log.innerText.includes("${id} answer 299") && getComputedStyle(log).visibility === "visible") {
          requestAnimationFrame(() => resolve(Math.round(performance.now() - t)));
        } else if (performance.now() - t > ${bound}) resolve(null);
        else requestAnimationFrame(check);
      }
      requestAnimationFrame(check);
    })`);
  };
  assert.ok(await render("firstlong", false), "initial chat opened");
  await c.ev(`(async () => {
    const end = performance.now() + ${bound};
    while (!document.querySelector('a[href="#/s/pc/nextlong"]')) {
      if (performance.now() > end) throw new Error("next chat not in the sidebar");
      await new Promise(requestAnimationFrame);
    }
    window.busy = new AbortController();
    window.occupied = await Promise.all(Array.from({length: 4}, (_, i) => fetch("/busy?i=" + i, {signal: busy.signal})));
    return true;
  })()`);
  const switched = await render("nextlong", true);
  await c.ev("(busy.abort(), true)");
  const fresh = await render("nextlong", false);
  console.log({switched, fresh, bound});
  assert.ok(fresh && fresh <= bound, "fresh load must show the last answer");
  assert.ok(switched && switched <= bound, "switch must show the last answer within the same bound as refresh");
  c.close();
})().catch((e) => {
  console.error(e);
  browser.proc.kill();
  process.exit(1);
});
