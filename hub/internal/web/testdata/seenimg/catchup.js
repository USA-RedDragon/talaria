"use strict";
const assert = require("node:assert/strict");
const [bin, url, dir, finish] = process.argv.slice(2);
const { proc, connect } = require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await connect();
  const { ev, until } = c;
  await c.send("Page.enable");
  await c.send("Emulation.setDeviceMetricsOverride", {width: 1280, height: 800, deviceScaleFactor: 1, mobile: false});
  await c.load(url + "/auth/login?next=/#/s/pc/s1", `document.querySelector("#log .msg")`, "parent chat");
  await until(`document.getElementById("actbtn").title.includes("running beside")`, "activity update");
  await ev(`if (document.getElementById("actbtn").getAttribute("aria-expanded") !== "true") document.getElementById("actbtn").click()`);
  await until(`document.querySelector(".act .row-head .meta")`, "subagent row");
  const card = `document.querySelector('.act .tool[data-tool="vision_analyze"]')`;
  await ev(`document.querySelector(".act .row-head .meta").click()`);
  await until(`${card}?.classList.contains("running")`, "stored running image call");
  await ev(`window.originalCall = ${card}; true`);
  const start = Date.now();
  assert.equal((await fetch(finish)).status, 204);
  await until(`document.querySelector(".act").textContent.includes("later activity")`, "next reply");
  assert(await ev(`originalCall === ${card} && originalCall.finished && !originalCall.classList.contains("running")`), "the original card did not finish");
  console.log(`image card finished and next reply drawn after ${Date.now() - start}ms`);
  c.close();
})().catch(e => { console.error(e); proc.kill(); process.exit(1); });
