"use strict";
// Saves the main chat and a subagent's panel at 412 px and 1280 px, light
// and dark, into UNIFY_SHOTS.
// usage: node run.js CHROME HUB_URL PROFILE_DIR
const fs = require("fs");
const [bin, url, dir] = process.argv.slice(2);
const shots = process.env.UNIFY_SHOTS;

const { connect } = require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await connect();
  const { ev, send } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  await send("Page.enable");
  await c.load(url + "/auth/login?next=/", `document.getElementById("sessions").children.length > 0`, "the chat list");
  await ev(`(location.hash = "#/s/pc/s1", 1)`);
  await c.until(`/subagent reads the logs/.test(document.getElementById("log").innerText)`, "the chat");
  const isOpen = () => ev(`!document.getElementById("app").classList.contains("act-closed")`);
  const click = async (sel) => {
    await c.until(`document.querySelector(${JSON.stringify(sel)})`, sel);
    await ev(`document.querySelector(${JSON.stringify(sel)}).click(); 1`);
  };
  for (const [w, h] of [[412, 915], [1280, 900]]) {
    for (const scheme of ["light", "dark"]) {
      await send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
      await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
      await c.until(`innerWidth === ${w}`, "the width");
      if (await isOpen()) await click("#actclose");
      await sleep(400);
      let r = await send("Page.captureScreenshot", { format: "png" });
      fs.writeFileSync(`${shots}/main-${w}-${scheme}.png`, Buffer.from(r.data, "base64"));
      if (!(await isOpen())) await click("#actbtn");
      await c.until(`document.querySelector('.row[data-act="sa-new"] .row-head')`, "the subagent row");
      if (!(await ev(`!!document.querySelector('.row[data-act="sa-new"] .mc')`))) await click('.row[data-act="sa-new"] .row-head');
      await c.until(`/logs are clean/.test(document.querySelector('.row[data-act="sa-new"] .mc').innerText)`, "the subagent's steps", 30000);
      await ev(`document.querySelector('.row[data-act="sa-new"]').scrollIntoView({ block: "start" }); 1`);
      await sleep(500);
      r = await send("Page.captureScreenshot", { format: "png" });
      fs.writeFileSync(`${shots}/subagent-${w}-${scheme}.png`, Buffer.from(r.data, "base64"));
    }
  }
  console.log("ok");
  c.close();
})().catch((e) => { console.error(e); process.exit(1); });
