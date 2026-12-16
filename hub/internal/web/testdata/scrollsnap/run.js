"use strict";
// Drives the real hub page in headless Chrome (DevTools protocol) or headless
// Firefox (WebDriver BiDi; picked when the path has "firefox" in it) with real
// wheel, key and touch input while a turn streams.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR POKE_URL
// A reader who scrolls up in the log, by wheel, by key or by finger, by a
// little or by a lot, stays where they left the view for 10 s of streaming
// (deltas, thinking, subagent events, a card a second, and a box above the
// view that grows), and the log follows the end again only once the reader
// scrolls back to the end.
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const [bin, url, dir, poke] = process.argv.slice(2);
const kind = /firefox/.test(bin) ? "firefox" : "chrome";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const watch = Number(process.env.SCROLLSNAP_MS) || 10000;

function driver() {
  if (kind === "firefox") {
    fs.mkdirSync(dir, { recursive: true });
    fs.writeFileSync(path.join(dir, "user.js"), 'user_pref("dom.w3c_touch_events.enabled", 1);\n');
    const { proc, connect } = require("../bidi.js").launch(bin, dir);
    return { proc, connect: async () => {
      const c = await connect();
      const act = (actions, type, extra = {}) => c.send("input.performActions", { context: c.context, actions: [{ type, id: type + (extra.parameters ? extra.parameters.pointerType : ""), ...extra, actions }] });
      const keys = { ArrowUp: "\uE013", ArrowDown: "\uE015", PageUp: "\uE00E", PageDown: "\uE00F", End: "\uE010" };
      return {
        ev: c.ev, nav: (u) => c.goto(u), close: c.close,
        size: (w, h) => c.send("browsingContext.setViewport", { context: c.context, viewport: { width: w, height: h } }),
        click: (x, y) => act([{ type: "pointerMove", x: Math.round(x), y: Math.round(y) }, { type: "pointerDown", button: 0 }, { type: "pointerUp", button: 0 }], "pointer", { parameters: { pointerType: "mouse" } }),
        wheel: (x, y, dy) => act([{ type: "scroll", x: Math.round(x), y: Math.round(y), deltaX: 0, deltaY: Math.round(dy), origin: "viewport" }], "wheel"),
        key: (name) => act([{ type: "keyDown", value: keys[name] }, { type: "keyUp", value: keys[name] }], "key"),
        // swipe moves a finger by dy (positive: down the screen, which scrolls the log up).
        swipe: (x, y, dy) => act([{ type: "pointerMove", x: Math.round(x), y: Math.round(y) }, { type: "pointerDown", button: 0 },
          { type: "pointerMove", x: Math.round(x), y: Math.round(y + dy / 2), duration: 120 }, { type: "pointerMove", x: Math.round(x), y: Math.round(y + dy), duration: 120 }, { type: "pointerUp", button: 0 }],
        "pointer", { parameters: { pointerType: "touch" } }),
      };
    } };
  }
  const { proc, connect } = require("../cdp.js").launch(bin, dir);
  return { proc, connect: async () => {
    const c = await connect();
    await c.send("Page.enable");
    const codes = { ArrowUp: 38, ArrowDown: 40, PageUp: 33, PageDown: 34, End: 35 };
    return {
      ev: c.ev, nav: (u) => c.send("Page.navigate", { url: u }), close: c.close,
      size: async (w, h) => {
        await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: 1, mobile: false });
        await c.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 1 });
      },
      click: async (x, y) => {
        const m = (type) => c.send("Input.dispatchMouseEvent", { type, x, y, button: "left", buttons: type === "mousePressed" ? 1 : 0, clickCount: 1 });
        await m("mouseMoved"); await m("mousePressed"); await m("mouseReleased");
      },
      wheel: (x, y, dy) => c.send("Input.dispatchMouseEvent", { type: "mouseWheel", x, y, deltaX: 0, deltaY: dy }),
      key: async (name) => {
        await c.send("Input.dispatchKeyEvent", { type: "rawKeyDown", key: name, code: name, windowsVirtualKeyCode: codes[name] });
        await c.send("Input.dispatchKeyEvent", { type: "keyUp", key: name, code: name, windowsVirtualKeyCode: codes[name] });
      },
      swipe: async (x, y, dy) => {
        const pt = (yy) => [{ x, y: yy, id: 1 }];
        await c.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: pt(y) });
        const steps = 12;
        for (let i = 1; i <= steps; i++) {
          await c.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: pt(y + (dy * i) / steps) });
          await sleep(16);
        }
        await c.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      },
    };
  } };
}

