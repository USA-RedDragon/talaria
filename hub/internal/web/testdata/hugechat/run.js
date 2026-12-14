"use strict";
// Drives the real hub page in headless Chrome (a phone, touch) or headless
// Firefox (a desktop window) on a chat of 30,000 rows. The hub asks Hermes
// for a tail window, so the page opens on the newest rows only; the reader
// scrolls up with the wheel and the earlier rows come a page at a time from
// the hub (/earlier), each once and in order. A reload opens the same tail
// again and pages up again.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const PAIRS = 15000;

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const until = async (expr, what, ms = 30000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`).catch(() => false);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}; log tail ${JSON.stringify(await ev(`document.getElementById("log").innerText.slice(0, 300)`).catch(() => ""))}`);
      await sleep(25);
    }
  };
  if (firefox) await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  else {
    await c.send("Page.enable");
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
    await c.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  }
  const goto = async (u) => { if (firefox) await c.goto(u); else await c.load(u, `document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`, "the page"); };
  const frames = (n = 4) => ev(`new Promise((res) => { let k = ${n}; const f = () => (--k > 0 ? requestAnimationFrame(f) : res(true)); requestAnimationFrame(f); })`);
  const wheel = (dy) => (firefox
    ? c.send("input.performActions", { context: c.context, actions: [{ type: "wheel", id: "w", actions: [{ type: "scroll", x: 300, y: 300, deltaX: 0, deltaY: dy }] }] })
    : c.send("Input.dispatchMouseEvent", { type: "mouseWheel", x: 200, y: 300, deltaX: 0, deltaY: dy }));
  const questions = () => ev(`Array.from(document.querySelectorAll("#log .msg.user")).map((m) => (/Question (\\d+) about/.exec(m.textContent) || [])[1]).filter(Boolean).map(Number)`);

  // opens the chat, then scrolls up until Question `target` shows.
  const open_and_climb = async (target) => {
    await ev(`(location.hash = "#/s/pc/work", 1)`);
    await until(`location.hash === "#/s/pc/work" && document.querySelectorAll("#log .msg").length > 20 && !document.querySelector("#log .loading")`, "the chat");
    await frames();
    const tail = await questions();
    assert.ok(tail.includes(PAIRS - 1), "the newest row is on the page: " + tail.slice(-3));
    const rendered = await ev(`document.querySelectorAll("#log .msg").length`);
    assert.ok(rendered < 2400, "the page opened on a window, not the whole chat: " + rendered + " rows");
    assert.ok(Math.min(...tail) > PAIRS - 1500, "nothing before the tail window is there yet: " + Math.min(...tail));
    let still = 0, lastN = -1;
    const end = Date.now() + 90000;
    while (!(await questions()).includes(target) && Date.now() < end) {
      await wheel(-2500);
      await sleep(40);
      const n = await ev(`document.querySelectorAll("#log .msg").length`);
      still = n === lastN ? still + 1 : 0;
      lastN = n;
      if (still > 80) break;
    }
    assert.ok((await questions()).includes(target), "scrolling up reached Question " + target);
    await until(`document.querySelectorAll("#log .msg.user").length >= ${PAIRS - target}`, "every row between on the page", 30000).catch(() => {});
    await frames(6);
    const qs = await questions();
    assert.strictEqual(new Set(qs).size, qs.length, "no row twice");
    const sorted = [...qs].sort((a, b) => a - b);
    assert.deepStrictEqual(qs, sorted, "rows in order");
    for (let i = 1; i < sorted.length; i++) assert.strictEqual(sorted[i], sorted[i - 1] + 1, `no row skipped between ${sorted[i - 1]} and ${sorted[i]}`);
    assert.strictEqual(sorted[sorted.length - 1], PAIRS - 1, "the newest row is still the last");
  };

  await goto(url + "/auth/login?next=/");
  await open_and_climb(PAIRS - 2600);
  // A reload opens the same tail again, and the earlier rows page in again.
  await goto(url + "/auth/login?next=/");
  await open_and_climb(PAIRS - 2000);

  console.log((firefox ? "firefox" : "chrome") + ": ok");
  c.close();
})().catch((e) => {
  console.error(e && e.stack ? e.stack : e);
  try { open.proc.kill(); } catch (_) { /* gone */ }
  process.exit(1);
});
