"use strict";
// Drives the real hub page in headless Chrome. usage: node run.js CHROME
// HUB_URL PROFILE_DIR TAIL
// A subagent step whose long result the hub cut: opening its card in the
// subagent's panel fetches the whole result from the subagent's tool-output
// once and shows it (TAIL is a line only the full text has).
const [bin, url, dir, tail] = process.argv.slice(2);
const assert = require("assert");
const { proc, connect } = require("../cdp.js").launch(bin, dir);
const { until } = require("../cdp.js");

(async () => {
  const c = await connect();
  const { ev } = c;
  await c.send("Page.enable");
  await c.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
  const count = () => ev(`performance.getEntriesByType("resource").filter((r) => r.name.includes("/subagents/sa-cut/tool-output")).length`);
  await c.load(url + "/auth/login?next=/", `document.getElementById("sessions").children.length > 0`, "the chat list");
  await ev(`(location.hash = "#/s/pc/s1", 1)`);
  await until(ev, `!document.getElementById("composer").hidden`, "the chat");
  if (await ev(`document.getElementById("app").classList.contains("act-closed")`)) await ev(`document.getElementById("actbtn").click(); 1`);
  await until(ev, `document.querySelector('.row[data-act="sa-cut"] .row-head')`, "the subagent row");
  if (!(await ev(`!!document.querySelector('.row[data-act="sa-cut"] .mc')`))) await ev(`document.querySelector('.row[data-act="sa-cut"] .row-head').click(); 1`);
  const card = `document.querySelector('.row[data-act="sa-cut"] .mc .tool')`;
  await until(ev, `!!${card}`, "the subagent's card", 30000);
  await ev(`document.querySelectorAll('.row[data-act="sa-cut"] details.toolgroup').forEach((d) => { d.open = true; }); 1`);
  assert.strictEqual(await count(), 0, "nothing is fetched for a closed card");
  await ev(`${card}.querySelector(".notice-head").click(); 1`);
  await until(ev, `${card}.textContent.includes(${JSON.stringify(tail)})`, "the whole result in the card");
  assert.strictEqual(await count(), 1, "one request");
  c.close();
  await new Promise((r) => { if (proc.exitCode !== null) r(); else proc.once("exit", r); });
})().catch((e) => { console.error(e); proc.kill(); process.exit(1); });
