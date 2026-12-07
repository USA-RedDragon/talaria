"use strict";
// Drives the real hub page in headless Chrome (DevTools protocol).
// usage: node run.js CHROME HUB_URL PROFILE_DIR QUESTION
// A subagent's question is answered in the hub while the chat runs on and
// newer messages exist. After a reload the answered card sits among the
// messages by the time it was answered, not below the newest one. With
// SHOT_DIR set it saves <name>-<w>-<light|dark>.png of the card.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir, q] = process.argv.slice(2);
const { launch, until } = require("../cdp.js");
const { connect } = launch(bin, dir);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const out = process.env.SHOT_DIR || "";
const order = `[...document.querySelectorAll("#log .msg, #log .notice, #log .approval")].map((n) => n.classList.contains("msg") ? n.textContent.trim().replace(/\\s*(Sun|Mon).*$/, "").slice(0, 12) : "CARD")`;

(async () => {
  const c = await connect();
  const { ev } = c;
  await c.send("Page.enable");
  await c.send("Page.navigate", { url: url + "/auth/login?next=/" });
  await until(ev, `!!document.querySelector('#sessions a.go[href="#/s/pc/ask"]')`, "the chat is listed");
  await ev(`document.querySelector('#sessions a.go[href="#/s/pc/ask"]').click()`);
  await until(ev, `document.getElementById("title").textContent === "Asking" && !document.querySelector("#log .loading")`, "the chat");
  await until(ev, `[...document.querySelectorAll("#log .approval")].some((a) => a.textContent.includes(${JSON.stringify(q)}) && a.querySelector("button:not([disabled])"))`, "the open card");
  await ev(`[...document.querySelectorAll("#log .approval")].find((a) => a.textContent.includes(${JSON.stringify(q)})).querySelector(".choices button").click()`);
  await until(ev, `[...document.querySelectorAll("#log .notice")].some((a) => /Answered/.test(a.textContent))`, "the card to settle");
  await ev(`(window.__old = true)`);
  await c.send("Page.reload", {});
  await until(ev, `!window.__old && document.getElementById("title").textContent === "Asking" && !document.querySelector("#log .loading") && document.querySelectorAll("#log .msg").length > 3`, "the chat after a reload");
  await until(ev, `document.querySelectorAll("#log .notice").length === 1`, "the settled card after a reload");
  const got = await ev(order);
  assert.deepStrictEqual(got, ["start the la", "working on i", "CARD", "newer one", "newest one"], "card order: " + JSON.stringify(got));
  assert.strictEqual(await ev(`document.querySelectorAll("#log .approval").length`), 0, "nothing waits at the bottom");
  if (out) {
    for (const [w, h, mobile] of [[412, 915, true], [1280, 900, false]]) {
      for (const scheme of ["light", "dark"]) {
        await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: 1, mobile });
        await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
        await sleep(300);
        if (await ev(`!document.getElementById("app").classList.contains("act-closed")`)) await ev(`document.getElementById("actbtn").click()`);
        await sleep(300);
        await ev(`document.querySelector("#log .notice").scrollIntoView({ block: "center" })`);
        await sleep(200);
        const png = await c.send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(`${out}/stuckcard-${w}-${scheme}.png`, Buffer.from(png.data, "base64"));
      }
    }
  }
  await c.close();
})().then(() => process.exit(0), (e) => { console.error(e.stack || e); process.exit(1); });
