"use strict";
// Drives Settings > Profiles and Settings > Subagent routes in the real hub
// page, in headless Chrome with real pointer clicks.
// usage: node run.js CHROME HUB_URL PROFILE_DIR ROLE
// ROLE admin (bob, models admin of home): edits a route and saves it, adds a
//   route and deletes it, makes a profile with a ticked provider and a single
//   model (tri-state), duplicates it and deletes the copy.
// ROLE user (alice, no models admin): has Profiles but no Subagent routes
//   tab, gets 403 for a route change, and makes, edits and deletes a profile.
// PROFILES_SHOTS=dir saves hub-s1..s4-<390|1280>-<light|dark>.png of the four
// screens of the admin run.
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const [bin, url, dir, role] = process.argv.slice(2);
const shots = process.env.PROFILES_SHOTS || "";
const { connect } = require("../cdp.js").launch(bin, dir);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const J = JSON.stringify;
// Without shots the fixture also has the deployment's read-only "Open models".
const base = shots ? 2 : 3;

(async () => {
  const c = await connect();
  const { ev, send } = c;
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    for (;;) {
      const v = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (v) return v;
      if (Date.now() > end) {
        const t = await ev(`(() => { const p = document.querySelector(".set-pane:not([hidden])"); return p ? p.innerText.slice(0, 1500) : "(no pane)"; })()`);
        throw new Error(`timed out waiting for ${what}; pane:\n${t}`);
      }
      await sleep(40);
    }
  };
  const view = async (w, h, dark) => {
    await send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 700 ? 2 : 1, mobile: w < 700 });
    await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: dark ? "dark" : "light" }] });
  };
  await send("Page.enable");
  await view(1280, 900, false);

  const pane = (id) => `document.getElementById(${J("set-" + id)})`;
  const seen = (id, sel) => `[...${pane(id)}.querySelectorAll(${J(sel)})].filter((n) => n.getClientRects().length)`;
  const press = async (expr, what) => {
    await until(`!!(${expr})`, what);
    const p = await ev(`(() => { const n = ${expr}; n.scrollIntoView({ block: "center" }); const r = n.getBoundingClientRect(); return { x: r.x + Math.min(r.width / 2, 20), y: r.y + r.height / 2, w: r.width }; })()`);
    assert.ok(p && p.w, "no box for " + what);
    for (const type of ["mousePressed", "mouseReleased"]) await send("Input.dispatchMouseEvent", { type, x: p.x, y: p.y, button: "left", clickCount: 1 });
    await sleep(80);
  };
  const fill = (expr, value) => ev(`(() => { const n = ${expr}; n.focus(); n.value = ${J(value)}; n.dispatchEvent(new Event("input", { bubbles: true })); n.dispatchEvent(new Event("change", { bubbles: true })); return true; })()`);
  const choose = (expr, value) => ev(`(() => { const n = ${expr}; n.value = ${J(value)}; n.dispatchEvent(new Event("change", { bubbles: true })); return n.value === ${J(value)}; })()`);
  const btn = (id, text, scope = "") => `${seen(id, scope + " button")}.find((b) => b.textContent.trim() === ${J(text)})`;
  const tab = async (k) => { await press(`document.getElementById("settab-${k}")`, "the " + k + " tab"); };
  const card = (id, name) => `${seen(id, ".card h4, .rcard h4")}.find((h) => h.firstChild.textContent === ${J(name)}).closest(".card, .rcard")`;

  await send("Page.navigate", { url: url + "/auth/login?next=/" });
  await until(`document.getElementById("gearbtn") && document.getElementById("sessions")`, "the hub page", 30000);
  await until(`(() => { if (!document.getElementById("settings").open) document.getElementById("gearbtn").click(); return document.getElementById("settings").open; })()`, "Settings to open");

  const shot = async (name, grow) => {
    if (!shots) return;
    const g = (on) => ev(`(() => { const d = document.getElementById("settings"), set = (n, k, v) => (${on} ? n.style.setProperty(k, v, "important") : n.style.removeProperty(k));
      set(d, "height", "auto"); set(d, "max-height", "none"); set(d, "margin-top", "12px"); set(d, "margin-bottom", "12px"); set(d, "grid-template-rows", "auto auto"); set(d, "align-content", "start"); set(d, "min-height", innerWidth < 700 ? innerHeight + "px" : "0"); set(d, "top", "0"); set(d, "bottom", "auto");
      for (const n of d.querySelectorAll(".set-panes, .set-tabs")) set(n, "overflow", "visible"); return true; })()`);
    // No hover highlight where the last click left the mouse.
    await send("Input.dispatchMouseEvent", { type: "mouseMoved", x: 1, y: 1 });
    for (const w of [390, 1280]) {
      for (const dark of [false, true]) {
        await view(w, 900, dark);
        await ev(`(() => { const d = document.getElementById("settings"); d.classList.toggle("m-pane", innerWidth < 700); d.classList.toggle("m-list", false); document.getElementById("setback").hidden = innerWidth >= 700; return true; })()`);
        await g(true);
        await sleep(250);
        const h = await ev(`Math.ceil(document.getElementById("settings").getBoundingClientRect().height + 24)`);
        await view(w, Math.max(900, h), dark);
        await sleep(350);
        const r = await send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(path.join(shots, `hub-${name}-${w}-${dark ? "dark" : "light"}.png`), Buffer.from(r.data, "base64"));
      }
    }
    await g(false);
    await view(1280, 900, false);
    await sleep(200);
  };

  if (role === "admin") await admin();
  else await user();
  assert.ok(await ev(`document.documentElement.scrollWidth <= innerWidth`), "nothing overflows sideways");
  c.close();
  console.log(role + " ok");
  process.exit(0);

  async function admin() {
    assert.ok(await ev(`!!document.getElementById("settab-profiles") && !!document.getElementById("settab-routes")`), "an admin has both tabs");
    // ---- screen 1: the routes
    await tab("routes");
    await until(`${seen("routes", ".rcard")}.length === 6`, "six route cards");
    assert.ok((await ev(`${pane("routes")}.innerText`)).includes("Named models that subagents can run on."), "the intro line");
    const pv1 = await ev(`document.getElementById("pv1").textContent`);
    assert.ok(pv1.includes("auto. Pick each subagent's `option` from the routes Auto may pick:\n- haiku: Claude Haiku 5.5."), "preview: " + pv1);
    assert.ok(!/\n- flash:/.test(pv1.split("Subagent tool description")[0]), "flash is not on Auto, so not in the note");
    assert.ok(/\nflash: .* Only when the user pins this chat's subagents to it\./.test(pv1), "flash is listed with its pin-only sentence");
    await shot("s1");
    // ---- screen 2: edit haiku
    await press(`${seen("routes", ".rcard button")}.find((b) => b.getAttribute("aria-label") === "Edit haiku")`, "Edit haiku");
    await until(`${seen("routes", "h2")}.some((h) => h.textContent === "Edit route")`, "Edit route");
    assert.ok(await ev(`${pane("routes")}.querySelector("select[aria-label=Connection]").value === "claude-pool"`), "connection");
    // On a phone the dialog's header names the tab; the edit screen keeps its own heading, as the mockup.
    await view(390, 900, false);
    await sleep(150);
    assert.ok(await ev(`${seen("routes", "h2")}.some((h) => h.textContent === "Edit route")`), "Edit route heading at 390");
    await view(1280, 900, false);
    await shot("s2");
    const desc = descHaikuText();
    await fill(`${pane("routes")}.querySelector("textarea[aria-label='Description the main model reads']")`, desc + " Edited in the browser.");
    assert.ok((await ev(`document.getElementById("pv2").textContent`)).startsWith("haiku: " + desc + " Edited in the browser."), "pv2 follows the text");
    await press(`document.getElementById("route-save")`, "Save route");
    await until(`${seen("routes", ".rcard .desc")}.some((d) => d.textContent.endsWith("Edited in the browser."))`, "the saved text in the list");
    // Cancel returns to the list.
    await press(`${seen("routes", ".rcard button")}.find((b) => b.getAttribute("aria-label") === "Edit sonnet")`, "Edit sonnet");
    await press(btn("routes", "Cancel"), "Cancel");
    await until(`${seen("routes", ".rcard")}.length === 6`, "back on the list");
    // Add a route, then delete it.
    await press(`document.getElementById("route-add")`, "Add route");
    await fill(`${pane("routes")}.querySelector("input[aria-label=Name]")`, "scout");
    await fill(`${pane("routes")}.querySelector("textarea[aria-label='Description the main model reads']")`, "A scout.");
    await press(`document.getElementById("route-save")`, "Save route");
    await until(`${seen("routes", ".rcard")}.length === 7`, "seven route cards");
    await press(`${seen("routes", ".rcard button")}.find((b) => b.getAttribute("aria-label") === "Edit scout")`, "Edit scout");
    await press(`document.getElementById("route-delete")`, "Delete route");
    await press(`document.getElementById("route-delete")`, "Delete route again");
    await until(`${seen("routes", ".rcard")}.length === 6`, "six cards again");

    // ---- screens 3 and 4: the profiles
    await tab("profiles");
    await until(`${seen("profiles", ".card")}.length === ${base}`, "the profile cards");
    if (!shots) {
      const deploy = await ev(`${card("profiles", "Open models")}.innerText`);
      assert.ok(deploy.includes("Set in the deployment config") && !/Edit|Delete/.test(deploy), "a deployment profile is read-only: " + deploy);
    }
    assert.ok((await ev(`${card("profiles", "Default")}.innerText`)).includes("Used for new chats"), "Default is marked");
    // Default's match is the plugin's providers ["*"]: every connection, no chip.
    assert.ok(await ev(`${card("profiles", "Default")}.innerText.includes("Every connection.") && !${card("profiles", "Default")}.querySelector(".chip")`), "Default is on every connection");
    // The plugin lists Default last (match order); the list shows it first, as the mockup.
    assert.strictEqual(await ev(`${seen("profiles", ".card h4")}[0].firstChild.textContent`), "Default", "Default comes first");
    await shot("s3");
    await press(`${seen("profiles", ".card button")}.find((b) => b.getAttribute("aria-label") === "Edit Security work")`, "Edit Security work");
    await until(`${seen("profiles", "h2")}.some((h) => h.textContent === "Edit profile")`, "Edit profile");
    assert.ok((await ev(`document.getElementById("pv4").textContent`)).includes("- haiku: Claude Haiku 5.5. Fast route for volume work and many parallel tasks"), "profile wording in the preview");
    assert.ok((await ev(`${pane("profiles")}.innerText`)).includes("Shared text changed"), "Shared text changed");
    // As the mockup: "Use shared text" sits on the line of the "Changed for this profile" tag.
    for (const w of [1280, 390]) {
      await view(w, 900, false);
      await sleep(150);
      assert.ok(await ev(`${seen("profiles", "h2")}.some((h) => h.textContent === "Edit profile")`), "Edit profile heading at " + w);
      const gap = await ev(`(() => { const b = ${btn("profiles", "Use shared text")}, t = b.parentNode.querySelector(".tag"); const r = b.getBoundingClientRect(), s = t.getBoundingClientRect(); return Math.abs((r.top + r.bottom) / 2 - (s.top + s.bottom) / 2); })()`);
      assert.ok(gap < 6, `at ${w}px "Use shared text" is ${gap}px off the tag's line`);
      // Textareas fit their text, as the mockup draws them.
      const clipped = await ev(`${seen("profiles", "textarea")}.filter((t) => t.scrollHeight > t.clientHeight + 2).map((t) => t.getAttribute("aria-label"))`);
      assert.deepStrictEqual(clipped, [], `at ${w}px textareas clip their text`);
    }
    await view(1280, 900, false);
    // As the mockup's block flow: a section's hint sits right under its heading.
    const under = await ev(`(() => { const s = ${seen("profiles", ".sec")}.find((n) => n.textContent === "Use this profile for chats on"); return s.nextElementSibling.getBoundingClientRect().top - s.getBoundingClientRect().bottom; })()`);
    assert.ok(under <= 7, `the hint is ${under}px under its heading`);
    await shot("s4");
    // Standing-rule extraction lists the subagent routes (by title), and reads back what the profile saved.
    const ruleSel = `${pane("profiles")}.querySelector("select[aria-label='Standing-rule extraction']")`;
    assert.strictEqual(await ev(`${ruleSel}.options[0].textContent`), "Default");
    assert.strictEqual(await ev(`${ruleSel}.querySelector("option[value=kimi]").textContent`), "Kimi K3", "route titles");
    assert.strictEqual(await ev(`${ruleSel}.value`), "", "unset is the instance default");
    assert.deepStrictEqual(await ev(`[...${ruleSel}.options].slice(1).map((o) => o.value)`), ["haiku", "flash", "kimi", "sonnet", "opus", "fable"]);
    await choose(ruleSel, "kimi");
    await press(`document.getElementById("profile-save")`, "Save profile");
    await until(`${seen("profiles", ".card")}.length === ${base}`, "back on the profile list");
    await press(`${seen("profiles", ".card button")}.find((b) => b.getAttribute("aria-label") === "Edit Security work")`, "Edit Security work again");
    await until(`document.getElementById("profile-save")`, "the form");
    assert.strictEqual(await ev(`${ruleSel}.value`), "kimi", "reads rule_extractor_routes back");
    // Back to the instance default: saved as unset.
    await choose(ruleSel, "");
    await press(`document.getElementById("profile-save")`, "Save profile");
    await until(`${seen("profiles", ".card")}.length === ${base}`, "back on the profile list");

    await press(`document.getElementById("profile-new")`, "New profile");
    await fill(`document.getElementById("profile-name")`, "Night shift");
    const box = (sel) => `${pane("profiles")}.querySelector(${J(sel)})`;
    // Tick a whole provider: every model follows, and it is saved as the provider id.
    await press(box(`input[data-provider="claude-pool"]`), "the Claude pool box");
    assert.ok(await ev(`${box('input[data-provider="claude-pool"]')}.checked && ${box('input[data-model="claude-pool/claude-opus-5-5"]')}.checked`), "all of its models tick");
    assert.ok((await ev(`${pane("profiles")}.innerText`)).includes("All models, including new ones"), "the all-models note");
    // One model of another provider: that box is indeterminate, and the model is saved alone.
    await press(`${box('input[data-provider="deepinfra"]')}.closest(".prov").querySelector("summary")`, "open DeepInfra");
    await press(box(`input[data-model="deepinfra/Kimi K3"]`), "the Kimi K3 box");
    assert.ok(await ev(`${box('input[data-provider="deepinfra"]')}.indeterminate && !${box('input[data-provider="deepinfra"]')}.checked`), "tri-state: " + await ev(`${box('input[data-provider="deepinfra"]')}.closest(".prov").outerHTML`));
    assert.ok((await ev(`${pane("profiles")}.innerText`)).includes("1 of 3 models"), "1 of 3 models");
    // Untick one model of the ticked provider: it becomes indeterminate, then tick it back.
    await press(`${box('input[data-provider="claude-pool"]')}.closest(".prov").querySelector("summary")`, "open Claude pool");
    await press(box(`input[data-model="claude-pool/claude-haiku-5-5"]`), "the Haiku box");
    assert.ok(await ev(`${box('input[data-provider="claude-pool"]')}.indeterminate`), "partial provider is indeterminate");
    await press(box(`input[data-model="claude-pool/claude-haiku-5-5"]`), "the Haiku box again");
    assert.ok(await ev(`${box('input[data-provider="claude-pool"]')}.checked && !${box('input[data-provider="claude-pool"]')}.indeterminate`), "all ticked again");
    await choose(`${pane("profiles")}.querySelector("select[aria-label=Thinking]")`, "low");
    await press(`document.getElementById("profile-save")`, "Save profile");
    await until(`${seen("profiles", ".card")}.length === ${base + 1}`, "the new profile card");
    // Duplicate, then delete the copy.
    await press(`${seen("profiles", ".card button")}.find((b) => b.getAttribute("aria-label") === "Duplicate Night shift")`, "Duplicate");
    await until(`${seen("profiles", ".card h4")}.some((h) => h.firstChild.textContent === "Night shift copy")`, "the copy");
    await press(`${seen("profiles", ".card button")}.find((b) => b.getAttribute("aria-label") === "Delete Night shift copy")`, "Delete copy");
    await press(`${seen("profiles", ".card button")}.find((b) => b.getAttribute("aria-label") === "Delete Night shift copy")`, "Delete copy again");
    await until(`${seen("profiles", ".card")}.length === ${base + 1}`, "the copy is gone");
    // Edit the new profile: single Kimi K3 only (saved with its provider unticked).
    await press(`${seen("profiles", ".card button")}.find((b) => b.getAttribute("aria-label") === "Edit Night shift")`, "Edit Night shift");
    await until(`document.getElementById("profile-save")`, "the form");
    assert.strictEqual(await ev(`${box("select[aria-label='Standing-rule extraction']")}.value`), "", "unset reads back as Default");
    await choose(box("select[aria-label='Standing-rule extraction']"), "haiku");
    await press(`document.getElementById("profile-save")`, "Save profile");
    await until(`${seen("profiles", ".card")}.length === ${base + 1}`, "saved with a rule-extraction route");
    await press(`${seen("profiles", ".card button")}.find((b) => b.getAttribute("aria-label") === "Edit Night shift")`, "Edit Night shift again");
    await until(`document.getElementById("profile-save")`, "the form again");
    assert.strictEqual(await ev(`${box("select[aria-label='Standing-rule extraction']")}.value`), "haiku", "reads haiku back");
    await press(box(`input[data-provider="claude-pool"]`), "untick Claude pool");
    await press(`${seen("profiles", "button")}.find((b) => b.textContent === "Cancel")`, "Cancel without saving");
    await until(`${seen("profiles", ".card")}.length === ${base + 1}`, "back");
    // Mobile width keeps the pane readable.
    await view(390, 900, false);
    await sleep(200);
  }

  async function user() {
    assert.ok(await ev(`!!document.getElementById("settab-profiles")`), "a user has Profiles");
    assert.ok(await ev(`!document.getElementById("settab-routes")`), "a non-admin has no Subagent routes tab");
    const code = await ev(`(async () => { const me = await (await fetch("/api/me")).json(); const r = await fetch("/api/backends/pc/routes", { method: "POST", headers: { "Content-Type": "application/json", "X-CSRF-Token": me.csrf }, body: JSON.stringify({ name: "x" }) }); return r.status; })()`);
    assert.strictEqual(code, 403, "the hub refuses a route change");
    await tab("profiles");
    await until(`${seen("profiles", ".card")}.length === ${base}`, "the profile cards");
    await press(`document.getElementById("profile-new")`, "New profile");
    await fill(`document.getElementById("profile-name")`, "Mine");
    await press(`document.getElementById("profile-save")`, "Save profile");
    await until(`${seen("profiles", ".card")}.length === ${base + 1}`, "the new profile");
    await press(`${seen("profiles", ".card button")}.find((b) => b.getAttribute("aria-label") === "Edit Mine")`, "Edit Mine");
    await fill(`document.getElementById("profile-name")`, "Mine two");
    await press(`document.getElementById("profile-save")`, "Save profile");
    await until(`${seen("profiles", ".card h4")}.some((h) => h.firstChild.textContent === "Mine two")`, "renamed");
    await press(`${seen("profiles", ".card button")}.find((b) => b.getAttribute("aria-label") === "Delete Mine two")`, "Delete");
    await press(`${seen("profiles", ".card button")}.find((b) => b.getAttribute("aria-label") === "Delete Mine two")`, "Delete again");
    await until(`${seen("profiles", ".card")}.length === ${base}`, "deleted");
    await press(`document.getElementById("profile-new")`, "New profile");
    await fill(`document.getElementById("profile-name")`, "Mine");
    await press(`document.getElementById("profile-save")`, "Save profile");
    await until(`${seen("profiles", ".card")}.length === ${base + 1}`, "kept");
  }
  function descHaikuText() { return "Claude Haiku 5.5. Fast and the cheapest Claude route. Volume work and many parallel tasks: searches, reading and summarizing files, data gathering, simple code changes and checks."; }
})().catch((e) => { console.error(e.stack || e); process.exit(1); });