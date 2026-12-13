"use strict";
// Drives the real hub page in headless Chrome on a chat of subagent result rows.
// usage: node run.js CHROME HUB_URL PROFILE_DIR
// Asserts a subagent stopped by its parent or the user, or by a restart, is a
// neutral "Stopped" card with the stop icon (no red), and shows "Stopped before it
// finished" plus its real partial output, never the interrupt notice; a row stored
// without outcomes keeps its text-made card; a failed one and a stall stay red.
// With STOPPED_SHOTS set to a folder it saves screenshots there (390 and 1280
// wide, light and dark).
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir] = process.argv.slice(2);
const shots = process.env.STOPPED_SHOTS || "";
const open = require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  await c.send("Page.enable");
  await c.load(url + "/auth/login?next=/", "true", "the page");
  const until = async (expr, what) => {
    for (let i = 0; i < 800; i++) {
      if (await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`)) return;
      await sleep(25);
    }
    throw new Error("timed out waiting for " + what + "; log " + await ev(`document.getElementById("log").innerText.slice(0, 1500)`));
  };
  await until(`document.querySelectorAll('#sessions a.go[href="#/s/pc/stopsub"]').length === 1`, "the chat list");
  await ev(`location.hash = "#/s/pc/stopsub"`);
  await until(`document.querySelectorAll("#log .notice").length === 6`, "six cards");
  // Open every card so the result shows.
  await ev(`document.querySelectorAll("#log .notice > .notice-head").forEach((h) => h.click())`);
  const cards = () => ev(`Array.from(document.querySelectorAll("#log .notice")).map((n) => ({
    title: n.querySelector(".notice-title").textContent,
    state: n.dataset.state || "",
    meta: (n.querySelector(".notice-meta") || {}).textContent || "",
    icon: (n.querySelector(".notice-head > .ico") || {}).innerHTML || "",
    result: ((n.querySelector(".notice-sec:last-of-type .notice-text") || {}).innerText || "").trim(),
    color: getComputedStyle(n.querySelector(".notice-head > .ico")).color,
    metaColor: n.querySelector(".notice-meta > span") ? getComputedStyle(n.querySelector(".notice-meta > span")).color : "" }))`);
  const got = await cards();
  const by = (t) => got.find((g) => g.title.includes(t));
  const bad = got.find((g) => g.state === "bad");
  const red = bad.color;

  const stop = by("Remove the dead picker setting");
  assert.ok(stop.title.startsWith("Stopped: "), "title " + stop.title);
  assert.strictEqual(stop.state, "stopped");
  assert.ok(stop.meta.startsWith("Stopped"), stop.meta);
  assert.ok(!/Failed|Interrupted/.test(stop.title + stop.meta), stop.title + stop.meta);
  assert.notStrictEqual(stop.color, red, "the stopped icon is not red");
  assert.notStrictEqual(stop.metaColor, bad.metaColor, "the stopped status is not red");
  assert.strictEqual(stop.icon, by("Roll the cluster").icon, "the same stop icon");
  assert.notStrictEqual(stop.icon, bad.icon, "not the alert icon");
  assert.strictEqual(stop.result, "Stopped before it finished");

  const part = by("Read the config");
  assert.strictEqual(part.state, "stopped");
  assert.ok(part.result.startsWith("Stopped before it finished"), part.result);
  assert.ok(part.result.includes("Read it; nothing changed yet."), part.result);
  assert.ok(!part.result.includes("Operation interrupted"), part.result);

  const restart = by("Roll the cluster");
  assert.ok(restart.title.startsWith("Stopped: ") && restart.state === "stopped", JSON.stringify(restart));

  // A row stored before the outcomes had only text: it reads as before.
  const legacy = by("Old row with only text");
  assert.ok(legacy.title.startsWith("Failed: ") && legacy.state === "bad", JSON.stringify(legacy));

  // A real failure and a stall stay red.
  for (const g of ["Build the thing", "Stuck one"]) {
    const r = by(g);
    assert.ok(r.title.startsWith("Failed: ") && r.state === "bad" && r.color === red, JSON.stringify(r));
  }

  if (shots) {
    for (const [w, h] of [[390, 1400], [1280, 1500]]) {
      for (const scheme of ["light", "dark"]) {
        await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
        await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
        await until(`innerWidth === ${w}`, "the width");
        await sleep(500);
        const r = await c.send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(`${shots}/stopped-${w}-${scheme}.png`, Buffer.from(r.data, "base64"));
      }
    }
  }
  console.log("ok");
  open.proc.kill();
  process.exit(0);
})().catch((e) => { console.error(e); try { open.proc.kill(); } catch (_) {} process.exit(1); });
