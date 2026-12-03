"use strict";
// Drives the real hub page in headless Chrome or Firefox and checks the
// view report: a log moved off the newest message by the page itself,
// long after the chat opened and with nobody touching it, produces exactly
// one report that goes through fetch to the hub; a real wheel scroll
// produces none.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR MODE
// MODE is jump (a script moves the log), burst (a pinned log is drawn again and grows by more than a screen in one frame), wheel (the reader scrolls up),
// mid (the reader scrolls up, presses something outside the log, and a
// script then throws the log more than a screen further up: one jump
// report), grow (a wheel up while 4000 px go in above the reader before
// the page judged its scroll; the reader stays put), shrink and
// shrinktouch (Chrome only, a finger on a phone: 4000 px of messages
// above the reader go away as the log scrolls; the reader stays put), swipe (Chrome only: a finger swipes up on a phone while older
// rows render above; the reader stays put) or hand (Alt+J sends the record by hand, with a toast).
// Prints ok when the page's own count is right; the Go test counts the
// lines the hub logged.
const assert = require("assert");
const [bin, url, dir, mode] = process.argv.slice(2);
const kind = /firefox/.test(bin) ? "firefox" : "chrome";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const W = 1504;
const H = 1002;

const preload = `() => {
  window.__reports = [];
  window.__answers = [];
  const f0 = window.fetch;
  window.fetch = function (u, o) {
    const p = f0.apply(this, arguments);
    if (String(u).includes("/api/view-report")) {
      const b = JSON.parse(o.body);
      window.__reports.push({ kind: b.kind, why: b.why, keepalive: !!o.keepalive, body: o.body });
      p.then((r) => window.__answers.push({ kind: b.kind, status: r.status }), () => window.__answers.push({ kind: b.kind, status: 0 }));
    }
    return p;
  };
}`;

function driver() {
  if (kind === "firefox") {
    const { proc, connect } = require("../bidi.js").launch(bin, dir);
    return {
      proc,
      connect: async () => {
        const c = await connect();
        await c.send("script.addPreloadScript", { functionDeclaration: preload });
        await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: W, height: H }, devicePixelRatio: 1.5 });
        const wheel = (x, y, dy) => c.send("input.performActions", { context: c.context, actions: [{ type: "wheel", id: "w", actions: [{ type: "scroll", x: Math.round(x), y: Math.round(y), deltaX: 0, deltaY: dy }] }] });
        // altJ presses Alt+J on the keyboard, as a person does.
        const altJ = () => c.send("input.performActions", { context: c.context, actions: [{ type: "key", id: "kb", actions: [{ type: "keyDown", value: "\uE00A" }, { type: "keyDown", value: "j" }, { type: "keyUp", value: "j" }, { type: "keyUp", value: "\uE00A" }] }] });
        return { ev: c.ev, nav: (u) => c.goto(u), wheel, altJ, close: c.close };
      },
    };
  }
  const { proc, connect } = require("../cdp.js").launch(bin, dir);
  return {
    proc,
    connect: async () => {
      const c = await connect();
      await c.send("Page.enable");
      await c.send("Page.addScriptToEvaluateOnNewDocument", { source: "(" + preload + ")()" });
      if (mode === "swipe" || mode === "shrinktouch") {
        // A phone: touch only, as Chrome on Android.
        await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.6, mobile: true });
        await c.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
        // A phone's CPU: a frame's work can outlast the frame, so older
        // rows go in while the finger's scroll waits to be judged.
        await c.send("Emulation.setCPUThrottlingRate", { rate: 6 });
      } else await c.send("Emulation.setDeviceMetricsOverride", { width: W, height: H, deviceScaleFactor: 1.5, mobile: false });
      return {
        ev: c.ev,
        // A finger that drags the log down by dy px (the view goes up).
        // Several strokes from y, 20 px a frame, as a thumb reading up.
        swipe: async (x, y, dy) => {
          const touch = (type, ty) => c.send("Input.dispatchTouchEvent", { type, touchPoints: type === "touchEnd" ? [] : [{ x: Math.round(x), y: Math.round(ty), id: 1, radiusX: 4, radiusY: 4, force: 1 }] });
          for (let done = 0; done < dy; done += 400) {
            await touch("touchStart", y);
            for (let k = 1; k <= 20; k++) {
              await sleep(16);
              await touch("touchMove", y + 20 * k);
            }
            await touch("touchEnd", y + 400);
            await sleep(120);
          }
        },
        nav: (u) => c.send("Page.navigate", { url: u }),
        wheel: (x, y, dy) => c.send("Input.dispatchMouseEvent", { type: "mouseWheel", x, y, deltaX: 0, deltaY: dy }),
        altJ: async () => {
          await c.send("Input.dispatchKeyEvent", { type: "rawKeyDown", key: "Alt", code: "AltLeft", windowsVirtualKeyCode: 18, modifiers: 1 });
          await c.send("Input.dispatchKeyEvent", { type: "rawKeyDown", key: "j", code: "KeyJ", windowsVirtualKeyCode: 74, modifiers: 1 });
          await c.send("Input.dispatchKeyEvent", { type: "keyUp", key: "j", code: "KeyJ", windowsVirtualKeyCode: 74, modifiers: 1 });
          await c.send("Input.dispatchKeyEvent", { type: "keyUp", key: "Alt", code: "AltLeft", windowsVirtualKeyCode: 18, modifiers: 0 });
        },
        close: c.close,
      };
    },
  };
}

