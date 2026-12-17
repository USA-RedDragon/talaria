"use strict";
// Drives the real hub page on a phone: headless Chrome with mobile
// emulation and touch (DevTools protocol), or headless Firefox at phone
// size (WebDriver BiDi; picked when the path has "firefox" in it).
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR POKE_URL
// A picture sent alone (no words) to a running turn is steered as a file note; once the
// turn read it, no bubble reads as still sending: back in the chat, after a reload, and
// when it was sent in one batch with typed steers.
const assert = require("assert");
const [bin, url, dir, poke] = process.argv.slice(2);
const kind = /firefox/.test(bin) ? "firefox" : "chrome";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const W = 412;
const H = 915;

// The page records the kind of each chat event it gets and the chat it is for.
const preload = `() => {
  const E = window.EventSource;
  window.__kinds = [];
  window.EventSource = function (u, o) {
    const s = new E(u, o);
    s.addEventListener("message", (m) => { try { const e = JSON.parse(m.data); if (!e.provisional) window.__kinds.push({ k: e.kind, u: String(u).split("/").slice(-2, -1)[0] }); } catch (_) { /* not ours */ } });
    return s;
  };
  window.EventSource.prototype = E.prototype;
}`;

function driver() {
  if (kind === "firefox") {
    const { proc, connect } = require("../bidi.js").launch(bin, dir);
    return {
      proc,
      connect: async () => {
        const c = await connect();
        await c.send("script.addPreloadScript", { functionDeclaration: preload });
        await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: W, height: H }, devicePixelRatio: 2.625 });
        return { ev: c.ev, nav: (u) => c.goto(u), reload: () => c.send("browsingContext.reload", { context: c.context, wait: "complete" }), tap: c.click, close: c.close };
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
      await c.send("Emulation.setUserAgentOverride", { userAgent: "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36" });
      await c.send("Emulation.setDeviceMetricsOverride", { width: W, height: H, deviceScaleFactor: 2.625, mobile: true });
      await c.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
      const tap = async (x, y) => {
        await c.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x, y }] });
        await c.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      };
      return { ev: c.ev, nav: (u) => c.send("Page.navigate", { url: u }), reload: () => c.send("Page.reload", {}), tap, close: c.close };
    },
  };
}

