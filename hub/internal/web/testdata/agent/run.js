"use strict";
// Runs agent.js's pure helpers: node run.js agent.js
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const sandbox = { window: {}, Object, Math, Date, Number, String, Array, Promise };
vm.createContext(sandbox);
vm.runInContext(fs.readFileSync(process.argv[2], "utf8"), sandbox);
const A = sandbox.window.HubAgent;
const eq = (a, b, msg) => assert.deepStrictEqual(JSON.parse(JSON.stringify(a)), b, msg);

// The health check's report (the agent's doctor output).
eq(A.doctorSummary(["Checking...", "✓ config ok", "✓ model reachable", "⚠ data folder 91% full", "✗ model unreachable"]),
  { passed: 2, look: ["data folder 91% full", "model unreachable"], optional: 0 });
eq(A.doctorSummary([]), { passed: 0, look: [], optional: 0 });
// Providers and tools nobody set up are not problems: they are counted, not listed.
eq(A.doctorSummary([
  "✓ Python 3.14.9", "⚠ Nous Portal auth (not logged in)", "⚠ OpenAI Codex auth (not logged in)", "→ No Codex credentials stored.",
  "⚠ MiniMax OAuth (not logged in)", "⚠ xAI OAuth (not logged in)", "⚠ OpenRouter API (not configured)", "⚠ discord (missing DISCORD_BOT_TOKEN)",
  "⚠ vision (system dependency not met)", "⚠ image_gen (image generation unavailable — check the provider selection)",
  "⚠ Skills Hub directory not initialized (run: hermes skills list)", "⚠ No GITHUB_TOKEN (60 req/hr rate limit)", "✗ /opt/data/.env file missing",
  "⚠ config.yaml not found (using defaults)", "⚠ No API key found in ~/./.env",
]), { passed: 1, look: [], optional: 13 });
// A real failure or warning stays, and says nothing of the agent's maker or its commands.
eq(A.doctorSummary(["⚠ Nous Portal auth (not logged in)", "✗ /opt/data/state.db is corrupt (run: hermes doctor --fix)", "⚠ Hermes gateway is slow"]),
  { passed: 0, look: ["/opt/data/state.db is corrupt", "the agent gateway is slow"], optional: 1 });
assert.strictEqual(A.optionalText(1), "1 optional item is not set up. That is fine unless you want them.");
assert.ok(A.optionalText(12).startsWith("12 optional items are not set up"));
const report = A.reportText(["", "┌────┐", "│ 🩺 Hermes Doctor │", "└────┘", "", "◆ Python", "  ✓ Python 3.14.9", "", "◆ Auth Providers",
  "  ⚠ Nous Portal auth (not logged in)", "  ⚠ OpenAI Codex auth (not logged in)", "    → No Codex credentials stored. Run `hermes auth add`", "◆ Files",
  "  ✗ /opt/data/state.db is corrupt", "    → Run 'hermes doctor --fix' to repair", "  ⚠ config.yaml not found (using defaults)", "", "──────────────────",
  "  Found 2 issue(s) to address:", "  1. Run 'hermes setup'"]);
assert.strictEqual(report, "◆ Python\n  ✓ Python 3.14.9\n\n◆ Files\n  ✗ /opt/data/state.db is corrupt");
assert.ok(!/hermes|nous/i.test(report), "no commands or product names");

// Log line colors.
assert.strictEqual(A.logTone("2026-11-13 10:44:30 WARNING provider slow"), "w");
assert.strictEqual(A.logTone("2026-11-13 10:44:30 ERROR boom"), "e");
assert.strictEqual(A.logTone("2026-11-13 10:44:30 INFO fine"), "");

