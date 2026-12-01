"use strict";
// Drives the real hub page in headless Chrome (a phone) or headless Firefox
// (BiDi, a desktop window): a message with an image whose answers are lost
// on the way back. The hub does the work on every try; the page sends the
// message again under its id until an answer arrives. The reader must see
// one bubble with its image and no error, before and after a reload.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR LOST (the answers to lose)
// LOSTANSWER_SHOTS=dir (Chrome only) saves screenshots.
const assert = require("assert");
const fs = require("fs");
const http = require("http");
const [bin, url, dir, lostArg] = process.argv.slice(2);
const lost = Number(lostArg || 3);
const firefox = /firefox/.test(bin);
const shots = process.env.LOSTANSWER_SHOTS || "";
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const WORDS = "well that's an issue";
const png = "iVBORw0KGgoAAAANSUhEUgAAAAoAAAAKCAYAAACNMs+9AAAAFUlEQVR42mP8z8Dwn4EIwDiqkL4KAcT9GO0U4BxoAAAAAElFTkSuQmCC";

// The proxy between the page and the hub: it passes a prompt on, waits for
// the hub's answer, and then drops the connection instead of giving it back.
const up = new URL(url);
const stat = { prompts: 0, answered: 0, dropped: 0 };
const proxy = http.createServer((req, res) => {
  const isPrompt = req.method === "POST" && /\/prompt$/.test(req.url.split("?")[0]);
  if (isPrompt) stat.prompts++;
  const r = http.request({ host: up.hostname, port: up.port, path: req.url, method: req.method, headers: Object.assign({}, req.headers, req.headers.origin ? { origin: url } : {}, { host: up.host }) }, (u) => {
    if (isPrompt && stat.dropped < lost) {
      stat.dropped++;
      u.resume();
      u.on("end", () => req.socket.destroy());
      return;
    }
    if (isPrompt) stat.answered++;
    res.writeHead(u.statusCode, u.headers);
    u.pipe(res);
    res.on("close", () => u.destroy());
  });
  r.on("error", () => res.destroy());
  req.pipe(r);
  res.on("close", () => r.destroy());
});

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
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}; stat ${JSON.stringify(stat)}; banner ${await ev(`document.getElementById("banner").innerText`)}; log ${await ev(`document.getElementById("log").innerText`)}`);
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
  await nav(purl + "/#/s/pc/s1");
  await until(`!document.getElementById("composer").hidden && !document.getElementById("log").hidden`, "the chat");

  // One press of send: the words and one image.
  await ev(`(async () => {
    const bin = Uint8Array.from(atob(${JSON.stringify(png)}), (ch) => ch.charCodeAt(0));
    const dt = new DataTransfer();
    dt.items.add(new File([bin], "image.png", { type: "image/png" }));
    const f = document.getElementById("files");
    f.files = dt.files;
    f.dispatchEvent(new Event("change"));
    const i = document.getElementById("input");
    i.focus(); i.value = ${JSON.stringify(WORDS)};
    i.dispatchEvent(new Event("input", { bubbles: true }));
  })()`);
  await until(`document.querySelectorAll("#chips .chip").length === 1 && !document.getElementById("send").disabled`, "the chip and the send button");
  await ev(`document.getElementById("send").click()`);

  const mine = `Array.from(document.querySelectorAll("#log .msg.user")).filter((n) => (n.innerText || "").includes(${JSON.stringify(WORDS)}))`;
  // The page tries until an answer comes: the lost ones, then one.
  await until(`${mine}.length >= 1`, "the bubble");
  const deadline = Date.now() + 25000;
  while (stat.answered < 1 && Date.now() < deadline) await sleep(50);
  assert.ok(stat.answered >= 1, "an answer came after the lost ones: " + JSON.stringify(stat));
  assert.strictEqual(stat.dropped, lost, "the lost answers: " + JSON.stringify(stat));
  await sleep(1500);

  const view = () => ev(`(() => {
    const b = document.getElementById("banner");
    const mine = ${mine};
    return { bubbles: mine.length, images: mine.map((n) => n.querySelectorAll(".atts > *").length),
      banner: b.hidden ? "" : b.innerText.trim(), input: document.getElementById("input").value,
      chips: document.querySelectorAll("#chips .chip").length };
  })()`);
  let v = await view();
  assert.deepStrictEqual(v, { bubbles: 1, images: [1], banner: "", input: "", chips: 0 }, "after the retries: " + JSON.stringify(v));
  assert.strictEqual(stat.prompts, lost + 1, "one send, tried until answered: " + JSON.stringify(stat));
  if (shots && !firefox) fs.writeFileSync(`${shots}/lostanswer-live.png`, Buffer.from((await c.send("Page.captureScreenshot", { format: "png" })).data, "base64"));

  // After a reload the chat still has one message with its image.
  await ev(`(location.reload(), 1)`).catch(() => {});
  await sleep(500);
  await until(`!document.getElementById("composer").hidden && ${mine}.length >= 1`, "the chat after the reload");
  await sleep(1500);
  v = await view();
  assert.deepStrictEqual({ bubbles: v.bubbles, images: v.images, banner: v.banner }, { bubbles: 1, images: [1], banner: "" }, "after the reload: " + JSON.stringify(v));
  console.log(JSON.stringify(stat));
  c.close();
  proxy.close();
  process.exit(0);
})().catch((e) => { console.error(e && e.stack || e); process.exit(1); });
