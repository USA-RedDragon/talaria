"use strict";
// Drives the Leftovers page's "Tidy up" in the real hub page, in headless
// Chrome (DevTools) or headless Firefox (BiDi): rows grouped by chat with a
// header that links the chat; Tidy up idle -> "Reviewing…" -> "Deleted N,
// kept N · just now"; a chat that runs a turn shows "Queued — runs when the
// chat is free" and no error; an error offers Retry. The test plays the
// agents: this script writes cmd-N and waits for ack-N.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR
// TIDY_SHOTS=dir (Chrome only) saves screenshots at 390 and 1280, light and dark.
const fs = require("fs");
const path = require("path");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const shots = process.env.TIDY_SHOTS || "";
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const q = (s) => JSON.stringify(s);

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const until = async (expr, what, ms = 25000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; page ${await ev(`(document.getElementById("leftovers") || {}).innerText`)}`);
      await sleep(40);
    }
  };
  if (firefox) await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  else {
    await c.send("Page.enable");
    await c.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
  }
  if (firefox) {
    await c.goto(url + "/auth/login?next=/");
    await until(`document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`, "the chat list");
  } else {
    await c.load(url + "/auth/login?next=/", `document.getElementById("sessions").children.length > 0`, "the chat list");
  }
  await ev(`(location.hash = "#/leftovers", 1)`);

  // The group of a chat, found by its header's title.
  const group = (title) => `([...document.querySelectorAll("#leftovers .lo-group")].find((g) => g.querySelector(".gt a, .gt").textContent.startsWith(${q(title)})))`;
  const btn = (title) => `${group(title)}.querySelector("button.tidy")`;
  const status = (title) => `(${group(title)}.querySelector(".gstat") || {}).textContent || ""`;
  const rows = (title) => `${group(title)}.querySelectorAll(".lo-row").length`;
  const T = { idle: "Fix flux", busy: "Hub leftovers", done: "Kicad", error: "Audio crackle", running: "Docs rewrite" };

  let n = 0;
  const cmd = async (text) => {
    n++;
    fs.writeFileSync(path.join(dir, `cmd-${n}`), text);
    const end = Date.now() + 25000;
    while (!fs.existsSync(path.join(dir, `ack-${n}`))) {
      if (Date.now() > end) throw new Error("the test never answered " + text);
      await sleep(25);
    }
  };
  const click = async (title) => { await ev(`(${btn(title)}.click(), 1)`); };

  await until(`document.querySelectorAll("#leftovers .lo-group").length === 5`, "five groups");

  // Rows grouped by chat; the header links the chat; rows keep Keep and Delete.
  const heads = await ev(`[...document.querySelectorAll("#leftovers .lo-gh")].map((h) => ({ name: h.querySelector(".gt a").textContent, href: h.querySelector(".gt a").getAttribute("href"), sub: h.querySelector(".sub").textContent, tidy: h.querySelector("button.tidy").textContent.trim(), off: h.querySelector("button.tidy").disabled }))`);
  if (heads.length !== 5) throw new Error("headers: " + JSON.stringify(heads));
  const flux = heads.find((h) => h.name === "Fix flux reconcile loop");
  if (!flux || flux.href !== "#/s/pc/" + "t-idle" || !/^3 items · /.test(flux.sub) || flux.tidy !== "Tidy up" || flux.off) throw new Error("the idle group header: " + JSON.stringify(flux));
  const keepBtns = await ev(`${group(T.idle)}.querySelectorAll(".lo-row button[aria-label^='Keep ']").length`);
  const delBtns = await ev(`${group(T.idle)}.querySelectorAll(".lo-row button[aria-label^='Delete ']").length`);
  if (keepBtns !== 2 || delBtns !== 3) throw new Error(`rows: ${keepBtns} Keep (the kept row has none), ${delBtns} Delete`);
  if (!(await ev(`/Kept/.test(${group(T.idle)}.innerText)`))) throw new Error("the kept row does not say Kept");
  if ((await ev(`${group(T.idle)}.innerText`)).match(/chat\s+Fix flux/)) throw new Error("a row repeats its chat");
  if (!(await ev(`/Tidy up asks that chat/.test(document.getElementById("leftovers").innerText)`))) throw new Error("no note");

  // idle -> busy.
  await click(T.busy);
  await until(`${btn(T.busy)}.disabled && /Reviewing…/.test(${btn(T.busy)}.textContent) && ${btn(T.busy)}.getAttribute("aria-busy") === "true"`, "Reviewing…");
  if (!(await ev(`/going through 2 items/.test(${status(T.busy)})`))) throw new Error("busy status: " + (await ev(status(T.busy))));
  if (!(await ev(`[...${group(T.busy)}.querySelectorAll(".lo-row button.danger")].every((b) => b.disabled)`))) throw new Error("Delete works while the agent reviews");

  // busy -> done: three deleted, one kept.
  await click(T.done);
  await until(`/Reviewing…/.test(${btn(T.done)}.textContent)`, "the done group reviewing");
  await cmd("review t-done");
  await until(`/Deleted 3, kept 1 · /.test(${status(T.done)})`, "Deleted 3, kept 1");
  if (!(await ev(`/just now/.test(${status(T.done)})`))) throw new Error("no time: " + (await ev(status(T.done))));
  if ((await ev(rows(T.done))) !== 1 || !(await ev(`/Kept/.test(${group(T.done)}.innerText) && !${group(T.done)}.querySelector(".lo-row button[aria-label^='Keep ']")`))) throw new Error("deleted rows stay, or the kept row has a Keep button");
  if (await ev(`${btn(T.done)}.disabled`)) throw new Error("Tidy up stays disabled after it is done");

  // error offers Retry.
  await click(T.error);
  await until(`/Can’t tidy: .*offline/.test(${status(T.error)}) && ${group(T.error)}.querySelector(".gstat button")`, "the error with Retry");
  if ((await ev(rows(T.error))) !== 1) throw new Error("an error removed rows");

  // A chat that runs a turn: queued, no error.
  await click(T.running);
  await until(`${btn(T.running)}.disabled && ${btn(T.running)}.textContent.includes("Queued — runs when the chat is free")`, "the queued button");
  await sleep(2600);
  if (await ev(`!!${group(T.running)}.querySelector(".gstat.err")`)) throw new Error("a busy chat shows an error: " + (await ev(status(T.running))));
  if (!(await ev(`${btn(T.running)}.textContent.includes("Queued")`))) throw new Error("the queue state did not hold");

  // Screenshots: idle, busy, done, error and queued side by side.
  if (shots && !firefox) {
    for (const [w, h] of [[390, 2700], [1280, 1800]]) {
      for (const scheme of ["light", "dark"]) {
        await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
        await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
        await until(`innerWidth === ${w}`, "the width");
        await ev(`(document.querySelector("#leftovers .sched-scroll").scrollTop = 0, 1)`);
        await sleep(500);
        const r = await c.send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(`${shots}/tidy-${w}-${scheme}.png`, Buffer.from(r.data, "base64"));
      }
    }
    await c.send("Emulation.setEmulatedMedia", { features: [] });
    await c.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
    await until(`innerWidth === 1280`, "the width");
  }

  // Retry after the computer is back: reviewing, then done with nothing left.
  await cmd("online t-error");
  await ev(`(${group(T.error)}.querySelector(".gstat button").click(), 1)`);
  await until(`/Reviewing…/.test(${btn(T.error)}.textContent)`, "Retry reviewing");
  await cmd("review t-error");
  await until(`/Deleted 1, kept 0 · /.test(${status(T.error)}) && ${rows(T.error)} === 0`, "the retried group done");

  // The queued review goes out when the chat's turn ends, then completes.
  await cmd("turn t-running");
  await until(`/Reviewing…/.test(${btn(T.running)}.textContent)`, "the queued review running");
  await cmd("review t-running");
  await until(`/Deleted 1, kept 0 · /.test(${status(T.running)})`, "the queued review done");

  // The held review of the idle-then-busy group ends too.
  await cmd("review t-busy");
  await until(`/Deleted 1, kept 1 · /.test(${status(T.busy)})`, "the busy group done");

  // The agent's keep is the record's, not the page's: after a reload the kept
  // row still says Kept (with the agent's reason), has Delete and no Keep.
  // reload() returns before the page goes: mark this one, wait for a page without the mark.
  await ev(`(window.__beforeReload = 1, location.reload(), 1)`);
  await until(`!window.__beforeReload && document.getElementById("leftovers")`, "the reloaded page");
  await until(`${group(T.busy)}`, "the page after a reload");
  await until(`${rows(T.busy)} === 1`, "the busy group's kept row after a reload");
  if (!(await ev(`${group(T.busy)}.querySelector(".lo-row .lo-kept") && ${group(T.busy)}.querySelector(".lo-row .lo-kept").textContent === "Kept"`)) ||
      (await ev(`${group(T.busy)}.querySelectorAll(".lo-row button[aria-label^='Keep ']").length`)) !== 0 ||
      (await ev(`${group(T.busy)}.querySelectorAll(".lo-row button[aria-label^='Delete ']").length`)) !== 1) {
    throw new Error("after a reload the agent's keep is lost: " + (await ev(`${group(T.busy)}.innerText`)));
  }
  if (!(await ev(`${group(T.busy)}.querySelector(".lo-row").innerText.includes("Mockup the user asked to keep.") || [...${group(T.busy)}.querySelectorAll(".lo-row [title]")].some((x) => x.title === "Mockup the user asked to keep.")`))) throw new Error("the agent's reason is not shown");

  // The reload draws the groups one after another: wait for the idle one.
  await until(`${group(T.idle)} && ${rows(T.idle)} === 3`, "the idle group after a reload");
  // Keep and Delete still work as before: Keep marks, Delete asks first.
  await ev(`([...${group(T.idle)}.querySelectorAll(".lo-row button")].find((b) => b.getAttribute("aria-label") && b.getAttribute("aria-label").startsWith("Keep ")).click(), 1)`);
  await until(`${group(T.idle)}.querySelectorAll(".lo-kept").length === 2`, "Keep marks a row");
  await ev(`([...${group(T.idle)}.querySelectorAll(".lo-row button.danger")][0].click(), 1)`);
  await until(`${group(T.idle)}.querySelector(".lo-confirm")`, "Delete's confirm");
  if ((await ev(rows(T.idle))) !== 3) throw new Error("deleted before the confirm");

  console.log("ok");
  c.close();
})().catch((e) => { console.error(e); process.exit(1); });