// The banner: admins only.
const st = { current: "0.26.70", latest: { version: "0.27.0" } };
assert.strictEqual(A.bannerText({ admin: true }, st), "Talaria 0.27.0 is out. This server runs 0.26.70.");
assert.strictEqual(A.bannerText({ admin: false }, st), "", "members never see it");
assert.strictEqual(A.bannerText({ admin: true }, { current: "0.27.0" }), "", "nothing behind");
assert.strictEqual(A.bannerText({ admin: true }, { current: "0.27.0", computers: [{ name: "laptop", version: "0.25.2", latest: "0.27.3" }] }),
  "laptop runs talaria 0.25.2, and 0.27.3 is out.");
assert.ok(A.bannerText({ admin: true }, { current: "0.27.0", agent: [{ backend: "Talaria", running: "0.23.1", latest: "0.24.0-p1" }] }).startsWith("A new agent release is out (0.24.0-p1)"));

// Update steps per install type.
assert.ok(A.updateSteps("compose")[1].includes("docker compose up -d --wait"));
assert.ok(A.updateSteps("helm")[1].startsWith("helm upgrade"));
assert.ok(A.updateSteps("unraid")[0].includes("Apply Update"));
assert.strictEqual(A.updateSteps("other")[1], "");

// When a change reaches chats.
assert.strictEqual(A.liveLine("Web search", false, true), "Web search is off. Open chats use it from their next message.");
assert.strictEqual(A.liveLine("Web search", true, false), "Web search is on. New chats use it.");

// Time zones: the browser's first, UTC kept.
eq(A.zones("America/Chicago", ["Europe/Berlin", "America/Chicago"]), ["America/Chicago", "UTC", "Europe/Berlin"]);
eq(A.zones("", []), ["UTC"]);

// Skills: on first, filter by name or description.
eq(A.splitSkills([{ name: "b", enabled: false }, { name: "a", enabled: false }, { name: "z", enabled: true, description: "pdf files" }]).map((s) => s.name), ["z", "a", "b"]);
eq(A.splitSkills([{ name: "b", enabled: false }, { name: "z", enabled: true, description: "pdf files" }], "PDF").map((s) => s.name), ["z"]);

assert.strictEqual(A.modeLabel("smart", true), "Approve when risky");
assert.strictEqual(A.modeLabel("manual"), "Approve every time");
console.log("ok");

// Ids in a line to look at show as words.
eq(A.doctorSummary(["⚠ image_gen provider failed"]).look, ["image gen provider failed"]);

// The summary slider: a saved value outside the steps is shown at the nearest step (display only).
assert.strictEqual(A.snapPercent(0.5), 50);
assert.strictEqual(A.snapPercent(0.85), 85);
assert.strictEqual(A.snapPercent(0.4), 40);
assert.strictEqual(A.snapPercent(0.33), 35);
assert.strictEqual(A.snapPercent(0.1), 30);
assert.strictEqual(A.snapPercent(0.99), 90);
assert.strictEqual(A.snapPercent(undefined), 50);
assert.strictEqual(A.snapPercent("x"), 50);
// A small window summarizes at 75% at the earliest: say so only below that, and only when the window is known.
assert.strictEqual(A.floorLine({ model: "gpt-x", effective_context_length: 128000 }, 50), "With gpt-x, summarizing starts at 75% at the earliest.");
assert.strictEqual(A.floorLine({ model: "gpt-x", effective_context_length: 128000 }, 75), "");
assert.strictEqual(A.floorLine({ model: "gpt-x", effective_context_length: 128000 }, 90), "");
assert.strictEqual(A.floorLine({ model: "big", effective_context_length: 1000000 }, 30), "");
assert.strictEqual(A.floorLine({ model: "big", effective_context_length: 512000 }, 30), "");
assert.strictEqual(A.floorLine({ model: "x", effective_context_length: 0 }, 30), "");
assert.strictEqual(A.floorLine(null, 30), "");

