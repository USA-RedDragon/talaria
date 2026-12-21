"use strict";
// Drives Settings > Skills and tools > Skills in the real hub page: headless
// Chrome as a 390 px phone (DevTools protocol) or headless Firefox as a 1280 px
// desktop (WebDriver BiDi), with real pointer clicks.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR ROLE FILES_DIR
// ROLE sender (alice, agent admin of pc, which has the sample skills):
//   opens Release notes and a linked file, edits and saves it, exports it as a
//   .zip and a .skill.md (the bytes the page downloaded go to FILES_DIR), shares
//   it with bob, writes a new skill (live checks, then Save) and deletes it, and
//   has the agent draft one into the editor.
// ROLE recipient (bob, agent admin of home): sees the pending share, reads its
//   script and previews it, imports each exported file back (then deletes it),
//   and accepts the share, which shows as Imported from alice, off.
// SKILLS_SHOTS=dir (Chrome only) saves skill-<screen>-<390|1280>-<light|dark>.png.
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const [bin, url, dir, role, files] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const shots = firefox ? "" : process.env.SKILLS_SHOTS || "";
const { connect } = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const J = JSON.stringify;
const PHONE = 390;

(async () => {
  const c = await connect();
  const { ev, send } = c;
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) {
        const state = await ev(`(() => { const p = ${pane}, d = document.getElementById("settings"), tabs = document.getElementById("settabs"); return {
          pane: p?.outerHTML.slice(0, 2000),
          dialog: d?.className, open: d?.open, tab: tabs?.querySelector('[aria-selected="true"]')?.id,
          active: document.activeElement?.id, tabsScroll: tabs?.scrollTop,
          input: window.__skillInput, fetch: window.__skillFetch,
          network: performance.getEntriesByType("resource").filter((r) => new URL(r.name).pathname.startsWith("/api/")).slice(-30).map((r) => [new URL(r.name).pathname, r.responseStatus, Math.round(r.startTime), Math.round(r.duration)])
        }; })()`);
        throw new Error(`timed out waiting for ${what}; last ${J(last)}; state:\n${J(state)}`);
      }
      await sleep(40);
    }
  };
  const view = async (w, h, dark) => {
    if (firefox) {
      await send("browsingContext.setViewport", { context: c.context, viewport: { width: w, height: h } });
      return;
    }
    await send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 700 ? 2 : 1, mobile: w < 700 });
    await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: dark ? "dark" : "light" }] });
  };
  if (!firefox) await send("Page.enable");
  await view(firefox ? 1280 : PHONE, 900, false);

  // Finders, as page expressions.
  const pane = `document.getElementById(${J(role === "member" ? "set-shared" : "set-tools")})`;
  const seen = (sel) => `[...${pane}.querySelectorAll(${J(sel)})].filter((n) => n.getClientRects().length)`;
  const button = (text, scope = "") => `${seen(scope + " button")}.find((b) => b.textContent.trim() === ${J(text)})`;
  const row = (label) => `${seen(".skgroup .lst > div .tx")}.find((t) => t.querySelector("b").textContent === ${J(label)})`;
  const text = (sel) => ev(`${seen(sel)}.map((n) => n.textContent.trim())`);
  const say = (sel = ".say") => ev(`${seen(sel)}.map((n) => n.innerText.replace(/\\s+/g, " ").trim())`);

  const discoveryClick = async () => {
    await until(`typeof window.__releaseDiscovery === "function"`, "Models discovery to start");
    const p = await c.target.point("#settab-tools");
    const pointer = async (down) => {
      if (firefox) {
        const actions = down ? [{ type: "pointerMove", x: Math.round(p.x), y: Math.round(p.y) }, { type: "pointerDown", button: 0 }] : [{ type: "pointerUp", button: 0 }];
        await send("input.performActions", { context: c.context, actions: [{ type: "pointer", id: "m", parameters: { pointerType: "mouse" }, actions }] });
      } else {
        await send("Input.dispatchMouseEvent", { type: down ? "mousePressed" : "mouseReleased", x: p.x, y: p.y, button: "left", clickCount: 1 });
      }
    };
    await pointer(true);
    assert.ok(await ev(`window.__skillInput.some(([type,, id]) => type === "pointerdown" && id === "settab-tools")`), "pressed Skills and tools before discovery completed");
    assert.strictEqual(await ev(`(async () => { window.__releaseDiscovery(); return (await window.__discovery).length; })()`), 0, "fixture has no read-only Models tab");
    await pointer(false);
  };
  const holdDiscovery = () => ev(`(() => {
    const create = window.HubModelSettings;
    window.HubModelSettings = (...args) => {
      const model = create(...args), discover = model.discover;
      model.discover = (...args) => {
        const gate = new Promise((resolve) => { window.__releaseDiscovery = resolve; });
        return window.__discovery = Promise.all([discover(...args), gate]).then(([found]) => found);
      };
      return model;
    };
    return true;
  })()`);

  // press clicks the middle of what expr finds with a real pointer.
  const press = async (expr, what) => {
    await until(`!!(${expr})`, what);
    const p = await ev(`(() => { const n = ${expr}; n.scrollIntoView({ block: "center" }); const r = n.getBoundingClientRect(); return { x: r.x + Math.min(r.width / 2, 40), y: r.y + r.height / 2, w: r.width }; })()`);
    assert.ok(p && p.w, "no box for " + what);
    if (firefox) {
      await c.click(p.x, p.y);
    } else {
      for (const type of ["mousePressed", "mouseReleased"]) await send("Input.dispatchMouseEvent", { type, x: p.x, y: p.y, button: "left", clickCount: 1 });
    }
    await sleep(60);
  };
  // fill sets a field's text and tells the page, as typing does.
  const fill = (expr, value) => ev(`(() => { const n = ${expr}; n.focus(); n.value = ${J(value)}; n.dispatchEvent(new Event("input", { bubbles: true })); return true; })()`);

  const open = async () => {
    await ev(`window.__old = true`);
    if (firefox) await c.goto(url + "/auth/login?next=/");
    else await send("Page.navigate", { url: url + "/auth/login?next=/" });
    await until(`!window.__old && typeof document.getElementById("gearbtn")?.onclick === "function" && document.getElementById("sessions")`, "the hub page", 30000);
    await ev(`(() => {
      const input = window.__skillInput = [], fetches = window.__skillFetch = [];
      let pressed;
      for (const type of ["pointerdown", "pointerup", "click"]) document.addEventListener(type, (e) => {
        if (!document.getElementById("settings").open && e.target.id !== "gearbtn") return;
        const tab = e.target.closest("[role=tab]");
        if (type === "pointerdown") pressed = tab;
        input.push([type, Math.round(performance.now()), tab?.id || e.target.id, e.clientX, e.clientY, pressed?.isConnected]);
        if (input.length > 18) input.shift();
      }, true);
      const nativeFetch = window.fetch;
      window.fetch = (...args) => {
        const pending = nativeFetch(...args);
        const url = args[0];
        if (typeof url !== "string" || !url.startsWith("/api/agent/") || !url.endsWith("/skills")) return pending;
        const row = [url, Math.round(performance.now()), "pending"];
        fetches.push(row);
        if (fetches.length > 8) fetches.shift();
        pending.then((r) => { row[2] = r.status; }, (e) => { row[2] = String(e); });
        return pending;
      };
      return true;
    })()`);
    if (role === "tab-discovery") await holdDiscovery();
    await until(`(() => { if (!document.getElementById("settings").open) document.getElementById("gearbtn").click(); return document.getElementById("settings").open; })()`, "Settings to open");
    if (role === "member") {
      // Not an agent admin: no Skills and tools, only the skills shared with them.
      assert.ok(await ev(`!document.getElementById("settab-tools")`), "a member has no Skills and tools tab");
      await press(`document.getElementById("settab-shared")`, "the Skills tab");
      await until(`${seen(".skinbox .card")}.length > 0`, "the shared skill");
      return;
    }
    if (role === "tab-discovery") await discoveryClick();
    else await press(`document.getElementById("settab-tools")`, "the Skills and tools tab");
    await until(`${seen(".skgroup .lst > div .tx")}.length > 0`, "the skill rows");
  };
  const toList = async () => {
    await press(`${seen("button.back")}[0]`, "the back button");
    await until(`${seen(".skgroup .lst > div .tx")}.length > 0`, "the skill list");
  };
  const meta = () => ev(`Object.fromEntries(${seen(".skv dl.meta dt")}.map((d) => [d.textContent, d.nextElementSibling.textContent]))`);
  const checksOK = (n) => until(`${seen(".skv ul.checks li")}.length === ${n} && ${seen(".skv ul.checks li .ok")}.length === ${n}`, n + " passing checks");

  // shot saves the screen at 390 and 1280 px, light and dark. The Settings
  // dialog is let grow to its content for the picture only, so the whole pane shows.
  const shot = async (name) => {
    if (!shots) return;
    // The page's CSP keeps out a <style> element; CSSOM changes are allowed.
    const grow = (on) => ev(`(() => { const d = document.getElementById("settings"), set = (n, k, v) => (${on} ? n.style.setProperty(k, v, "important") : n.style.removeProperty(k));
      set(d, "height", "auto"); set(d, "max-height", "none"); set(d, "margin-top", "12px"); set(d, "margin-bottom", "12px"); set(d, "grid-template-rows", "auto auto"); set(d, "align-content", "start"); set(d, "min-height", innerWidth < 700 ? innerHeight + "px" : "0"); set(d, "top", "0"); set(d, "bottom", "auto");
      for (const n of d.querySelectorAll(".set-panes, .set-tabs")) set(n, "overflow", "visible"); return true; })()`);
    await grow(true);
    for (const w of [PHONE, 1280]) {
      for (const dark of [false, true]) {
        await view(w, 900, dark);
        await grow(true);
        await sleep(250);
        const h = await ev(`Math.ceil(document.getElementById("settings").getBoundingClientRect().height + 24)`);
        await view(w, Math.max(900, h), dark);
        await sleep(350);
        const r = await send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(path.join(shots, `skill-${name}-${w}-${dark ? "dark" : "light"}.png`), Buffer.from(r.data, "base64"));
      }
    }
    await grow(false);
    await view(PHONE, 900, false);
    await sleep(200);
  };

  await open();
  if (role === "sender") await sender();
  else if (role === "member") await member();
  else if (role === "recipient") await recipient();
  await noSideways();
  c.close();
  console.log(role + " ok");
  process.exit(0);

  async function noSideways() {
    assert.ok(await ev(`document.documentElement.scrollWidth <= innerWidth`), "nothing overflows sideways");
  }

  async function sender() {
    // The list: rows with where each came from, a switch and a chevron; no pending card.
    const rows = await ev(`${seen(".skgroup .lst > div")}.map((r) => ({ name: r.querySelector("b").textContent, sub: r.querySelector(".tx span").textContent, when: (r.querySelector(".tx .when") || {}).textContent || "", whenTitle: (r.querySelector(".tx .when") || {}).title || "", sw: !!r.querySelector("input.toggle"), chev: !!r.querySelector("svg.chev") }))`);
    const byName = Object.fromEntries(rows.map((r) => [r.name, r]));
    assert.ok(byName["Release notes"] && byName["Release notes"].sub.includes("Made by the agent"), "release notes row: " + J(rows));
    assert.ok(byName["Meeting recap"].sub.includes("Imported from recap.skill.zip"), "imported row says its file: " + J(byName["Meeting recap"]));
    // Each row says when it last changed, in words, with the full date on hover.
    const fullDate = await ev(`HubAgent.changedText("2026-11-28T09:30:00Z")`);
    assert.ok(/^changed .+ ago$|^changed on /.test(byName["Release notes"].when), "release notes row says when it changed: " + J(byName["Release notes"]));
    assert.ok(byName["Release notes"].sub.endsWith(byName["Release notes"].when), "the change comes last: " + J(byName["Release notes"]));
    assert.strictEqual(byName["Release notes"].whenTitle, fullDate, "the full date on hover");
    assert.ok(rows.every((r) => r.when.startsWith("changed ")), "every row says when it changed: " + J(rows));
    assert.ok(rows.every((r) => r.sw && r.chev), "every row has a switch and a chevron");
    assert.ok(!(await ev(`${seen(".skinbox")}.length`)), "no pending card for alice");
    await shot("list");

    // The switch keeps its own click: it turns the skill off and does not open it.
    await press(`${row("Release notes")}.parentElement.querySelector("input.toggle")`, "the release notes switch");
    await until(`${seen(".tpart > .say")}.some((s) => s.textContent.includes("Release notes is off"))`, "the switch's line");
    assert.ok(!(await ev(`${seen(".skv")}.length`)), "the switch did not open the skill");
    await press(`${row("Release notes")}.parentElement.querySelector("input.toggle")`, "the release notes switch again");
    await until(`${seen(".tpart > .say")}.some((s) => s.textContent.includes("Release notes is on"))`, "on again");

    // Open a skill.
    await press(row("Release notes"), "the release notes row");
    await until(`${seen(".skv .title h2")}.length && ${seen(".skv .doc .md")}.length`, "the skill page");
    assert.deepStrictEqual(await text(".skv .title > *"), ["Release notes", "Global", "on"], "title and pills");
    const m = await meta();
    const changed = await ev(`HubAgent.changedText("2026-11-28T09:30:00Z")`);
    assert.deepStrictEqual(Object.keys(m), ["Origin", "Scope", "Last changed", "Used", "Category", "Path"], "meta rows");
    assert.strictEqual(m.Origin, "Made by the agent");
    assert.strictEqual(m.Scope, "Global (every chat)");
    assert.strictEqual(m["Last changed"], changed);
    assert.ok(/^28 Nov 2026, \d\d:\d\d$/.test(changed), "last changed " + changed);
    assert.strictEqual(m.Used, "12 times");
    assert.strictEqual(m.Category, "writing");
    assert.ok(m.Path.includes("release-notes"), "path " + m.Path);
    assert.deepStrictEqual(await text(".skv .skbar:not(.exp) > button"), ["Copy SKILL.md", "Export", "Share with a user", "Edit", "Delete"], "the bar");
    assert.deepStrictEqual(await text(".skv .files > *"), ["SKILL.md", "references", "format.md", "scripts", "check.shscript"], "files by folder, the script tagged");
    assert.deepStrictEqual(await text(".skv .doc .path span"), ["SKILL.md", "read-only"], "doc header");
    assert.ok((await text(".skv .doc .codeblock.fm code"))[0].startsWith("name: release-notes"), "front matter as its own block");
    await shot("detail");

    // A linked file.
    await press(button("check.shscript", ".skv .files"), "the check.sh chip");
    await until(`${seen(".skv .doc .path span")}[0].textContent === "scripts/check.sh" && ${seen(".skv .doc .codeblock code")}.length`, "the script");
    assert.deepStrictEqual(await ev(`${seen(".skv .files button")}.map((b) => b.getAttribute("aria-pressed"))`), ["false", "false", "true"], "the chip is pressed");
    assert.strictEqual((await text(".skv .skbar > button"))[0], "Copy check.sh");
    await shot("file");
    await press(button("SKILL.md", ".skv .files"), "the SKILL.md chip");
    await until(`${seen(".skv .doc .path span")}[0].textContent === "SKILL.md"`, "SKILL.md again");

    // Edit and save.
    await press(button("Edit", ".skv .skbar"), "Edit");
    await until(`${seen(".skv h2.ph")}.some((h) => h.textContent === "Edit Release notes")`, "the editor");
    assert.ok(await ev(`${seen(".skv input")}[0].disabled && ${seen(".skv input")}[0].value === "release-notes"`), "the name is fixed while editing");
    await checksOK(5);
    const before = await ev(`${seen(".skv textarea")}[0].value`);
    await fill(`${seen(".skv textarea")}[0]`, before + "\n## Extra steps\n\nCheck the dates.\n");
    await sleep(500);
    await checksOK(5);
    await press(button("Save skill"), "Save skill");
    await until(`${seen(".skv .say")}.some((s) => s.textContent.includes("Saved."))`, "saved");
    await until(`${seen(".skv .doc .md h2")}.some((h) => h.textContent === "Extra steps")`, "the saved text shown");
    assert.strictEqual((await meta())["Last changed"], await ev(`HubAgent.changedText("2026-12-02T12:00:00Z")`), "an edit changes Last changed");

    // Export both formats; keep the bytes the page downloaded.
    // The page's CSP keeps fetch() off blob: URLs, so the Blob is taken where
    // the page makes its URL.
    await ev(`(() => { window.__dl = []; const blobs = new Map(); const make = URL.createObjectURL;
      URL.createObjectURL = (b) => { const u = make.call(URL, b); blobs.set(u, b); return u; };
      const orig = HTMLAnchorElement.prototype.click; HTMLAnchorElement.prototype.click = function () {
      if (!this.download || !blobs.has(this.href)) return orig.call(this);
      const name = this.download; blobs.get(this.href).arrayBuffer().then((b) => { let s = ""; for (const x of new Uint8Array(b)) s += String.fromCharCode(x); window.__dl.push({ name, b64: btoa(s) }); }); }; return true; })()`);
    for (const [fmt, name] of [[".zip", "release-notes.zip"], [".skill.md", "release-notes.skill.md"]]) {
      await press(button("Export", ".skv .skbar"), "Export");
      await press(button(fmt, ".skv .skbar.exp"), "the " + fmt + " choice");
      await until(`${seen(".skv .say")}.some((s) => s.textContent.startsWith("Exported ${name}"))`, "exported " + name);
      await until(`window.__dl.some((d) => d.name === ${J(name)})`, "the download of " + name);
      const d = await ev(`window.__dl.find((d) => d.name === ${J(name)}).b64`);
      fs.writeFileSync(path.join(files, name), Buffer.from(d, "base64"));
    }
    const said = await say(".skv .say.good");
    assert.ok(said.some((s) => s.includes("SKILL.md and 2 linked files (1 script) in one file.")), "export line: " + J(said));
    await shot("export");
    const zip = fs.readFileSync(path.join(files, "release-notes.zip"));
    assert.strictEqual(zip.subarray(0, 2).toString(), "PK", "the zip is a zip");
    const md = fs.readFileSync(path.join(files, "release-notes.skill.md"), "utf8");
    assert.ok(md.includes("Check the dates.") && md.includes('talaria:file path="scripts/check.sh"'), "the .skill.md holds the edit and the files");

    // Share with bob.
    await press(button("Share with a user", ".skv .skbar"), "Share with a user");
    await until(`[...${pane}.querySelectorAll(".skv select option")].some((o) => o.value === "bob")`, "the recipients");
    assert.deepStrictEqual(await text(".skv .say b"), ["This skill contains 1 script"], "the script warning");
    {
      const sends = (await text(".skv .card"))[0];
      assert.ok(sends.startsWith("Sends:"), "the sends card: " + sends);
      assert.strictEqual(sends.split("SKILL.md").length - 1, 1, "SKILL.md is listed once: " + sends);
      assert.deepStrictEqual(await text(".skv .card .filetree li"), ["SKILL.md", "references/format.md", "scripts/check.sh runs commands"], "each file once");
      assert.ok((await text(".skv p.hint")).some((h) => h.includes("script warning")), "the script line for a skill with scripts");
    }
    await fill(`${seen(".skv input[type=text]")}[0]`, "For our Friday releases.");
    await until(`${button("Send to bob")}`, "the Send to bob button");
    await shot("share");
    await press(button("Send to bob"), "Send to bob");
    await until(`${seen(".skv .say")}.some((s) => s.textContent.includes("Sent to bob."))`, "sent");
    await toList();

    // A skill without scripts: no script line in the share dialog, each file once.
    await press(row("Meeting recap"), "the meeting recap row");
    await until(`${seen(".skv .title h2")}.some((h) => h.textContent === "Meeting recap")`, "the meeting recap page");
    await press(button("Share with a user", ".skv .skbar"), "Share with a user");
    await until(`[...${pane}.querySelectorAll(".skv select option")].some((o) => o.value === "bob")`, "the recipients");
    {
      const sends = (await text(".skv .card"))[0];
      assert.strictEqual(sends.split("SKILL.md").length - 1, 1, "SKILL.md is listed once: " + sends);
      assert.deepStrictEqual(await text(".skv .card .filetree li"), ["SKILL.md"], "only SKILL.md");
      assert.deepStrictEqual(await text(".skv .say b"), [], "no script warning");
      assert.ok(!(await text(".skv p.hint")).some((h) => h.includes("script")), "no script line: " + J(await text(".skv p.hint")));
    }
    await press(button("Cancel", ".skv .acts"), "Cancel");
    await until(`${seen(".skv .title h2")}.some((h) => h.textContent === "Meeting recap")`, "back on the meeting recap page");
    await toList();

    // Write a new skill: the checks follow the typing, then Save.
    await press(button("Add a skill", ".acts"), "Add a skill");
    await until(`${seen(".skv .seg button[aria-pressed=true]")}[0].textContent === "Write it"`, "Write it, open first");
    const inv = "---\nname: invoice-check\ndescription: Use when reconciling invoices against orders. Flags mismatches.\n---\n\n# Invoice check\n\n1. Load the invoice and the matching order.\n2. Compare totals, tax and line items.\n";
    await fill(`${seen(".skv textarea")}[0]`, "---\nname: Invoice Check\n---\n");
    await until(`${seen(".skv ul.checks li .no")}.length > 0`, "a failing check while it is wrong");
    assert.ok(await ev(`${button("Save skill")}.disabled`), "Save waits for the checks");
    await fill(`${seen(".skv textarea")}[0]`, inv);
    await checksOK(5);
    assert.deepStrictEqual(await ev(`${seen(".skv .fld input")}.map((i) => i.value)`), ["invoice-check", "Use when reconciling invoices against orders. Flags mismatches."], "name and description follow the text");
    assert.deepStrictEqual(await ev(`${seen(".skv .fld select")}[0] ? [...${seen(".skv .fld select")}[0].options].map((o) => o.textContent) : []`), ["Global (every chat)"], "scope choices");
    await shot("add-write");
    await press(button("Save skill"), "Save skill");
    await until(`${seen(".skv .title h2")}.some((h) => h.textContent === "Invoice check")`, "the new skill's page");
    assert.strictEqual((await meta()).Origin, "Made by the agent");
    assert.ok((await say(".skv .say")).some((s) => s.startsWith("invoice-check is added.")), "added");

    // Delete it, after the confirm.
    await press(`${seen(".skv button.del")}[0]`, "Delete");
    await until(`${seen(".skv .say.bad")}.some((s) => s.textContent.startsWith("Delete Invoice check?"))`, "the confirm");
    await shot("delete");
    await press(`${seen(".skv .say.bad button.danger")}[0]`, "the confirm's Delete");
    await until(`${seen(".tpart > .say")}.some((s) => s.textContent.includes("Invoice check is deleted."))`, "deleted");
    assert.ok(!(await ev(`!!${row("Invoice check")}`)), "the row is gone");

    // Describe it: the agent's draft fills the editor, nothing is saved.
    await press(button("Add a skill", ".acts"), "Add a skill");
    await press(button("Describe it", ".skv .seg"), "Describe it");
    await fill(`${seen(".skv textarea.words")}[0]`, "A skill that sums up my week from my notes.");
    await press(button("Write it for me"), "Write it for me");
    await until(`${seen(".skv .say.warn")}.some((s) => s.textContent.startsWith("Written by the agent. Review before saving."))`, "the draft banner");
    assert.ok((await ev(`${seen(".skv textarea:not(.words)")}[0].value`)).includes("# Weekly summary"), "the draft is in the editor");
    assert.strictEqual(await ev(`${seen(".skv .fld input[type=text]")}[0].value`), "weekly-summary");
    await checksOK(5);
    await shot("add-describe");

    // Find in a registry: the catalog search moved into its own tab.
    await press(button("Find in a registry", ".skv .seg"), "Find in a registry");
    await fill(`${seen(".skv input[type=search]")}[0]`, "weather");
    await press(button("Search", ".skv"), "Search");
    await until(`${seen(".skv .lst > div .tx b")}.length >= 2`, "catalog results");
    assert.deepStrictEqual(await text(".skv .lst > div > button"), ["Check", "Check"], "each result has a Check");
    await shot("add-registry");
    await toList();
  }

  async function recipient() {
    // The pending share above Global.
    await until(`${seen(".skinbox .pend .badge")}.length`, "the pending card");
    assert.strictEqual((await text(".skinbox .pend .badge"))[0], "1 pending");
    assert.ok(await ev(`(() => { const a = ${seen(".skinbox")}[0], g = ${seen(".skgroup")}[0]; return a.compareDocumentPosition(g) & Node.DOCUMENT_POSITION_FOLLOWING; })()`), "the card sits above Global");
    assert.deepStrictEqual(await text(".skinbox .card h4"), ["Release notes from alice"]);
    assert.deepStrictEqual(await text(".skinbox .card .snote"), ["\u201cFor our Friday releases.\u201d"]);
    assert.deepStrictEqual(await text(".skinbox .filetree li"), ["SKILL.md", "references/format.md", "scripts/check.sh runs commands"]);
    await press(button("Read", ".skinbox"), "Read the script");
    await until(`${seen(".skinbox .say li .codeblock code")}.length`, "the script's text");
    await press(button("Preview", ".skinbox"), "Preview");
    await until(`${seen(".skinbox .say")}.some((s) => s.textContent.startsWith("Safety check"))`, "the safety result");
    await shot("inbox");

    // Import each file alice exported, then delete it again.
    for (const name of ["release-notes.zip", "release-notes.skill.md"]) {
      await press(button("Import", ".acts"), "Import");
      await until(`${seen(".skv .drop")}.length`, "the drop zone");
      const b64 = fs.readFileSync(path.join(files, name)).toString("base64");
      await ev(`(() => { const s = atob(${J(b64)}); const u = new Uint8Array(s.length); for (let i = 0; i < s.length; i++) u[i] = s.charCodeAt(i);
        const dt = new DataTransfer(); dt.items.add(new File([u], ${J(name)})); const inp = document.querySelector("#set-tools input[type=file]"); inp.files = dt.files; inp.dispatchEvent(new Event("change")); return true; })()`);
      await until(`${seen(".skv .card h4")}.length`, "the preview of " + name);
      assert.deepStrictEqual(await text(".skv .card h4"), ["release-notes"]);
      const m = await meta();
      assert.strictEqual(m.From, name);
      assert.ok(m.Files.includes("scripts/check.sh"), "files: " + m.Files);
      assert.ok((await say(".skv .say.warn")).some((s) => s.startsWith("This skill contains 1 script")), "the script warning");
      assert.ok((await say(".skv .say")).some((s) => s.startsWith("Safety check")), "the safety result");
      assert.ok((await text(".skv p.hint")).some((h) => h === "It will show as Imported from " + name + "."), "the hint");
      if (name.endsWith(".zip")) await shot("import");
      await press(button("Install", ".skv"), "Install");
      await until(`${seen(".skv .title h2")}.some((h) => h.textContent === "Release notes")`, "the installed skill");
      assert.strictEqual((await meta()).Origin, "Imported from " + name);
      assert.deepStrictEqual(await text(".skv .files > *"), ["SKILL.md", "references", "format.md", "scripts", "check.shscript"], "the files came along");
      assert.ok((await text(".skv .doc .md h2")).includes("Extra steps"), "alice's edit came along");
      await press(`${seen(".skv button.del")}[0]`, "Delete");
      await press(`${seen(".skv .say.bad button.danger")}[0]`, "the confirm's Delete");
      await until(`${seen(".tpart > .say")}.some((s) => s.textContent.includes("Release notes is deleted."))`, "deleted");
    }

    // Accept the share: it installs off, from alice, and the card goes.
    await press(button("Accept and install", ".skinbox"), "Accept and install");
    await until(`${seen(".tpart > .say")}.some((s) => s.textContent.includes("Release notes is installed. It is off until you turn it on."))`, "accepted");
    assert.ok(!(await ev(`${seen(".skinbox")}.length`)), "the card is gone");
    const r = await ev(`(() => { const t = ${row("Release notes")}; return { sub: t.querySelector("span").textContent, on: t.parentElement.querySelector("input.toggle").checked }; })()`);
    assert.ok(r.sub.includes("Imported from alice") && !r.on, "accepted row: " + J(r));
  }

  // A member who is no agent admin: their own agent takes the skill.
  async function member() {
    assert.deepStrictEqual(await text(".skinbox .card h4"), ["Invoice check from alice"]);
    await press(button("Accept and install", ".skinbox"), "Accept and install");
    await until(`${seen(".say")}.some((s) => s.textContent.includes("Invoice check is installed. It is off until you turn it on."))`, "accepted");
    assert.ok(!(await ev(`${seen(".skinbox")}.length`)), "the card is gone");
  }
})().catch((e) => {
  console.error(e && e.stack ? e.stack : e);
  process.exit(1);
});
