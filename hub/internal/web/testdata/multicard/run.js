"use strict";
// usage: node run.js CHROME HUB_URL PROFILE_DIR
// Asserts that a reply with three MEDIA page lines shows three cards, each
// right after the text that introduces it, and that a later reply naming
// one of the pages again shows its card. With MULTICARD_SHOT it saves
// screenshots as MULTICARD_SHOT + "<width>.png".
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir] = process.argv.slice(2);
const { proc, connect } = require("../cdp.js").launch(bin, dir);
const { until } = require("../cdp.js");

(async () => {
  const c = await connect();
  await c.send("Page.enable");
  const { ev } = c;
  for (const [w, h] of [[1280, 900], [412, 915]]) {
    await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: 1, mobile: w < 500 });
    await c.send("Page.navigate", { url: url + "/auth/login?next=/" });
    await until(ev, `[...document.querySelectorAll("#sessions *")].some((x) => x.children.length < 4 && x.textContent.trim().startsWith("Many pages"))`, "the chat is listed");
    await ev(`[...document.querySelectorAll("#sessions *")].filter((x) => x.children.length < 4 && x.textContent.trim().startsWith("Many pages")).pop().click()`);
    await until(ev, `document.body.innerText.includes("Again, the companion")`, "the last reply");
    await new Promise((r) => setTimeout(r, 1500));
    const got = await ev(`(() => {
      const replies = [...document.querySelectorAll(".msg.assistant")].filter((m) => m.querySelector(".page-card") || m.textContent.includes("mockups") || m.textContent.includes("Again"));
      const shape = (m) => [...m.children].map((k) => k.querySelector && k.querySelector(".page-card") ? "card:" + k.querySelector(".name").textContent : (k.classList.contains("page-card") ? "card:" + k.querySelector(".name").textContent : "text:" + k.textContent.trim().slice(0, 12)));
      return { replies: replies.map(shape), visible: [...document.querySelectorAll(".page-card")].filter((x) => x.getBoundingClientRect().height > 0).length,
        raw: document.body.innerText.includes("MEDIA:") || document.body.innerText.includes("page-aaaa") };
    })()`);
    const flat = got.replies.map((r) => r.join(" | "));
    assert.ok(/Profiles intro[^|]*\| card:Profiles \| text:Companion intro[^|]*\| card:Companion \| text:Warnings intro[^|]*\| card:Warnings/.test(flat[0]) || /text:Profiles in.*card:Profiles.*text:Companion.*card:Companion.*text:Warnings.*card:Warnings/.test(flat[0]), "three cards, each after its intro: " + JSON.stringify(got));
    assert.ok(/card:Companion/.test(flat[1]), "the repeated page gets a card: " + JSON.stringify(got));
    assert.strictEqual(got.visible, 4, "four cards in all, none doubled by the publish calls: " + JSON.stringify(got));
    assert.ok(!got.raw, "no raw MEDIA line or path");
    if (process.env.MULTICARD_SHOT) {
      await c.frames(2);
      fs.writeFileSync(process.env.MULTICARD_SHOT + w + ".png", Buffer.from((await c.send("Page.captureScreenshot", { format: "png" })).data, "base64"));
    }
  }
  c.close();
  await new Promise((r) => { if (proc.exitCode !== null) r(); else proc.once("exit", r); });
})().catch((e) => { console.error(e); proc.kill(); process.exit(1); });