const { proc, connect } = driver();
(async () => {
  const c = await connect();
  const { ev } = c;
  const until = async (expr, what, ms = 30000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`).catch(() => false);
      if (last) return last;
      if (Date.now() > end) throw new Error(`${kind}: timed out waiting for ${what}; last ${JSON.stringify(last)}; log tail: ${JSON.stringify(await ev(`document.getElementById("log").innerText.slice(-400)`).catch(() => ""))}`);
      await sleep(25);
    }
  };
  const frames = (n = 3) => ev(`new Promise((res) => { let k = ${n}; const f = () => (--k > 0 ? requestAnimationFrame(f) : res(true)); requestAnimationFrame(f); })`);
  const hit = (path) => fetch(poke + path).then((r) => assert.strictEqual(r.status, 204, path));
  // The page's clock runs ahead by skew ms from here on, as ten minutes passing would.
  const skew = (ms) => ev(`(() => { const n = window.__now0 || (window.__now0 = Date.now.bind(Date)); window.__skew = ${ms}; Date.now = () => n() + window.__skew; return 1; })()`);
  // pending lists the bubbles that read as sending: dimmed, without a time.
  const target = require("../target.js")(ev);
  // An empty result is valid, but only once the transcript itself is visible.
  const pending = async () => (await target.texts("#log", {within:".msg.user.pending"})).map(s => s.trim());
  const bubbles = async text => (await target.texts("#log", {within:".msg.user"})).filter(s => s.includes(text)).length;
  // A chat is drawn when its title shows and its rows are there, not a loading state.
  // The hub's word on the chat came: a snapshot, or snapshot.same for a
  // chat the page shows as it is.
  const heard = (id, from) => `window.__kinds.slice(${from}).some((k) => k.u === "${id}" && (k.k === "snapshot" || k.k === "snapshot.same"))`;
  const open = async (id, title, ready) => {
    const from = await ev(`(() => { const n = window.__kinds.length; location.hash = "#/s/pc/${id}"; return n; })()`);
    await until(`location.hash === "#/s/pc/${id}" && document.getElementById("title").textContent === ${JSON.stringify(title)} && !document.querySelector("#log .loading") && document.querySelectorAll("#log .msg").length > 0 && ${heard(id, from)}${ready ? " && (" + ready + ")" : ""}`, `${id} to be drawn`);
    await frames(4);
  };
  const send = async (text) => {
    await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = ${JSON.stringify(text)}; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
    await until(`!document.getElementById("send").disabled`, "the send button");
    const b = await ev(`(() => { const r = document.getElementById("send").getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
    await c.tap(b.x, b.y);
    await until(`document.getElementById("input").value === ""`, "the message box to empty after " + JSON.stringify(text));
  };
  const steered = `document.querySelectorAll("#log .queued").length`;
  const sentToTurn = (n) => until(`Array.from(document.querySelectorAll("#log .queued")).filter((q) => q.textContent.includes("Sent to the running turn")).length === ${n}`, n + " steers marked sent to the running turn");

  // A one-pixel PNG as a file the composer takes.
  const attach = (name) => ev(`(() => { const b = atob("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="); const a = new Uint8Array(b.length); for (let i = 0; i < b.length; i++) a[i] = b.charCodeAt(i); const dt = new DataTransfer(); dt.items.add(new File([a], ${JSON.stringify(name)}, { type: "image/png" })); const f = document.getElementById("files"); f.files = dt.files; f.dispatchEvent(new Event("change", { bubbles: true })); return 1; })()`);
  const tapSend = async () => {
    await until(`!document.getElementById("send").disabled`, "the send button");
    const b = await ev(`(() => { const r = document.getElementById("send").getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
    await c.tap(b.x, b.y);
  };
  const sendPic = async (name) => {
    await attach(name);
    await tapSend();
    await until(`document.querySelectorAll("#log .msg.user.pending").length === 0 || document.querySelectorAll("#log .queued").length > 0`, "the picture to be taken");
  };
  const sendText = async (text) => {
    await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = ${JSON.stringify(text)}; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
    await tapSend();
    await until(`document.getElementById("input").value === ""`, "the message box to empty");
  };
  // The user bubbles that show a picture (not the history's words).
  const picBubbles = () => ev(`Array.from(document.querySelectorAll("#log .msg.user")).filter((b) => b.querySelector(".atts, img")).length`);

  const summarized = () => ev(`Array.from(document.querySelectorAll("#log .note, #log [data-kind=compaction], #log .notice")).filter((n) => /summarized/i.test(n.innerText)).length`);
  const goalCards = () => ev(`Array.from(document.querySelectorAll("#log *")).filter((n) => n.children.length === 0 && /Goal continues/.test(n.textContent)).length`);
  const sendsOf = (name) => ev(`Array.from(document.querySelectorAll("#log .msg.user")).filter((b) => b.innerText.includes(${JSON.stringify(name)})).length`);
  const clean = async (what) => {
    assert.strictEqual(await summarized(), 0, kind + ": " + what + ": a compaction notice drew with no compaction");
    assert.strictEqual(await goalCards(), 0, kind + ": " + what + ": a Goal continues card drew with no goal");
    assert.strictEqual(await picBubbles(), 1, kind + ": " + what + ": the picture message shows once");
    assert.deepStrictEqual(await pending(), [], kind + ": " + what + ": a bubble reads as still sending");
  };

  await c.nav(url + "/auth/login?next=/");
  await until(`document.querySelectorAll('#sessions a.go[href="#/s/pc/work"]').length === 1`, "the chat list");
  await until(`innerWidth === ${W}`, "the phone size");

  // Hermes answers session.resume of "work" slowly from here on, past the hub's call timeout,
  // while two more viewers hold the chat open.
  await open("returning", "Returning");
  await hit("/start/returning");
  await until(`window.__kinds.some(k => k.u === "returning" && k.k === "message.start")`, "the start before switching");
  await open("work", "Storm");
  await hit("/slow/on");
  await hit("/finish/returning");
  const backAt = Date.now();
  await open("returning", "Returning", `document.getElementById("log").innerText.includes("reply while away")`);
  console.log(kind + ": caught up after " + (Date.now() - backAt) + " ms");
  assert.strictEqual((await target.texts("#log", {within:".msg.assistant"})).filter(s => s.includes("reply while away")).length, 1);
  await open("work", "Storm");
  await hit("/start/work");
  await until(`document.getElementById("subtitle").textContent !== ""`, "the turn to run");
  await sendPic("shot.png");
  await sentToTurn(1);
  await clean("while the turn runs");
  for (let i = 0; i < 2; i++) {
    await open("elsewhere", "Other");
    await open("work", "Storm");
    await clean("back in the chat, round " + (i + 1));
  }
  await ev(`(window.__old = true)`);
  await c.reload();
  await until(`!window.__old && document.getElementById("title").textContent === "Storm" && !document.querySelector("#log .loading") && document.querySelectorAll("#log .msg").length > 0 && ${heard("work", 0)}`, "the chat after a reload");
  await frames(4);
  // The hub answers the reload from what it has while Hermes is slow: the picture may not be
  // there yet, but it never shows twice, no notice or goal card is drawn, and it settles to one.
  {
    let most = 0, settled = false;
    for (let i = 0; i < 200 && !(settled && i > 60); i++) {
      const n = await picBubbles();
      most = Math.max(most, n);
      assert.ok(n <= 1, kind + ": after a reload, the picture shows " + n + " times");
      assert.strictEqual(await summarized(), 0, kind + ": after a reload, a compaction notice drew");
      assert.strictEqual(await goalCards(), 0, kind + ": after a reload, a Goal continues card drew");
      if (n === 1) settled = true;
      await sleep(50);
    }
    assert.ok(settled, kind + ": after a reload, the picture never came back");
  }
  await clean("after a reload");
  await hit("/finish/work");
  await open("elsewhere", "Other");
  await open("work", "Storm", `!(${steered})`);
  await clean("after the turn ended");
  console.log(kind + ": ok");
  c.close();
})().catch((e) => {
  console.error(e && e.stack ? e.stack : e);
  try { proc.kill(); } catch (_) { /* gone */ }
  process.exit(1);
});
