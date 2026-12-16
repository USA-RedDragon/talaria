"use strict";
// Drives the real hub page in headless Chrome on model profiles in a chat
// (mockup v9 screens 5a, 5b, 5c and the new chat's Profile picker).
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR MODE
// MODE: old (a plugin without profiles), one (only Default), two (Default and
// Security work), user (two, not the agent's admin). See
// profiles_browser_test.go. PROFILE_SHOTS, when set to a folder, saves
// hub-<screen>-<width>-<theme>.png there.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir, mode] = process.argv.slice(2);
// Only the two-profile run draws the screens the mockup shows.
const shots = mode === "two" ? process.env.PROFILE_SHOTS || "" : "";
const open = require("../cdp.js").launch(bin, dir);
const REWORD = "Claude Haiku 5.5. Bulk reading and searches only; hand anything with judgment to a stronger route.";

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}`);
      await sleep(40);
    }
  };
  const q = (sel) => `document.querySelector(${JSON.stringify(sel)})`;
  const shown = (sel) => ev(`(() => { const n = ${q(sel)}; return !!n && !n.hidden && n.getClientRects().length > 0; })()`);
  const text = (sel) => ev(`(${q(sel)} || {}).textContent || ""`);
  const click = (sel) => ev(`(${q(sel)}.click(), 1)`);
  const pick = (sel, v) => ev(`(() => { const s = ${q(sel)}; s.focus(); s.value = ${JSON.stringify(v)}; s.dispatchEvent(new Event("change", { bubbles: true })); s.blur(); return s.value; })()`);
  const width = async (w, dark) => {
    await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: w < 500 ? 844 : 900, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
    await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: dark ? "dark" : "light" }] });
    await until(`innerWidth === ${w}`, "the width");
    await sleep(350);
  };
  const shot = async (name, fn) => {
    if (!shots) return;
    for (const w of [1280, 390]) {
      for (const theme of ["light", "dark"]) {
        await width(w, theme === "dark");
        // The mockup draws the chat without the Activity panel. (A click
        // outside the sheet closes it, so not while the sheet is open.)
        await ev(`(() => { const a = document.getElementById("act"); if (document.getElementById("qpanel").hidden && a && a.getBoundingClientRect().width > 0 && getComputedStyle(a).display !== "none") document.getElementById("actclose").click(); return 1; })()`);
        if (fn) await fn(w);
        await sleep(250);
        const r = await c.send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(`${shots}/hub-${name}-${w}-${theme}.png`, Buffer.from(r.data, "base64"));
      }
    }
    await width(1280, false);
  };
  // The option list of a select, with its groups and lines, as text.
  const optionList = (sel) => ev(`(() => { const out = []; for (const n of ${q(sel)}.children) {
    if (n.tagName === "HR") out.push("----");
    else if (n.tagName === "OPTGROUP") { out.push("[" + n.label + "]"); for (const o of n.children) out.push("  " + o.textContent + (o.selected ? " *" : "")); }
    else out.push(n.textContent + (n.selected ? " *" : "")); } return out.join("\\n"); })()`);

  await c.send("Page.enable");
  await width(1280, false);
  await c.load(url + "/auth/login?next=/", `document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`, "the page");
  await ev(`localStorage.clear()`);
  await ev(`location.hash = "#/s/pc/s1"`);
  await until(`!document.getElementById("info").hidden && document.getElementById("infoline").textContent.length > 0`, "the chat strip");
  await sleep(300);
  if (shots) await ev(`(document.getElementById("actclose").click(), 1)`);
  await click("#infoline");
  await until(`document.getElementById("info").open && document.getElementById("model").options.length > 0 && !document.getElementById("subagents-row").hidden`, "the open strip");
  await sleep(300);
  const multi = mode === "two" || mode === "nonadmin";

  // ---- 5a: the strip
  assert.strictEqual(await shown("#profile-row"), multi, "the Profile picker shows only with two or more profiles");
  if (!multi) {
    for (const id of ["#model-chg", "#effort-chg", "#subagents-chg"]) assert.strictEqual(await shown(id), false, id + " stays hidden");
  } else {
    assert.strictEqual(await ev(`document.getElementById("profile").value`), "p_5ec0de0f1ce5");
    assert.deepStrictEqual(await ev(`[...document.getElementById("profile").options].map((o) => o.textContent)`), ["Security work", "Default"]);
    assert.strictEqual(await shown("#model-chg"), false, "the model is the profile's");
    await until(`!document.getElementById("effort-chg").hidden`, "the thinking change line");
    assert.strictEqual(await text("#effort-chg"), "Changed for this chat Profile: High Use profile setting");
    assert.strictEqual(await shown("#subagents-chg"), false, "the Subagents choice is the profile's");
  }

  // ---- 5b: the Subagents select
  const list = await optionList("#subagents");
  if (mode === "old") assert.ok(!list.includes("----"), "an old plugin's list has no line:\n" + list);
  if (mode === "one") assert.ok(!list.includes("----") && !list.includes("Other routes"), "with only Default every route is in the profile:\n" + list);
  if (multi) {
    assert.strictEqual(list, ["Auto (model chooses)", "[Every subagent on]", "  Haiku 5.5", "  DeepSeek V4.1 Flash", "  Kimi K3 *", "No subagents", "----",
      "[Other routes, every subagent on]", "  Sonnet 5.5", "  Opus 5.5", "  Fable 5.2"].join("\n"));
  }
  if (mode === "two") {
    // As the mockup: Auto for this chat, not the profile's Kimi K3.
    await pick("#subagents", "auto");
    await until(`!document.getElementById("subagents-chg").hidden`, "the Subagents change line");
    assert.strictEqual(await text("#subagents-chg"), "Changed for this chat Profile: Kimi K3 Use profile setting");
  }

  // ---- 5c: the sheet
  await click("#qpbtn");
  await until(`[...document.querySelectorAll("#qpanel h3")].some((h) => /Before risky commands/.test(h.textContent))`, "the sheet");
  await sleep(300);
  const heads = () => ev(`[...document.querySelectorAll("#qpanel .qsec > h3")].map((h) => h.textContent.trim())`);
  if (mode === "old") {
    const h = await heads();
    assert.ok(!h.some((x) => /Helpers|Subagent routes|Route descriptions/.test(x)), "an old plugin adds no section: " + h);
  } else {
    await until(`[...document.querySelectorAll("#qpanel h3")].some((h) => /Route descriptions/.test(h.textContent))`, "the profile sections");
    const h = await heads();
    const at = (re) => h.findIndex((x) => re.test(x));
    assert.ok(at(/Before risky commands/) < at(/^Helpers/) && at(/^Helpers/) < at(/^Subagent routes/) && at(/^Subagent routes/) < at(/^Route descriptions/), "section order: " + h);
    if (mode !== "nonadmin") assert.ok(at(/Route descriptions/) < at(/^Tools/), "Tools after the new sections: " + h);
    const pn = mode === "one" ? "Default" : "Security work";
    assert.strictEqual(h[at(/^Subagent routes/)], "Subagent routes4 of 6 on");
    assert.ok((await text("#qpanel")).includes("Starts from the " + pn + " profile. Changes here are for this chat only."));
    assert.ok((await text("#qpanel")).includes("Auto may pick the routes that are on, for this chat. Those in " + pn + " come first."));
    const helpers = await ev(`(() => { const s = document.querySelector('#qpanel select[aria-label="All helpers"]'); return [s.value, s.selectedOptions[0].textContent]; })()`);
    assert.deepStrictEqual(helpers, mode === "one" ? ["mixed", "Different for each helper"] : ["custom-endpoint\nQwen3.6 35B A3B", "Qwen3.6 35B A3B"]);
    const descs = await ev(`[...document.querySelectorAll("#qpanel .qdesc > summary")].map((s) => s.textContent)`);
    assert.deepStrictEqual(descs, mode === "one" ? ["haiku", "flash", "kimi", "sonnet", "opus", "fable"] : ["haiku", "flash", "kimi"]);
  }
  if (mode === "two") {
    // Switch haiku off for this chat, change the helpers and reword haiku, as the mockup.
    await click('#qpanel input[aria-label="Auto may pick haiku"]');
    await until(`/3 of 6 on/.test(document.querySelector("#qpanel").textContent)`, "the count after the switch");
    await until(`document.querySelector('#qpanel input[aria-label="Auto may pick haiku"]').closest("label").textContent.includes("Changed for this chat Profile: on")`, "the switch's change line");
    // The strip's Auto line follows the sheet's switches.
    await until(`document.getElementById("subagents-line").textContent === "The model picks a route for each subagent: Sonnet 5.5, Opus 5.5 or Fable 5.2."`, "the strip's Auto line without Haiku", 5000);
    await pick('#qpanel select[aria-label="All helpers"]', "deepinfra\nKimi K3");
    await until(`[...document.querySelectorAll("#qpanel .qchg")].some((p) => p.textContent === "Changed for this chat Profile: Qwen3.6 35B A3B Use profile setting")`, "the helpers change line");
  }
  if (mode === "two" || mode === "nonadmin") {
    await ev(`document.querySelector("#qpanel .qdesc").open = true`);
    await ev(`(() => { const t = document.querySelector('#qpanel textarea[aria-label="Description of haiku"]'); t.focus(); t.value = ${JSON.stringify(REWORD)}; t.dispatchEvent(new Event("input", { bubbles: true })); t.dispatchEvent(new Event("change", { bubbles: true })); t.blur(); return 1; })()`);
    await until(`document.querySelector("#qpanel .qdesc > summary").textContent === "haiku (changed for this chat)"`, "the reworded route");
  }
  await shot("5c", async (w) => {
    await ev(`document.getElementById("qpanel").scrollTop = 0`);
  });
  if (shots) {
    // The whole sheet, unclipped, as the mockup draws it.
    for (const w of [1280, 390]) {
      for (const theme of ["light", "dark"]) {
        await width(w, theme === "dark");
        const tall = await ev(`(() => { const p = document.getElementById("qpanel"); p.style.maxHeight = "none"; return p.scrollHeight; })()`);
        await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: tall + 420, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
        await sleep(400);
        const box = await ev(`(() => { const r = document.getElementById("qpanel").getBoundingClientRect(); return { x: r.x, y: r.y, width: r.width, height: r.height }; })()`);
        const r = await c.send("Page.captureScreenshot", { format: "png", clip: Object.assign(box, { scale: 1 }) });
        fs.writeFileSync(`${shots}/hub-5c-full-${w}-${theme}.png`, Buffer.from(r.data, "base64"));
        await ev(`(() => { document.getElementById("qpanel").style.maxHeight = ""; return 1; })()`);
      }
    }
    await width(1280, false);
  }
  if (mode === "two" && shots) {
    // The strip as the mockup draws it: after the changes, from a fresh load.
    await ev(`location.reload()`);
    await sleep(500);
    await until(`document.getElementById("info").open && !document.getElementById("subagents-chg").hidden`, "the reloaded strip");
    await click("#infoline");
    await until(`!document.getElementById("info").open`, "the closed strip");
    await shot("5a-closed");
    await click("#infoline");
    await until(`document.getElementById("info").open && !document.getElementById("subagents-chg").hidden`, "the open strip again");
    await shot("5a-open");
    fs.writeFileSync(`${shots}/hub-5b-options-${mode}.txt`, (await optionList("#subagents")) + "\n");
    await shot("5b", async () => { await ev(`document.getElementById("subagents").focus()`); });
    await ev(`document.getElementById("subagents").blur()`);
    await click("#qpbtn");
    await until(`[...document.querySelectorAll("#qpanel h3")].some((h) => /Route descriptions/.test(h.textContent))`, "the sheet again");
  }
  if (mode === "two") {
    // Back to the profile's settings, one by one.
    await click('#qpanel input[aria-label="Auto may pick haiku"] ~ * button, #qpanel label.switch:has(input[aria-label="Auto may pick haiku"]) button.link');
    await until(`/4 of 6 on/.test(document.querySelector("#qpanel").textContent)`, "haiku back to the profile's");
    await click("#qpanel .qdesc .qchg button.link");
    await until(`document.querySelector("#qpanel .qdesc > summary").textContent === "haiku"`, "haiku's wording back");
    await click("#qpanel .qhelpers > .qchg button.link");
    await until(`document.querySelector('#qpanel select[aria-label="All helpers"]').value === "custom-endpoint\\nQwen3.6 35B A3B"`, "the helpers back");
  }
  await click('#qpanel button[aria-label="Close"]');
  await until(`document.getElementById("qpanel").hidden`, "the sheet closed");

  if (mode === "two") {
    // Model and thinking back to the profile's.
    await pick("#model", "deepinfra\nDeepSeek V4.1 Flash");
    // A stream update can draw the line before the switch request returns.
    // pickModel cannot accept another pick until the selector is enabled.
    await until(`!document.getElementById("model-chg").hidden && !document.getElementById("model").disabled`, "the completed model switch");
    assert.strictEqual(await text("#model-chg"), "Changed for this chat Profile: Kimi K3 Use profile setting");
    await click("#model-chg button");
    await until(`document.getElementById("model-chg").hidden && document.getElementById("model").value === "deepinfra\\nKimi K3"`, "the model back");
    await click("#effort-chg button");
    await until(`document.getElementById("effort-chg").hidden && document.getElementById("effort").value === "high"`, "the thinking back");
    await click("#subagents-chg button");
    await until(`document.getElementById("subagents-chg").hidden && document.getElementById("subagents").value === "kimi"`, "the Subagents back");
    // Another profile, then back: the chat takes the profile's model and thinking.
    await pick("#profile", "default");
    await until(`document.getElementById("subagents").value === "auto" && document.getElementById("effort-chg").hidden`, "the Default profile");
    await pick("#effort", "low");
    await sleep(300);
    await pick("#profile", "p_5ec0de0f1ce5");
    await until(`document.getElementById("effort").value === "high" && document.getElementById("subagents").value === "kimi"`, "Security work again");

    // ---- the new chat: the page chat before its first message.
    await c.load(url + "/pagechat", `document.getElementById("info")`, "the page chat");
    await until(`!document.getElementById("info").hidden`, "the page chat's strip");
    await click("#infoline");
    await until(`!document.getElementById("profile-row").hidden && document.getElementById("profile").options.length === 2`, "the new chat's Profile picker");
    assert.strictEqual(await ev(`document.getElementById("profile").value`), "default", "new chats start on Default");
    await pick("#profile", "p_5ec0de0f1ce5");
    await until(`document.getElementById("model").value === "deepinfra\\nKimi K3" && document.getElementById("effort").value === "high"`, "the profile's model and thinking");
    await pick("#profile", "default");
    await ev(`(() => { const i = document.getElementById("input"); i.value = "Hello."; i.form.requestSubmit(); return 1; })()`);
    try {
      await until(`/^#\\/s\\/pc\\//.test(location.hash)`, "the new chat", 30000);
    } catch (e) {
      console.log("page:", await ev(`JSON.stringify({ banner: document.getElementById("banner").textContent, hash: location.hash, input: document.getElementById("input").value })`));
      throw e;
    }
    await sleep(1500);
  }
  console.log("ok");
  await c.close();
})().catch((e) => { console.error(e); process.exit(1); });