// ---- Skills: the skill page, the editor, import and share ----
// Where a skill came from, in words; an imported one names its file or sender.
assert.strictEqual(A.originText({ provenance: "agent" }), "Made by the agent");
assert.strictEqual(A.originText({ provenance: "bundled" }), "Came with Talaria");
assert.strictEqual(A.originText({ provenance: "hub" }), "Added from the catalog");
assert.strictEqual(A.originText({ provenance: "external" }), "From a shared folder");
assert.strictEqual(A.originText({ provenance: "imported", source: "maya", source_kind: "user" }), "Imported from maya");
assert.strictEqual(A.originText({ provenance: "imported", source: "standup-digest.skill.zip", source_kind: "file" }), "Imported from standup-digest.skill.zip");
assert.strictEqual(A.originText({ provenance: "imported" }), "Imported");
assert.strictEqual(A.originText({ provenance: "" }), "", "no origin given: no words invented");
assert.strictEqual(A.originText({}), "");

// Last changed: local day, month, year and time; nothing when the API gave none.
assert.strictEqual(A.changedText(new Date(2026, 11, 2, 14, 7).toISOString()), "2 Dec 2026, 14:07");
assert.strictEqual(A.changedText(new Date(2026, 0, 9, 8, 5).toISOString()), "9 Jan 2026, 08:05");
assert.strictEqual(A.changedText(""), "");
assert.strictEqual(A.changedText(undefined), "");
assert.strictEqual(A.changedText("not a date"), "");

// Last changed in plain words, from a clock the caller gives.
const at = (y, mo, d, h = 12, mi = 0, sec = 0) => new Date(y, mo, d, h, mi, sec).toISOString();
const now = new Date(2026, 11, 3, 12, 0);
assert.strictEqual(A.changedAgo(at(2026, 11, 3, 11, 59, 40), now), "changed just now");
assert.strictEqual(A.changedAgo(at(2026, 11, 3, 11, 59), now), "changed 1 minute ago");
assert.strictEqual(A.changedAgo(at(2026, 11, 3, 11, 15), now), "changed 45 minutes ago");
assert.strictEqual(A.changedAgo(at(2026, 11, 3, 11, 0), now), "changed 1 hour ago");
assert.strictEqual(A.changedAgo(at(2026, 11, 3, 3, 0), now), "changed 9 hours ago");
assert.strictEqual(A.changedAgo(at(2026, 11, 2, 12, 0), now), "changed yesterday");
assert.strictEqual(A.changedAgo(at(2026, 10, 30, 12, 0), now), "changed 3 days ago");
assert.strictEqual(A.changedAgo(at(2026, 10, 19, 12, 0), now), "changed 2 weeks ago");
assert.strictEqual(A.changedAgo(at(2026, 9, 3, 12, 0), now), "changed 2 months ago");
assert.strictEqual(A.changedAgo(at(2025, 11, 3, 12, 0), now), "changed on 3 Dec 2025");
assert.strictEqual(A.changedAgo(at(2026, 11, 4, 12, 0), now), "changed just now", "a clock a little behind: not the future");
assert.strictEqual(A.changedAgo("", now), "");
assert.strictEqual(A.changedAgo(undefined, now), "");
assert.strictEqual(A.changedAgo("not a date", now), "");

// Used: the count of uses, or nothing when the API gave none.
assert.strictEqual(A.usedText(14), "14 times");
assert.strictEqual(A.usedText(1), "Once");
assert.strictEqual(A.usedText(0), "Not yet");
assert.strictEqual(A.usedText(undefined), "");
assert.strictEqual(A.usedText(null), "");

// Scope in words.
assert.strictEqual(A.scopeText("global"), "Global (every chat)");
assert.strictEqual(A.scopeText("project", "acme/demo"), "Project: acme/demo");
assert.strictEqual(A.scopeText(""), "Global (every chat)");

