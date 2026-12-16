"use strict";
// Drives the real hub page on a phone: headless Chrome with Pixel
// emulation and touch (DevTools protocol), or headless Firefox at phone
// size (WebDriver BiDi; picked when the path has "firefox" in it).
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR POKE_URL
// POKE_URL/start/<chat>/<input> starts a turn in the chat with that input, as
// Hermes does for a message another chat sent while the chat was busy.
// Asserts that such a message, which the transcript already shows as a card,
// stays one card when the turn starts with it: live and after a reload.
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
  const AGENT = "relift chat, cleanup and approval blocks";
  const target = require("../target.js")(ev);
  // The log is hidden while a chat is placed: read the cards once they show.
  const cardCount = async () => (await target.texts("#log [data-ukey^='n:']")).filter((t) => t.includes(AGENT) || t.includes("Message from")).length;
  const settled = async (what) => {
    await frames(6);
    assert.strictEqual(await cardCount(), 1, `${kind}: ${what}: the agent message shows as one card`);
    // The surviving card keeps its hop badge.
    await until(`Array.from(document.querySelectorAll("#log [data-ukey^='n:']")).some((n) => n.innerText.includes("hop 2"))`, `${what}: the hop badge`);
  };
  const open = async (id, title) => {
    await ev(`(() => { location.hash = "#/s/pc/${id}"; return 1; })()`);
    await until(`location.hash === "#/s/pc/${id}" && document.getElementById("title").textContent === ${JSON.stringify(title)} && !document.querySelector("#log .loading") && document.querySelectorAll("#log .msg").length > 0`, `${id} to be drawn`);
    await frames(4);
  };

  await c.nav(url + "/auth/login?next=/");
  await until(`document.querySelectorAll('#sessions a.go[href="#/s/pc/agentdup"]').length === 1`, "the chat list");
  await open("agentdup", "Agent dup chat");
  // The chat stored the message while it was busy; a card shows from the row.
  await until(`Array.from(document.querySelectorAll("#log [data-ukey^='n:']")).length >= 1`, "the stored agent message card");
  await settled("the stored row");
  // The turn that takes the queued message in then starts with the same input.
  await hit("/start/agentdup/hermes-hub-agent-am_d172eeaa890fc59d");
  await until(`document.querySelector("#log .msg.user") !== null`, "the chat to be drawn");
  await frames(8);
  await settled("after the turn started with it");
  if (shotPrefix) {
    await ev(`(() => { const l = document.getElementById("log"); l.scrollTop = l.scrollHeight; return 1; })()`);
    await frames(6);
    const r = await c.send("Page.captureScreenshot", { format: "png" });
    fs.writeFileSync(`${shotPrefix}dupcard-412.png`, Buffer.from(r.data, "base64"));
  }
  await ev(`(window.__old = true)`);
  await c.reload();
  await until(`!window.__old && document.getElementById("title").textContent === "Agent dup chat" && !document.querySelector("#log .loading") && document.querySelectorAll("#log [data-ukey^='n:']").length >= 1`, "the chat after a reload");
  await settled("after a reload");
  console.log(kind + ": ok");
  c.close();
})().catch((e) => {
  console.error(e && e.stack ? e.stack : e);
  try { proc.kill(); } catch (_) { /* gone */ }
  process.exit(1);
});
