"use strict";
// Drives the real hub page in headless Chrome (a phone) or headless Firefox
// (BiDi, a desktop window): /compress sent while a turn runs is held by the
// hub. After a reload the chat still shows the command and the note that it
// compresses when the turn ends, the message box is empty, and when the turn
// ends the compression runs and shows its result.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR (the test writes "finish" for the turn's end)
// QUEUEDCMD_SHOTS=dir (Chrome only) saves screenshots at 412 and 1280.
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const shots = process.env.QUEUEDCMD_SHOTS || "";
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const WAIT = "The chat is working. It will compress when this turn ends.";

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}; log ${await ev(`(document.getElementById("log") || {}).innerText`)}`);
      await sleep(40);
    }
  };
  if (firefox) await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  else {
    await c.send("Page.enable");
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
  }
  const ready = `!document.getElementById("composer").hidden && !document.getElementById("log").hidden && document.querySelectorAll("#log .msg.user").length >= 1`;
  const lines = `Array.from(document.querySelectorAll("#log .cmdline")).map((n) => n.textContent)`;
  const shot = async (name) => {
    if (!shots || firefox) return;
    for (const [w, h] of [[412, 915], [1280, 800]]) {
      for (const scheme of ["light", "dark"]) {
        await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
        await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
        await until(`innerWidth === ${w}`, "the width");
        await ev(`(() => { const b = document.getElementById("actclose"); if (b && document.getElementById("act").offsetWidth) b.click(); return 1; })()`);
        await sleep(500);
        const r = await c.send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(`${shots}/${name}-${w}-${scheme}.png`, Buffer.from(r.data, "base64"));
      }
    }
    await c.send("Emulation.setEmulatedMedia", { features: [] });
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
  };
  const load = async () => {
    if (firefox) { await c.goto(url + "/auth/login?next=/"); await until(`document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`, "the chat list"); }
    else await c.load(url + "/auth/login?next=/", `document.getElementById("sessions").children.length > 0`, "the chat list");
  };
  await load();
  await ev(`(location.hash = "#/s/pc/q1", 1)`);
  await until(ready, "the running chat");
  await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = "/compress"; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
  await until(`!document.getElementById("send").disabled`, "the send button");
  await ev(`document.getElementById("send").click()`);
  await until(`document.getElementById("input").value === ""`, "the box to empty");
  await until(`${lines}.length === 1`, "the waiting line");
  assert.strictEqual((await ev(lines))[0], WAIT);
  await shot("waiting");

  // A reload: the hub, not the page, holds the command.
  await sleep(1500);
  await ev(`(location.reload(), 1)`).catch(() => {});
  await sleep(500);
  await until(ready, "the chat after the reload");
  await until(`${lines}.length === 1`, "the waiting line after the reload");
  assert.deepStrictEqual(await ev(lines), [WAIT], "one note after the reload");
  assert.strictEqual(await ev(`document.getElementById("input").value`), "", "the message box is empty after the reload");
  await sleep(2500); // a draft would sync back by now
  assert.strictEqual(await ev(`document.getElementById("input").value`), "", "no draft comes back");
  assert.deepStrictEqual(await ev(`Array.from(document.querySelectorAll("#log .msg.user")).map((n) => n.rawText || n.innerText.trim())`).then((l) => l.filter((x) => x === "/compress")), ["/compress"], "one command bubble");
  await shot("reloaded");

  // The turn ends: the command runs once.
  fs.writeFileSync(path.join(dir, "finish"), "1");
  await until(`document.querySelector("#log .msg.result")`, "the result");
  assert.match(await ev(`document.querySelector("#log .msg.result").textContent`), /^Compressed: \d+ tokens to \d+$/);
  assert.strictEqual(await ev(`document.querySelectorAll("#log .cmdline").length`), 0, "no waiting line after the result");
  await shot("done");
  console.log("ok");
  c.close();
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