const { proc, connect } = driver();
(async () => {
  const c = await connect();
  const { ev } = c;
  const until = async (expr, what, ms = 30000) => {
    const end = Date.now() + ms;
    for (;;) {
      const v = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (v) return v;
      if (Date.now() > end) throw new Error("timed out waiting for " + what);
      await sleep(25);
    }
  };
  await c.nav(url + "/auth/login?next=/#/s/pc/long1");
  await until(`location.hash === "#/s/pc/long1" && !document.querySelector("#log .loading") && document.querySelectorAll("#log .msg").length > 5`, "long1 drawn");
  await until(`window.__reports.some((r) => r.kind === "loaded")`, "the page loaded report");
  // Well past the open: the report is not only for the first seconds.
  // The shrink modes are about the reader's own scroll, which ends the
  // open at once.
  await sleep(mode.startsWith("shrink") ? 1500 : 16500);
  const gap = () => ev(`(() => { const l = document.getElementById("log"); return Math.round(l.scrollHeight - l.scrollTop - l.clientHeight); })()`);
  assert.ok((await gap()) <= 24, "the chat is not at its newest message before the test moves it");
  const left = () => ev(`window.__reports.filter((r) => r.kind === "left")`);
  if (mode === "jump") {
    await ev(`(() => { const l = document.getElementById("log"); l.scrollTop -= 400; return 1; })()`);
    await until(`window.__reports.some((r) => r.kind === "left")`, "the view report", 10000);
    // Back to the end and away again inside 30 s: no second report.
    await sleep(600);
    await ev(`(() => { const l = document.getElementById("log"); l.scrollTop = l.scrollHeight; return 1; })()`);
    await sleep(600);
    await ev(`(() => { const l = document.getElementById("log"); l.scrollTop -= 400; return 1; })()`);
    await sleep(1500);
    const rs = await left();
    assert.strictEqual(rs.length, 1, "reports: " + rs.length);
    assert.ok(rs[0].keepalive, "the report goes with keepalive");
    const b = JSON.parse(rs[0].body);
    for (const k of ["chat", "ms", "up", "vis", "nav", "reconnect60", "loaded60", "trail", "stack", "gap"]) assert.ok(k in b, "no " + k + " in the report");
    assert.ok(b.up > 16000, "up = " + b.up);
    assert.ok(/^[0-9a-f]{8}$/.test(b.chat), "chat = " + b.chat);
    assert.ok(!rs[0].body.includes("long1"), "the report names the chat");
    await until(`window.__answers.some((a) => a.kind === "left" && a.status === 204)`, "the hub's answer");
  } else if (mode === "burst") {
    // A reader at the newest message, the log pinned, and a snapshot draws
    // the log again: none of the rows the reader looked at is there (the
    // reader's place is lost), and the log is laid out short at first, then
    // grows by more than a screen (rows that were estimated get their real
    // size). The page's own observers put the log back at the end within
    // that frame, before it is painted: the view never left the newest
    // message, and a report that judged the log before them is not the
    // reader's. The write of scrollTop asks for the report's look in the
    // next frame, ahead of the page's own pin.
    await ev(`(() => { requestAnimationFrame(() => { const l = document.getElementById("log"); requestAnimationFrame(() => { const d = document.createElement("div"); d.style.cssText = "flex:none;height:1000px"; l.replaceChildren(d); l.scrollTop = l.scrollHeight; d.style.height = "3400px"; }); l.scrollTop = l.scrollTop; }); return 1; })()`);
    await sleep(2500);
    const g = await gap();
    assert.ok(g <= 24, "after the log was drawn again and grew the log is " + g + " px from its end");
    const js = await ev(`window.__reports.filter((r) => r.kind === "jump").map((r) => r.body)`);
    assert.strictEqual(js.length, 0, "a pinned log drawn again that grew within a frame was reported as a jump: " + js.join("\n").slice(0, +(process.env.VR_DUMP || 600)));
  } else if (mode === "grow") {
    // The reader wheels up from the newest message, and right as the first
    // scroll event comes, before the page has judged it, 4000 px go in
    // above the reader (older rows, a box of them laid out, an image): the
    // reader stays on what the wheel brought into view.
    await ev(`(() => { const l = document.getElementById("log"); let armed = true; l.addEventListener("scroll", () => { if (!armed) return; armed = false; const d = document.createElement("div"); d.style.height = "4000px"; l.prepend(d); }, { passive: true }); return 1; })()`);
    const box = await ev(`(() => { const r = document.getElementById("log").getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
    await c.wheel(box.x, box.y, -600);
    await sleep(2500);
    const g = await gap();
    assert.ok(g > 300 && g < 1400, "after a 600 px wheel with 4000 px put in above, the log is " + g + " px from its end");
  } else if (mode === "shrink" || mode === "shrinktouch") {
    // The reader is a little above the newest message, and right as the
    // next wheel or finger move scrolls the log, 4000 px above the reader
    // go away (a reply that ends draws shorter, a box folds; here the
    // first messages of the log): the browser
    // drops scrollTop to the shorter log's end. That drop is the page's,
    // not the reader's: the reader stays on what they read.
    const box = await ev(`(() => { const r = document.getElementById("log").getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + (${mode === "shrink"} ? r.height / 2 : 60) }; })()`);
    const move = (dy) => (mode === "shrink" ? c.wheel(box.x, box.y, -dy) : c.swipe(box.x, box.y, dy));
    await move(400);
    await sleep(2500);
    const g0 = await gap();
    assert.ok(g0 > 100 && g0 < 3000, "the reader did not move up from the newest message: " + g0);
    // The first message in view and where it is.
    const at = `(() => { const l = document.getElementById("log"); const top = l.getBoundingClientRect().top; const n = window.__ref || [...l.querySelectorAll(".msg")].find((m) => m.getBoundingClientRect().bottom > top + 1); window.__ref = n; return Math.round(n.getBoundingClientRect().top - top); })()`;
    const y0 = await ev(at);
    // The messages at the top of the log that make 4000 px.
    const gone = await ev(`(() => { const l = document.getElementById("log"); window.__gone = []; let h = 0; for (const n of l.children) { if (h >= 4000 || n === window.__ref) break; window.__gone.push(n); h += n.getBoundingClientRect().height; } return Math.round(h); })()`);
    assert.ok(gone >= 4000, "the log has too little above the reader for the test: " + gone);
    await ev(`(() => { const l = document.getElementById("log"); let armed = true; l.addEventListener("scroll", () => { if (!armed) return; armed = false; for (const n of window.__gone) n.remove(); }, { passive: true }); return 1; })()`);
    await move(mode === "shrink" ? 40 : 400);
    await sleep(2500);
    const y1 = await ev(at);
    const lim = mode === "shrink" ? 300 : 1500;
    assert.ok(Math.abs(y1 - y0) < lim, "with 4000 px gone above the reader during a " + (mode === "shrink" ? "40 px wheel" : "400 px swipe") + ", what the reader read moved " + (y1 - y0) + " px (gap was " + g0 + ")");
    const js = await ev(`window.__reports.filter((r) => r.kind === "jump").map((r) => r.body)`);
    assert.strictEqual(js.length, 0, "a reader's scroll was reported as a jump: " + js.join("\n").slice(0, +(process.env.VR_DUMP || 600)));
  } else if (mode === "swipe") {
    // A finger swipes up from the newest message while older rows render
    // above: the reader stays on what the swipe brought into view.
    const box = await ev(`(() => { const r = document.getElementById("log").getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + 60 }; })()`);
    await c.swipe(box.x, box.y, 2800);
    await sleep(2500);
    const g = await gap();
    const js = await ev(`window.__reports.filter((r) => r.kind === "jump").map((r) => r.body)`);
    assert.strictEqual(js.length, 0, "a finger's swipe was reported as a jump: " + js.join("\n").slice(0, +(process.env.VR_DUMP || 600)));
    assert.ok(g > 1800 && g < 4200, "after a 2800 px swipe the log is " + g + " px from its end");
    assert.strictEqual((await left()).length, 0, "a reader's swipe was reported as a leave");
  } else if (mode === "mid" || mode === "hand") {
    const box = await ev(`(() => { const r = document.getElementById("log").getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
    await c.wheel(box.x, box.y, -1500);
    await until(`(() => { const l = document.getElementById("log"); return l.scrollHeight - l.scrollTop - l.clientHeight > 100; })()`, "the wheel to move the log");
    await sleep(2500);
    if (await ev(`document.getElementById("log").scrollTop < 1.7 * document.getElementById("log").clientHeight`)) {
      await c.wheel(box.x, box.y, 1200);
      await sleep(2500);
    }
    const text = (b) => b.includes("answer that fills") || b.includes("question x") || b.includes("long1");
    if (mode === "mid") {
      // A press outside the log, then the page itself moves the reader.
      await ev(`(() => { document.getElementById("title").dispatchEvent(new PointerEvent("pointerdown", { bubbles: true })); return 1; })()`);
      const by = await ev(`(() => { const l = document.getElementById("log"); const by = Math.round(Math.min(l.scrollTop - 10, 1.6 * l.clientHeight)); l.scrollTop -= by; return by / l.clientHeight; })()`);
      assert.ok(by > 1.05, "the log has too little above the reader for the test: " + by);
      await until(`window.__reports.some((r) => r.kind === "jump")`, "the jump report", 10000);
      await sleep(1000);
      const rs = await ev(`window.__reports.filter((r) => r.kind === "jump" && r.why === "jump")`);
      assert.strictEqual(rs.length, 1, "jump reports: " + rs.length);
      const b = JSON.parse(rs[0].body);
      assert.strictEqual(b.why, "jump");
      assert.ok(b.d > 0 && b.from && b.to && b.from.top > b.to.top, "the report has no move: " + rs[0].body.slice(0, 400));
      assert.ok(Array.isArray(b.ring) && b.ring.some((e) => e[1] === "i" && e[2] === "x"), "the press outside the log is not in the ring");
      assert.ok(b.ring.some((e) => e[1] === "gw"), "the wheel is not in the ring");
      assert.ok(!text(rs[0].body), "the report holds chat text");
      assert.ok(/\.js:\d+[^"]*=\d+/.test(JSON.stringify(b.ring)), "the ring has no scrollTop write with its call site");
      await until(`window.__answers.some((a) => a.kind === "jump" && a.status === 204)`, "the hub's answer");
    } else {
      await c.altJ();
      await until(`window.__reports.some((r) => r.kind === "manual")`, "the manual report", 10000);
      // The toast is there and can be seen.
      await until(`(() => { const t = [...document.querySelectorAll(".toast")].find((n) => n.textContent.includes("Sent what just happened. Thanks.")); if (!t) return false; const r = t.getBoundingClientRect(); const s = getComputedStyle(t); return r.width > 0 && r.height > 0 && r.top >= 0 && s.visibility !== "hidden" && +s.opacity > 0.5; })()`, "the toast in view", 10000);
      const rs = await ev(`window.__reports.filter((r) => r.kind === "manual")`);
      const b = JSON.parse(rs[0].body);
      assert.ok(Array.isArray(b.ring) && b.ring.length > 3, "the manual report has no ring");
      assert.ok(!text(rs[0].body), "the report holds chat text");
      await until(`window.__answers.some((a) => a.kind === "manual" && a.status === 204)`, "the hub's answer");
    }
    const left = await ev(`window.__reports.filter((r) => r.kind === "left").length`);
    assert.strictEqual(left, 0, "a reader's own scroll up was reported as a leave");
  } else {
    const box = await ev(`(() => { const r = document.getElementById("log").getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
    await c.wheel(box.x, box.y, -1500);
    await until(`(() => { const l = document.getElementById("log"); return l.scrollHeight - l.scrollTop - l.clientHeight > 100; })()`, "the wheel to move the log");
    await sleep(2000);
    const rs = await left();
    assert.strictEqual(rs.length, 0, "a reader's scroll was reported");
    // As far from the newest message as the wheel went, not thrown into
    // the older rows that rendered above.
    const g = await gap();
    assert.ok(g > 1000 && g < 2600, "after a 1500 px wheel the log is " + g + " px from its end");
    // Older rows render above the reader during the wheel: the reader stays
    // on the rows the wheel brought into view.
    const js = await ev(`window.__reports.filter((r) => r.kind === "jump").map((r) => r.body)`);
    assert.strictEqual(js.length, 0, "a reader's scroll was reported as a jump: " + js.join("\n").slice(0, +(process.env.VR_DUMP || 600)));
  }
  const loaded = await ev(`window.__reports.filter((r) => r.kind === "loaded").length`);
  assert.strictEqual(loaded, 1, "page loaded reports: " + loaded);
  console.log("ok");
  c.close();
  process.exit(0);
})().catch((e) => { console.error(e); proc.kill(); process.exit(1); });