const { proc, connect } = driver();
(async () => {
  const c = await connect();
  const { ev } = c;
  const until = async (expr, what, ms = require("../cdp.js").TIMEOUT) => {
    const end = Date.now() + ms;
    for (;;) {
      const v = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (v) return v;
      if (Date.now() > end) throw new Error("timed out waiting for " + what);
      await sleep(25);
    }
  };
  const L = `document.getElementById("log")`;
  const gap = () => ev(`${L}.scrollHeight - ${L}.scrollTop - ${L}.clientHeight`);
  const pill = () => ev(`!document.getElementById("tobottom").hidden`);
  const centre = () => ev(`(() => { const r = ${L}.getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
  // view is the first message with its top in the log and how far below the
  // log's top it is: what the reader is looking at.
  const view = () => ev(`(() => { const l = ${L}, t = l.getBoundingClientRect().top;
    const n = Array.from(l.querySelectorAll(".msg")).find((m) => m.getBoundingClientRect().top >= t + 4);
    return n ? { id: n.textContent.slice(0, 30), off: Math.round(n.getBoundingClientRect().top - t) } : null; })()`);

  await c.size(1280, 800);
  await c.nav(url + "/auth/login?next=/#/s/pc/s9");
  await until(`document.querySelectorAll("#log .msg").length >= 40`, "the chat to be drawn");
  await until(`window.HubLogSettled()`, "the log to settle");
  // The page has errors? A throw in the page fails the test (pageerrors.js).
  await ev(`(() => { window.__ev = []; for (const t of ["touchstart", "touchmove", "touchend", "wheel", "scroll"]) ${L}.addEventListener(t, () => window.__ev.push(t + ":" + Math.round(${L}.scrollTop)), true); return 1; })()`);
  const turn = new AbortController();
  fetch(poke + "/start", { signal: turn.signal }).catch(() => {});

  const toEnd = async () => {
    const p = await centre();
    for (let i = 0; i < 40; i++) {
      await c.wheel(p.x, p.y, 4000);
      await sleep(150);
      if ((await gap()) < 3 && !(await pill())) break;
    }
    await until(`${L}.scrollHeight - ${L}.scrollTop - ${L}.clientHeight < 3 && document.getElementById("tobottom").hidden`, "the log to be at its end and following");
    // It follows what streams: the end moves and the log goes with it.
    const before = await ev(`${L}.scrollHeight`);
    await until(`${L}.scrollHeight > ${before} + 40`, "the stream to grow the log");
    await until(`${L}.scrollHeight - ${L}.scrollTop - ${L}.clientHeight < 3`, "the log to follow the stream");
  };

  // Each way up, with the least a reader can do and with a good deal more.
  const ways = {
    wheel: (p, small) => c.wheel(p.x, p.y, small ? -15 : -300),
    key: async (p, small) => { await ev(`(() => { if (document.activeElement) document.activeElement.blur(); return 1; })()`); await c.click(p.x, p.y); await sleep(450); await c.key(small ? "ArrowUp" : "PageUp"); },
    touch: (p, small) => c.swipe(p.x, p.y, small ? 70 : 300),
  };
  for (const [name, up] of Object.entries(ways)) {
    if (process.env.SCROLLSNAP_WAYS && !process.env.SCROLLSNAP_WAYS.split(",").includes(name)) continue;
    for (const small of [true, false]) {
      const what = `${kind} ${name} ${small ? "a little" : "a lot"}`;
      await toEnd();
      const p = await centre();
      await ev(`(() => { window.__ev.length = 0; return 1; })()`);
      const g0 = await gap();
      await up(p, small);
      if (process.env.SCROLLSNAP_DEBUG) { await sleep(500); console.log(what, "gap", g0, "->", await gap(), JSON.stringify((await ev("window.__ev")).filter((x) => !/^scroll/.test(x)).slice(0, 12)), "pill", await pill()); }
      // The reader has left the end: the pill shows and the log is not at the end.
      await until(`!document.getElementById("tobottom").hidden`, what + ": the log to stop following");
      await sleep(400);
      assert.ok((await gap()) > 3, what + ": the log left the end");
      const start = await view();
      assert.ok(start, what + ": a message in view");
      const t0 = Date.now();
      let n = 0;
      while (Date.now() - t0 < watch) {
        await sleep(200);
        n++;
        // A box above the view grows now and then (a card opening, an image
        // loading, subagent progress): the reader's place does not move.
        if (n % 3 === 0) await ev(`(() => { const m = ${L}.querySelector(".msg"); if (m) m.style.minHeight = (m.getBoundingClientRect().height + 30) + "px"; return 1; })()`);
        const now = await view();
        assert.ok(now && now.id === start.id && Math.abs(now.off - start.off) <= 3, `${what}: the view moved from ${JSON.stringify(start)} to ${JSON.stringify(now)} after ${Date.now() - t0} ms`);
        assert.ok(await pill(), what + ": the log is following again after " + (Date.now() - t0) + " ms");
      }
      // A little back down that stays above the end does not follow it.
      await c.wheel(p.x, p.y, 120);
      await sleep(600);
      assert.ok(await pill(), what + ": a short way down is not the end");
      const g = await gap();
      assert.ok(g > 30, what + ": still above the end, gap " + g);
      // The reader's own way to the end, and the log follows again.
      await toEnd();
      assert.ok(!(await pill()), what + ": the pill is gone at the end");
    }
  }

  // The jump button also follows again.
  {
    const p = await centre();
    await c.wheel(p.x, p.y, -600);
    await until(`!document.getElementById("tobottom").hidden`, "the pill to show");
    await sleep(700); // the wheel's smooth scroll is over
    await ev(`(() => { document.getElementById("tobottom").click(); return 1; })()`);
    await until(`${L}.scrollHeight - ${L}.scrollTop - ${L}.clientHeight < 3 && document.getElementById("tobottom").hidden`, "the jump button to follow the end");
  }
  // The subagent's panel is the same chat view: the reader who scrolls up in
  // it stays there while it grows, and only the reader's way down follows the end.
  {
    const P = `document.querySelector(".act .mc-log")`;
    if (!(await ev(`!!document.querySelector(".act .row-head")`))) await ev(`(() => { document.getElementById("actbtn").click(); return 1; })()`);
    await until(`document.querySelector(".act .row-head")`, "the subagent row");
    if (!(await ev(`!!${P}`))) await ev(`(() => { document.querySelector(".act .row-head").click(); return 1; })()`);
    await until(`${P} && ${P}.querySelectorAll(".msg").length >= 10`, "the subagent's steps");
    const pc = () => ev(`(() => { const r = ${P}.getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
    const pgap = () => ev(`${P}.scrollHeight - ${P}.scrollTop - ${P}.clientHeight`);
    const ppill = () => ev(`(() => { const b = ${P}.parentNode.querySelector(".tobottom"); return !!b && !b.hidden; })()`);
    const grow = (text) => ev(`(() => { const d = document.createElement("div"); d.className = "msg assistant"; d.textContent = ${JSON.stringify(text)}; ${P}.append(d); return 1; })()`);
    let p = await pc();
    for (let i = 0; i < 30 && (await pgap()) >= 3; i++) { await c.wheel(p.x, p.y, 4000); await sleep(150); }
    await grow("tail");
    await until(`${P}.scrollHeight - ${P}.scrollTop - ${P}.clientHeight < 3`, "the panel to follow its end");
    await c.wheel(p.x, p.y, -15);
    await until(`(() => { const b = ${P}.parentNode.querySelector(".tobottom"); return b && !b.hidden; })()`, "the panel's jump button to show");
    await sleep(700); // the wheel's smooth scroll is over
    const top0 = await ev(`${P}.scrollTop`);
    for (let i = 0; i < 20; i++) { await grow("streamed " + i); await sleep(100); }
    const top1 = await ev(`${P}.scrollTop`);
    assert.ok(Math.abs(top1 - top0) <= 3, `the panel moved from ${top0} to ${top1} while the reader was above its end`);
    assert.ok(await ppill(), "the panel's jump button stays");
    for (let i = 0; i < 30 && (await pgap()) >= 3; i++) { await c.wheel(p.x, p.y, 4000); await sleep(150); }
    await until(`(() => { const b = ${P}.parentNode.querySelector(".tobottom"); return b && b.hidden; })()`, "the panel to follow again at its end");
  }
  turn.abort();
  console.log("ok");
  c.close();
  process.exit(0);
})().catch((e) => { console.error(e); try { proc.kill(); } catch (_) { /* gone */ } process.exit(1); });
