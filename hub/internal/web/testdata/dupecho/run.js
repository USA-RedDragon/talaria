"use strict";
// Drives the real hub page on a phone: headless Chrome with Pixel
// emulation and touch (DevTools protocol), or headless Firefox at phone
// size (WebDriver BiDi; picked when the path has "firefox" in it).
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR POKE_URL
// POKE_URL/start/<chat> starts a turn in the chat as another app does,
// POKE_URL/script/ended makes the next steer find that turn over,
// POKE_URL/tool/<chat>/<id> runs one tool round of the running turn.
// Asserts that a message sent while a turn runs, which then runs as the
// next turn, and a steer sent after it, leave the first message once in
// the chat: live, after a stream reconnect and after a reload.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir, poke] = process.argv.slice(2);
const kind = /firefox/.test(bin) ? "firefox" : "chrome";
const shotPrefix = kind === "chrome" ? process.env.STEERORDER_SHOT : "";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const W = 412;
const H = 915;

// The page records the kind of each chat event it gets and the chat it is for.
const preload = `() => {
  const E = window.EventSource;
  window.__kinds = [];
  window.EventSource = function (u, o) {
    const s = new E(u, o);
    s.addEventListener("message", (m) => { try { const e = JSON.parse(m.data); window.__kinds.push({ k: e.kind, u: String(u).split("/").slice(-2, -1)[0] }); } catch (_) { /* not ours */ } });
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
      return { ev: c.ev, send: c.send, nav: (u) => c.send("Page.navigate", { url: u }), reload: () => c.send("Page.reload", {}), tap, close: c.close };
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
      if (Date.now() > end) throw new Error(`${kind}: timed out waiting for ${what}; last ${JSON.stringify(last)}; log tail: ${JSON.stringify(await ev(`document.getElementById("log").innerText.slice(-600)`).catch(() => ""))}`);
      await sleep(25);
    }
  };
  const frames = (n = 3) => ev(`new Promise((res) => { let k = ${n}; const f = () => (--k > 0 ? requestAnimationFrame(f) : res(true)); requestAnimationFrame(f); })`);
  const hit = (path) => fetch(poke + path).then((r) => assert.strictEqual(r.status, 204, path));
  // order lists the chat's user bubbles and tool cards in the order they
  // show: "u:<text>" with "(dim)" for a bubble that reads as sending and
  // the line under it, "t:<tool id>" for a card.
  const order = () => ev(`Array.from(document.querySelectorAll("#log .msg.user, #log [data-ukey^='t:']")).map((n) => {
    if (n.matches("[data-ukey^='t:']")) return n.dataset.ukey;
    let next = n.nextElementSibling;
    while (next && !next.classList.contains("msg") && !next.classList.contains("queued") && !next.matches("[data-ukey^='t:']")) next = next.nextElementSibling;
    const line = next && next.classList.contains("queued") ? " [" + next.firstChild.textContent.trim() + "]" : "";
    return "u:" + n.innerText.trim().split("\\n")[0] + (n.classList.contains("pending") ? " (dim)" : "") + line;
  })`);
  const heard = (id, from) => `window.__kinds.slice(${from}).some((k) => k.u === "${id}" && (k.k === "snapshot" || k.k === "snapshot.same"))`;
  const open = async (id, title, ready) => {
    const from = await ev(`(() => { const n = window.__kinds.length; location.hash = "#/s/pc/${id}"; return n; })()`);
    await until(`location.hash === "#/s/pc/${id}" && document.getElementById("title").textContent === ${JSON.stringify(title)} && !document.querySelector("#log .loading") && document.querySelector("#log .msg")?.checkVisibility({visibilityProperty:true}) && ${heard(id, from)}${ready ? " && (" + ready + ")" : ""}`, `${id} to be drawn`);
    await frames(4);
  };
  const send = async (text) => {
    await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = ${JSON.stringify(text)}; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
    await until(`!document.getElementById("send").disabled`, "the send button");
    const b = await ev(`(() => { const r = document.getElementById("send").getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
    await c.tap(b.x, b.y);
    await until(`document.getElementById("input").value === ""`, "the message box to empty after " + JSON.stringify(text));
  };
  const sentToTurn = (n) => until(`Array.from(document.querySelectorAll("#log .queued")).filter((q) => q.textContent.includes("Sent to the running turn")).length === ${n}`, n + " steers marked sent to the running turn");
  // mine keeps the entries of the turn under test: its cards and steers.
  const mine = (id, list) => list.filter((x) => x.startsWith("t:" + id + "-") || x.includes(id + " steer"));
  const shoot = async (name) => {
    if (!shotPrefix) return;
    for (const [w, h, mobile] of [[W, H, true], [1280, 900, false]]) {
      await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: mobile ? 2.625 : 1, mobile });
      for (const scheme of ["light", "dark"]) {
        await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
        await frames(6);
        await ev(`(() => { const l = document.getElementById("log"); l.scrollTop = l.scrollHeight; return 1; })()`);
        await frames(6);
        const r = await c.send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(`${shotPrefix}${name}-${w}-${scheme}.png`, Buffer.from(r.data, "base64"));
      }
    }
    await c.send("Emulation.setDeviceMetricsOverride", { width: W, height: H, deviceScaleFactor: 2.625, mobile: true });
    await c.send("Emulation.setEmulatedMedia", { features: [] });
    await frames(4);
  };

  await c.nav(url + "/auth/login?next=/");
  await until(`document.querySelectorAll('#sessions a.go[href="#/s/pc/dup"]').length === 1`, "the chat list");
  await until(`innerWidth === ${W}`, "the phone size");

  const FIRST = "run slow";
  const count = () => ev(`Array.from(document.querySelectorAll("#log .msg.user")).filter((n) => n.innerText.trim().split("\\n")[0] === ${JSON.stringify(FIRST)}).length`);
  const users = () => ev(`Array.from(document.querySelectorAll("#log .msg.user")).map((n) => n.innerText.trim().split("\\n")[0] + (n.classList.contains("pending") ? " (dim)" : ""))`);
  const settled = async (what) => {
    await frames(6);
    assert.strictEqual(await count(), 1, `${kind}: ${what}: the first message shows once; got ${JSON.stringify(await users())}`);
  };

  await open("dup", "Dup chat");
  await send(FIRST);
  await until(`Array.from(document.querySelectorAll("#log .msg.user")).some((n) => n.innerText.trim().startsWith(${JSON.stringify(FIRST)}) && !n.classList.contains("pending"))`, "the first message to start its turn");
  const reload = async (what, ready) => {
    await ev(`(window.__old = true)`);
    await c.reload();
    await until(`!window.__old && document.getElementById("title").textContent === "Dup chat" && !document.querySelector("#log .loading") && document.querySelector("#log .msg")?.checkVisibility({visibilityProperty:true}) && ${heard("dup", 0)}${ready ? " && (" + ready + ")" : ""}`, "the chat after a reload: " + what);
    await settled(what);
  };
  // Reload while the turn runs, at each step of it: A only in the open turn, after a tool round, with B sent and
  // not yet stored, with B stored, and after a later round.
  await settled("live, A sent");
  await reload("reload with only A");
  await hit("/tool/dup/a");
  await until(`document.querySelectorAll("#log [data-ukey='t:a']").length === 1`, "the first tool round");
  await reload("reload after a tool round", `document.querySelectorAll("#log [data-ukey='t:a']").length === 1`);
  await send("wrong chat");
  await sentToTurn(1);
  await settled("live, B sent");
  await reload("reload with B not stored yet");
  await hit("/tool/dup/b");
  await until(`document.querySelectorAll("#log [data-ukey='t:b']").length === 1`, "the tool round that reads the steer");
  await settled("live, B stored");
  await reload("reload with B stored", `document.querySelectorAll("#log [data-ukey='t:b']").length === 1`);
  await hit("/tool/dup/c");
  await until(`document.querySelectorAll("#log [data-ukey='t:c']").length === 1`, "a later tool round");
  await settled("after a later tool round");
  await reload("reload after a later round", `document.querySelectorAll("#log [data-ukey='t:c']").length === 1`);
  console.log(kind + ": ok");
  c.close();
})().catch((e) => {
  console.error(e && e.stack ? e.stack : e);
  try { proc.kill(); } catch (_) { /* gone */ }
  process.exit(1);
});
