"use strict";
// Drives the end-of-task card (in the chat and in a subagent's steps), the
// Leftovers page and its empty state; saves screenshots into
// LEFTOVERS_SHOTS when it is set.
// usage: node run.js CHROME HUB_URL PROFILE_DIR
const fs = require("fs");
const [bin, url, dir] = process.argv.slice(2);
const shots = process.env.LEFTOVERS_SHOTS;

const { connect } = require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await connect();
  const { ev, send } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const q = (s) => JSON.stringify(s);
  const click = async (sel, text) => {
    const find = `[...document.querySelectorAll(${q(sel)})].find((b) => ${text ? `b.textContent === ${q(text)}` : "true"} && b.offsetParent)`;
    await c.until(find, sel + " " + (text || ""));
    await ev(`${find}.click(); 1`);
  };
  const sizes = [[412, 915], [1280, 900]];
  const look = async (w, h, scheme) => {
    await send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
    await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
    await c.until(`innerWidth === ${w}`, "the width");
  };
  const shot = async (name) => {
    if (!shots) return;
    await sleep(350);
    const r = await send("Page.captureScreenshot", { format: "png" });
    fs.writeFileSync(`${shots}/${name}.png`, Buffer.from(r.data, "base64"));
  };
  const noIDs = async (sel) => {
    const bad = await ev(`[...document.querySelectorAll(${q(sel)})].map((n) => n.innerText + " " + [...n.querySelectorAll("[title],[aria-label]")]
      .map((x) => (x.title || "") + " " + (x.getAttribute("aria-label") || "")).join(" ")).join(" ").match(/\\bsa-\\d[\\w-]*|s1-root/g)`);
    if (bad) throw new Error("an ID shows in " + sel + ": " + bad.join(", "));
  };
  const isOpen = () => ev(`!document.getElementById("app").classList.contains("act-closed")`);

  await send("Page.enable");
  await c.load(url + "/auth/login?next=/", `document.getElementById("sessions").children.length > 0`, "the chat list");
  await c.until(`!document.getElementById("leftnav").hidden && /GB/.test(document.getElementById("leftsize").textContent)`, "the Leftovers link with its size");
  // No leftovers ever show in a chat, nor in a subagent's panel.
  await ev(`(location.hash = "#/s/pc/s1", 1)`);
  await c.until(`/patch series is rebased/.test(document.getElementById("log").innerText)`, "the chat");
  if (!(await isOpen())) await click("#actbtn");
  const subRow = `.row[data-act="sa-0-32c7822c"]`;
  await c.until(`document.querySelector('${subRow} .row-head')`, "the subagent row");
  if (!(await ev(`!!document.querySelector('${subRow} .mc')`))) await click(`${subRow} .row-head`);
  await c.until(`/worktree/.test(document.querySelector('${subRow} .mc').innerText)`, "the subagent's steps");
  await sleep(1500);
  const shown = await ev(`[...document.querySelectorAll("#log .leftovers, #log [class*=lo-], .mc .leftovers, .mc [class*=lo-]")].length`);
  if (shown) throw new Error("leftovers show in a chat: " + shown);
  if (/still exist|Handed to you|Kept:/.test(await ev(`document.getElementById("log").innerText + document.querySelector('${subRow} .mc').innerText`))) {
    throw new Error("leftovers text in a chat");
  }
  await click("#actclose");

  // The page: what is left, biggest first.
  await ev(`(location.hash = "#/leftovers", 1)`);
  await c.until(`document.querySelectorAll("#leftovers .lo-row").length === 5`, "the five rows");
  const paths = await ev(`[...document.querySelectorAll("#leftovers .lo-row .lo-path")].map((n) => n.textContent)`);
  // Grouped by chat, the biggest chat first, each chat's items biggest first.
  if (!paths[0].endsWith("hx-leftovers") || !paths[1].endsWith("out.bin") || !paths[3].endsWith("notes.tmp") || !paths[4].endsWith("fix-ts")) throw new Error("order: " + paths);
  const page = await ev(`document.getElementById("leftovers").innerText`);
  for (const want of ["Leftovers", "in 5 items", "by: Fix the TypeScript build", "dmrgo", "on the Hermes server", "Tidy up"]) {
    if (!page.includes(want)) throw new Error("the page lacks " + want + ": " + page);
  }
  await noIDs("#leftovers");
  const link = await ev(`[...document.querySelectorAll("#leftovers .lo-gh a")].map((a) => a.getAttribute("href"))`);
  if (!link.includes("#/s/pc/s1") || !link.includes("#/s/pc/s2")) throw new Error("chat links: " + link);
  for (const [w, h] of sizes) {
    for (const scheme of ["light", "dark"]) {
      await look(w, h, scheme);
      await ev(`document.querySelector("#leftovers .sched-scroll").scrollTop = 0; 1`);
      await shot(`page-${w}-${scheme}`);
    }
  }
  await look(1280, 900, "light");
  // Keep acts at once: the row shows Kept, nothing is deleted.
  const outKeep = `[...document.querySelectorAll("#leftovers .lo-row")].find((r) => r.innerText.includes("out.bin"))`;
  await ev(`[...${outKeep}.querySelectorAll("button")].find((b) => b.textContent === "Keep").click(); 1`);
  await c.until(`/Kept/.test(${outKeep}.innerText)`, "the kept row");
  if ((await ev(`document.querySelectorAll("#leftovers .lo-row").length`)) !== 5) throw new Error("Keep removed a row");
  await click("#leftovers .lo-row button", "Delete");
  await c.until(`document.querySelector("#leftovers .lo-confirm")`, "the page's confirm");
  if ((await ev(`document.querySelectorAll("#leftovers .lo-row").length`)) !== 5) throw new Error("deleted before the confirm");
  await shot("page-confirm-1280-light");
  for (let n = 5; n > 0; n--) {
    if (n < 5) await click("#leftovers .lo-row button", "Delete");
    await click("#leftovers .lo-confirm button", "Delete");
    await c.until(`document.querySelectorAll("#leftovers .lo-row").length === ${n - 1}`, (n - 1) + " rows");
  }
  await c.until(`/No leftovers/.test(document.querySelector("#leftovers .lo-empty").innerText)`, "the empty state");
  for (const [w, h] of sizes) {
    for (const scheme of ["light", "dark"]) {
      await look(w, h, scheme);
      await shot(`empty-${w}-${scheme}`);
    }
  }
  console.log("ok");
  c.close();
})().catch((e) => { console.error(e); process.exit(1); });