// Linked files grouped by folder, in folder order, with the script flag kept.
eq(A.groupFiles([{ path: "templates/notes.md", size: 1, script: false }, { path: "references/format.md", size: 2, script: false },
  { path: "scripts/collect.sh", size: 3, script: true }, { path: "README.txt", size: 4, script: false }, { path: "references/a/deep.md", size: 5 }]), [
  { folder: "", files: [{ path: "README.txt", name: "README.txt", script: false }] },
  { folder: "references", files: [{ path: "references/a/deep.md", name: "a/deep.md", script: false }, { path: "references/format.md", name: "format.md", script: false }] },
  { folder: "scripts", files: [{ path: "scripts/collect.sh", name: "collect.sh", script: true }] },
  { folder: "templates", files: [{ path: "templates/notes.md", name: "notes.md", script: false }] },
]);
eq(A.groupFiles([]), []);
eq(A.groupFiles(undefined), []);

// Front matter: read the name and description, split the body off.
const SK = "---\nname: release-notes\ndescription: \"Use when drafting notes: groups changes.\"\n---\n\n# Release notes\n";
eq(A.readFrontMatter(SK), { found: true, name: "release-notes", description: "Use when drafting notes: groups changes.",
  fm: "name: release-notes\ndescription: \"Use when drafting notes: groups changes.\"", body: "\n# Release notes\n" });
eq(A.readFrontMatter("# No front matter\n"), { found: false, name: "", description: "", fm: "", body: "# No front matter\n" });
eq(A.readFrontMatter("---\nname: x\n"), { found: false, name: "", description: "", fm: "", body: "---\nname: x\n" }, "an unclosed block is body");
eq(A.readFrontMatter("---\r\nname: x\r\ndescription: 'quoted'\r\n---\r\nbody").name, "x");
eq(A.readFrontMatter("---\r\nname: x\r\ndescription: 'quoted'\r\n---\r\nbody").description, "quoted");

// The editor's Name and Description fields write into the front matter, and keep the rest.
assert.strictEqual(A.setFrontMatter(SK, { name: "notes" }),
  "---\nname: notes\ndescription: \"Use when drafting notes: groups changes.\"\n---\n\n# Release notes\n");
assert.strictEqual(A.setFrontMatter("---\nname: a\nversion: 2\n---\nBody", { description: "Says: hi" }),
  "---\nname: a\nversion: 2\ndescription: \"Says: hi\"\n---\nBody", "a missing key is added, a colon is quoted");
assert.strictEqual(A.setFrontMatter("Body only", { name: "a", description: "Plain words" }),
  "---\nname: a\ndescription: Plain words\n---\n\nBody only", "no front matter: one is made");
assert.strictEqual(A.setFrontMatter("", { name: "a" }), "---\nname: a\n---\n");
eq(A.readFrontMatter(A.setFrontMatter(SK, { description: "He said \"go\": now" })).description, "He said \"go\": now", "round trip");

// The validate checks, as list rows.
eq(A.checkRows([{ id: "frontmatter", status: "ok", message: "Front matter found" }, { id: "name", status: "error", message: "Name is taken" },
  { id: "size", status: "warn", message: "Close to the limit" }, { id: "x", status: "odd", message: "?" }]), [
  { cls: "ok", mark: "\u2713", text: "Front matter found" }, { cls: "no", mark: "\u2715", text: "Name is taken" },
  { cls: "wn", mark: "!", text: "Close to the limit" }, { cls: "wn", mark: "!", text: "?" }]);
eq(A.checkRows(undefined), []);

// What an export holds.
assert.strictEqual(A.exportLine([{ path: "references/format.md" }, { path: "scripts/collect.sh", script: true }, { path: "templates/notes.md" }]),
  "SKILL.md and 3 linked files (1 script) in one file.");
assert.strictEqual(A.exportLine([{ path: "a.md" }]), "SKILL.md and 1 linked file in one file.");
assert.strictEqual(A.exportLine([{ path: "scripts/a.sh", script: true }, { path: "scripts/b.py", script: true }]), "SKILL.md and 2 linked files (2 scripts) in one file.");
assert.strictEqual(A.exportLine([]), "SKILL.md only, no linked files.");

