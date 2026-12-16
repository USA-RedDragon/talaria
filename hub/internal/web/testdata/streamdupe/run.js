"use strict";
// Drives the real hub page in headless Chrome (a phone) or headless Firefox
// (BiDi, a desktop window): a reply streams in, the page's event stream is
// cut mid-reply and comes back, the reply ends. One bubble with the text
// Hermes stored must be on screen, list items on their own lines. Then a
// second page opens after Hermes stored a second reply but before it ended
// the turn: the stored row and the stream's replay must show it once.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR POKE_URL SESSION_ID
const assert = require("assert");
const http = require("http");
const [bin, url, dir, pokeURL, id] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const poke = (p) => new Promise((res, rej) => http.get(pokeURL + p, (r) => { r.resume(); r.on("end", res); }).on("error", rej));

// The proxy between the page and the hub; it can cut the event streams.
const up = new URL(url);
const streams = new Set();
const proxy = http.createServer((req, res) => {
  const isEvents = req.url.split("?")[0].endsWith("/events");
  const r = http.request({ host: up.hostname, port: up.port, path: req.url, method: req.method, headers: Object.assign({}, req.headers, { host: up.host }) }, (u) => {
    res.writeHead(u.statusCode, u.headers);
    u.pipe(res);
    if (isEvents) { streams.add(res); res.on("close", () => streams.delete(res)); }
    res.on("close", () => u.destroy());
  });
  r.on("error", () => res.destroy());
  req.pipe(r);
  res.on("close", () => r.destroy());
});
const cutEvents = () => { for (const s of streams) s.socket.destroy(); streams.clear(); };

(async () => {
  await new Promise((r) => proxy.listen(0, up.hostname, r));
  const purl = "http://" + up.hostname + ":" + proxy.address().port;
  const c = await open.connect();
  const { ev } = c;
  const until = async (expr, what, ms = 25000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}; log ${await ev(`document.getElementById("log").innerText`)}`);
      await sleep(50);
    }
  };
  if (firefox) await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  else {
    await c.send("Page.enable");
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2, mobile: true });
  }
  const nav = async (u) => { if (firefox) await c.goto(u); else await c.load(u, "true", "the page"); };
  await nav(url + "/auth/login?next=/");
  await until(`document.getElementById("composer")`, "the hub page");
  await nav(purl + "/#/s/pc/" + id);
  await until(`!document.getElementById("composer").hidden && !document.getElementById("log").hidden && document.querySelector("#log .msg.user")`, "the chat");
  // The log stays hidden while the chat is placed, and innerText of hidden rows is empty.
  await c.target.ready("#log .msg.user");

  // What the log shows: each reply bubble's text and its list items.
  const replies = () => ev(`Array.from(document.querySelectorAll("#log .msg.assistant")).map((n) => ({ text: n.innerText.replace(/\\s+/g, " ").trim(), items: n.querySelectorAll("li").length, raw: n.raw }))`);
  const want2 = "Yes. One: done. Two: done too.";
  const want = "No. All three are doing real work right now. Hub tests: green at 1:52 PM. Chat-list speed: the lane is rolling out. Dup fix: this one.";

  // 1. The reply streams, the event stream is cut, it comes back, the
  // reply ends.
  await poke("/start");
  await until(`document.querySelector("#log .msg.assistant")`, "the first deltas");
  await sleep(300);
  cutEvents();
  await sleep(300);
  await poke("/more");
  await until(`/Dup fix/.test(document.getElementById("log").innerText)`, "the rest of the reply");
  await poke("/finish");
  await until(`!document.getElementById("log").querySelector(".status:not([hidden])") `, "the turn to end");
  await sleep(1000);
  let r = await replies();
  assert.strictEqual(r.length, 1, "one bubble after the drop: " + JSON.stringify(r));
  assert.strictEqual(r[0].text, want, "the text: " + JSON.stringify(r));
  assert.strictEqual(r[0].items, 3, "three list items, each on its own line: " + JSON.stringify(r));
  console.log("drop and reconnect: ok");

  // 2. A page that opens between the stored reply and the end of the turn.
  // The session runs another turn whose reply Hermes stored already.
  await poke("/again");
  await nav(purl + "/?second#/s/pc/" + id);
  await until(`!document.getElementById("composer").hidden && document.querySelector("#log .msg.assistant")`, "the second page");
  await sleep(1500);
  await poke("/finish2");
  await sleep(1000);
  r = await replies();
  assert.strictEqual(r.length, 2, "the first reply and the second once: " + JSON.stringify(r));
  assert.strictEqual(r[1].text, want2, "the second reply's text: " + JSON.stringify(r));
  assert.strictEqual(r[1].items, 2, "its list: " + JSON.stringify(r));
  console.log("open between store and end: ok");
  // A second reader opens a warm chat. Its slow resume must not stop
  // the first reader's text or replace what they already saw.
  await poke("/warm");
  await ev(`(() => {
    window.samples = []; window.joined = "";
    new MutationObserver(() => {
      const n = document.querySelectorAll("#log .msg.assistant")[2];
      if (n && n.textContent.length !== samples.at(-1)?.[1]) samples.push([performance.now(), n.textContent.length]);
    }).observe(document.getElementById("log"), {subtree:true, childList:true, characterData:true});
    window.other = new EventSource("/api/sessions/pc/${id}/events?push=0");
    other.onmessage = ({data}) => {
      const e = JSON.parse(data);
      if (e.kind === "snapshot" && !e.provisional) window.fresh = true;
      if (e.kind === "message.delta") window.joined += e.data.text;
    };
    return true;
  })()`);
  await poke("/during");
  const samples = await ev("window.samples");
  assert(samples.length >= 6 && samples.at(-1)[0] - samples[0][0] > 400, "render progress during another resume: " + JSON.stringify(samples));
  await until("window.fresh && window.joined.length >= 84", "the other viewer to catch up");
  await poke("/after");
  await until(`window.joined.endsWith("end") && document.querySelectorAll("#log .msg.assistant")[2].textContent.endsWith("end")`, "both readers to reach the last delta");
  assert.strictEqual(await ev("window.joined"), "stream ".repeat(12) + "end");
  assert.strictEqual((await replies())[2].text, "stream ".repeat(12) + "end");
  console.log("incremental paints during resume:", samples.length);
  c.close();
  proxy.close();
  process.exit(0);
})().catch((e) => { console.error(e && e.stack || e); process.exit(1); });
