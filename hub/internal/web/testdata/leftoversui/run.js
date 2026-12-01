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
  await ev(`(location.hash = "#/s/pc/s1", 1)`);
  await c.until(`document.querySelector("#log .approval.leftovers .lo-it")`, "the end-of-task card");
  const card = await ev(`document.querySelector("#log .approval.leftovers").innerText`);
  for (const want of ["3 things this task created still exist", "by: Build file tracking and the…", "Handed to you: looks like a test output", "git worktree add"]) {
    if (!card.includes(want)) throw new Error("the card lacks " + want + ": " + card);
  }
  if ((card.match(/by:/g) || []).length !== 1) throw new Error("only the named subagent's item has by: " + card);
  await noIDs("#log .approval.leftovers");
  if (await ev(`document.querySelector("#log .approval.leftovers").closest(".msg.user")`)) throw new Error("the card is a user bubble");

  for (const [w, h] of sizes) {
    for (const scheme of ["light", "dark"]) {
      await look(w, h, scheme);
      if (await isOpen()) await click("#actclose");
      await ev(`document.querySelector("#log .approval.leftovers").scrollIntoView({ block: "end" }); 1`);
      await shot(`card-${w}-${scheme}`);
      if (!(await isOpen())) await click("#actbtn");
      const row = `.row[data-act="sa-0-32c7822c"]`;
      await c.until(`document.querySelector('${row} .row-head')`, "the subagent row");
      if (!(await ev(`!!document.querySelector('${row} .mc')`))) await click(`${row} .row-head`);
      await c.until(`document.querySelector('${row} .mc .approval.leftovers .lo-it')`, "the subagent's card", 30000);
      const sub = await ev(`document.querySelector('${row} .mc .approval.leftovers').innerText`);
      if (!sub.includes("1 thing this task created still exists") || !sub.includes("hx-leftovers")) throw new Error("the subagent's card: " + sub);
      await noIDs(`${row} .mc .approval.leftovers`);
      await ev(`document.querySelector('${row} .mc .approval.leftovers').scrollIntoView({ block: "end" }); 1`);
      await shot(`subagent-${w}-${scheme}`);
    }
  }

  // Every button acts at once. Keep in the subagent panel's card keeps its
  // item; the chat's card drops it too.
  await look(1280, 900, "light");
  if (!(await isOpen())) await click("#actbtn");
  const subRow = `.row[data-act="sa-0-32c7822c"]`;
  await ev(`[...document.querySelectorAll('${subRow} .mc .approval.leftovers button')].find((b) => b.textContent === "Keep").click(); 1`);
  await c.until(`document.querySelector('${subRow} .mc .approval.settled-lo')`, "the subagent's settled card");
  const subDone = await ev(`document.querySelector('${subRow} .mc .approval.settled-lo').innerText`);
  if (!/kept 1/.test(subDone)) throw new Error("the subagent's summary: " + subDone);
  await click("#actclose");
  await c.until(`document.querySelectorAll("#log .approval.leftovers .lo-it").length === 2`, "the chat's card without the kept item");
  if (await ev(`[...document.querySelectorAll("#log button")].some((b) => b.textContent === "Apply")`)) throw new Error("the card still has Apply");
  // Delete on the out.bin row asks first, then deletes at once.
  const outRow = `[...document.querySelectorAll("#log .lo-it")].find((r) => r.innerText.includes("out.bin"))`;
  await ev(`[...${outRow}.querySelectorAll("button")].find((b) => b.textContent === "Delete").click(); 1`);
  await c.until(`/Delete 1 item \\(18 MB\\) from disk\\?/.test(document.querySelector("#log .lo-confirm").innerText)`, "the confirm");
  await shot("card-confirm-1280-light");
  await click("#log .lo-confirm button", "Delete");
  await c.until(`document.querySelectorAll("#log .approval.leftovers .lo-it").length === 1`, "the deleted row gone");
  await ev(`[...document.querySelectorAll("#log .approval.leftovers .lo-it button")].find((b) => b.textContent === "Keep").click(); 1`);
  await c.until(`document.querySelector("#log .approval.settled-lo")`, "the settled card");
  const done = await ev(`document.querySelector("#log .approval.settled-lo").innerText`);
  if (!/deleted 1 \(18 MB\), kept 1/.test(done)) throw new Error("the summary: " + done);
  await shot("card-applied-1280-light");

  // The page: what is left, biggest first.
  await ev(`(location.hash = "#/leftovers", 1)`);
  await c.until(`document.querySelectorAll("#leftovers .lo-row").length === 4`, "the four rows");
  const paths = await ev(`[...document.querySelectorAll("#leftovers .lo-row .lo-path")].map((n) => n.textContent)`);
  if (!paths[0].endsWith("hx-leftovers") || !paths[1].endsWith("fix-ts") || !paths[3].endsWith("notes.tmp")) throw new Error("order: " + paths);
  const page = await ev(`document.getElementById("leftovers").innerText`);
  for (const want of ["Leftovers", "in 4 items", "by: Fix the TypeScript build", "chat dmrgo", "on the Hermes server"]) {
    if (!page.includes(want)) throw new Error("the page lacks " + want + ": " + page);
  }
  await noIDs("#leftovers");
  const link = await ev(`[...document.querySelectorAll("#leftovers .lo-facts a")].map((a) => a.getAttribute("href"))`);
  if (!link.includes("#/s/pc/s1") || !link.includes("#/s/pc/s2")) throw new Error("chat links: " + link);
  for (const [w, h] of sizes) {
    for (const scheme of ["light", "dark"]) {
      await look(w, h, scheme);
      await ev(`document.querySelector("#leftovers .sched-scroll").scrollTop = 0; 1`);
      await shot(`page-${w}-${scheme}`);
    }
  }
  await look(1280, 900, "light");
  await click("#leftovers .lo-row button", "Delete");
  await c.until(`document.querySelector("#leftovers .lo-confirm")`, "the page's confirm");
  if ((await ev(`document.querySelectorAll("#leftovers .lo-row").length`)) !== 4) throw new Error("deleted before the confirm");
  await shot("page-confirm-1280-light");
  for (let n = 4; n > 0; n--) {
    if (n < 4) await click("#leftovers .lo-row button", "Delete");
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