// The file name of a download.
assert.strictEqual(A.dispositionName("attachment; filename=\"release-notes.zip\""), "release-notes.zip");
assert.strictEqual(A.dispositionName("attachment; filename=release-notes.skill.md"), "release-notes.skill.md");
assert.strictEqual(A.dispositionName("attachment; filename*=UTF-8''r%C3%A9sum%C3%A9.zip; filename=\"x.zip\""), "r\u00e9sum\u00e9.zip");
assert.strictEqual(A.dispositionName(""), "");
assert.strictEqual(A.dispositionName(null), "");

// Scripts in a skill: the warning's title.
assert.strictEqual(A.scriptTitle(1), "This skill contains 1 script");
assert.strictEqual(A.scriptTitle(3), "This skill contains 3 scripts");

// The safety scan's result as one line to show.
eq(A.safetyNote({ policy: "allow", findings: [] }, 1), { tone: "good", title: "Safety check: no findings",
  text: "Same scan as a catalog skill. Result: allowed, with the script flagged." });
eq(A.safetyNote({ policy: "allow", findings: [] }, 0), { tone: "good", title: "Safety check: no findings", text: "Same scan as a catalog skill. Result: allowed." });
eq(A.safetyNote({ policy: "allow", findings: [] }, 2).text, "Same scan as a catalog skill. Result: allowed, with the scripts flagged.");
eq(A.safetyNote({ policy: "ask", policy_reason: "Runs curl", summary: "1 medium finding", findings: [{ severity: "medium" }] }, 0),
  { tone: "warn", title: "Safety check: look at this before installing", text: "1 medium finding. Runs curl" });
eq(A.safetyNote({ policy: "allow", summary: "2 low findings", findings: [{ severity: "low" }, { severity: "low" }] }, 0),
  { tone: "good", title: "Safety check: 2 findings", text: "2 low findings. Result: allowed." });
eq(A.safetyNote({ policy: "block", policy_reason: "Sends your keys away" }, 0),
  { tone: "bad", title: "Not installable: the check found a problem", text: "Sends your keys away" });
// A count of one reads in the singular wherever the scan's words are shown.
eq(A.safetyNote({ policy: "ask", policy_reason: "1 scripts to read before you install.", summary: "1 scripts to read before you install.", findings: [{}] }, 1).text, "1 script to read before you install. 1 script to read before you install");
eq(A.safetyNote({ policy: "allow", summary: "1 scripts to read before you install.", findings: [{}] }, 1).text, "1 script to read before you install. Result: allowed.");
eq(A.safetyNote({ policy: "allow", summary: "2 scripts to read before you install.", findings: [{}, {}] }, 2).text, "2 scripts to read before you install. Result: allowed.");
eq(A.safetyNote({ policy: "allow", summary: "11 scripts and 21 files", findings: [{}] }, 1).text, "11 scripts and 21 files. Result: allowed.");
eq(A.safetyNote({ policy: "block", summary: "1 findings" }, 0).text, "1 finding");
eq(A.safetyNote(undefined, 0), { tone: "warn", title: "No safety result", text: "The check gave no answer. Do not install it." });
// The file API's lang as a highlighter language; unknown stays plain.
assert.strictEqual(A.codeLang("sh"), "bash");
assert.strictEqual(A.codeLang("bash"), "bash");
assert.strictEqual(A.codeLang("py"), "python");
assert.strictEqual(A.codeLang("js"), "javascript");
assert.strictEqual(A.codeLang("ts"), "typescript");
assert.strictEqual(A.codeLang("toml"), "ini");
assert.strictEqual(A.codeLang("yaml"), "yaml");
assert.strictEqual(A.codeLang("json"), "json");
assert.strictEqual(A.codeLang("txt"), "");
assert.strictEqual(A.codeLang(""), "");
// A Markdown file is shown rendered, by its lang or its name.
assert.strictEqual(A.isMarkdown("md", "references/x.md"), true);
assert.strictEqual(A.isMarkdown("", "SKILL.md"), true);
assert.strictEqual(A.isMarkdown("sh", "scripts/a.sh"), false);
console.log("skills ok");
