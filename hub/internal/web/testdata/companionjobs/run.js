"use strict";
// The Scheduled page with the Companion's three jobs on the server: they are not listed, not
// counted, and not in "Next 7 days". usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR
// With CMP_SHOTS set to a folder it saves PNGs at 390 and 1280 px, light and dark.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir] = process.argv.slice(2);
const shots = process.env.CMP_SHOTS;
const open = require("../cdp.js").launch(bin, dir);
(async () => {
  const c = await open.connect();
  const ev = c.ev;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    for (;;) {
      const v = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (v) return v;
      if (Date.now() > end) throw new Error("timed out waiting for " + what + "; page: " + (await ev(`document.body.innerText.slice(0, 600)`)));
      await sleep(40);
    }
  };
  await c.send("Page.enable");
  await c.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
  await c.load(url + "/auth/login?next=/%23/scheduled", `document.getElementById("sessions").children.length > 0`, "the page");
  await ev(`(location.hash = "#/scheduled", 1)`);
  await until(`/Chapter watch/.test(document.body.innerText)`, "the jobs");
  const body = await ev(`document.body.innerText`);
  assert.ok(/Weekly backup check/.test(body), body);
  assert.ok(!/companion-(check|digest|discovery)/i.test(body), "a Companion job shows: " + body);
  assert.strictEqual(await ev(`document.querySelectorAll(".job").length`), 2);
  const count = await ev(`(document.querySelector("#schednav .cnt, #schednav .count") || {}).textContent || ""`);
  assert.ok(count === "" || count.trim() === "2", "the job count says " + count);
  if (shots) {
    for (const [w, h] of [[390, 844], [1280, 900]]) {
      for (const scheme of ["light", "dark"]) {
        await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
        await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
        await sleep(400);
        const r = await c.send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(`${shots}/scheduled-${w}-${scheme}.png`, Buffer.from(r.data, "base64"));
      }
    }
  }
  console.log("ok");
  c.close();
})();
