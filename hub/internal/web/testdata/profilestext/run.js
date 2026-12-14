"use strict";
// Runs profiles.js's pure helpers: the text the main model reads, a
// profile's summary line, the Subagents choice words.
// node run.js profiles.js
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");
const sandbox = { window: {}, Object, Math, Array, Map, Set, String, Number };
vm.createContext(sandbox);
vm.runInContext(fs.readFileSync(process.argv[2], "utf8"), sandbox);
const P = sandbox.window.HubProfiles;
const R = [
  { name: "haiku", title: "Haiku 5.5", description: "Cheap.", auto: true },
  { name: "kimi", title: "Kimi K3", description: "Open.", auto: false },
  { name: "opus", title: "Opus 5.5", description: "Hard.", auto: true },
];
const all = R.map((r) => r.name);

// Routes Auto may pick are the note; every route is in the list, the others pin-only.
let t = P.readText(R, all, [null], null);
assert.ok(t.startsWith("Message note:\n[Subagents in this chat (this replaces any earlier subagent note): auto. Pick each subagent's `option` from the routes Auto may pick:\n- haiku: Cheap.\n- opus: Hard.]\n\n"), t);
assert.ok(t.includes("\nkimi: Open. Only when the user pins this chat's subagents to it."), t);
assert.ok(t.endsWith("\nopus: Hard."), t);
assert.ok(!t.includes("guidance"), "no free-text guidance any more");

// A profile's own wording and Auto switch win over the shared ones.
t = P.readText(R, ["kimi", "haiku"], [{ haiku: "Bulk reading only." }], { kimi: true, haiku: false });
assert.ok(t.includes("routes Auto may pick:\n- kimi: Open.]"), t);
assert.ok(t.includes("\nhaiku: Bulk reading only. Only when the user pins"), t);
assert.ok(t.indexOf("\nkimi:") < t.indexOf("\nhaiku:"), "the profile's order");

// One route's line on Edit route.
assert.strictEqual(P.routeLine(R[1]), "kimi: Open. Only when the user pins this chat's subagents to it.");
assert.strictEqual(P.routeLine(R[0]), "haiku: Cheap.");

// The Subagents choice in words.
assert.strictEqual(P.subLabel("auto"), "Auto");
assert.strictEqual(P.subLabel("none"), "No subagents");
assert.strictEqual(P.subLabel("help-opus"), "opus when stuck");
assert.strictEqual(P.subLabel("kimi"), "every subagent on kimi");

// The card's summary line.
const names = (v) => v.model;
const q = { provider: "custom", model: "Qwen" };
assert.strictEqual(P.cardText({ settings: { main: { provider: "d", model: "Kimi K3" }, auxiliary: { title_generation: q, compression: q, goal_judge: q, approval: q }, subagents: "kimi", subagent_routes: ["haiku", "kimi"] } }, R, names),
  "Main model Kimi K3. All helpers on Qwen. Subagents: every subagent on kimi; routes haiku, kimi.");
const h = { provider: "c", model: "Haiku" };
assert.strictEqual(P.cardText({ settings: { auxiliary: { title_generation: h, compression: h, goal_judge: q, approval: q } } }, R, names),
  "Helpers: Haiku for titles and summaries, Qwen for checks and risky-action review. Subagents: Auto, all routes.");

// Standing-rule extraction is a subagent route, not a helper model.
assert.strictEqual(P.cardText({ settings: { rule_extractor_routes: ["kimi"] } }, R, names),
  "Standing rules extracted on Kimi K3. Subagents: Auto, all routes.");
assert.strictEqual(P.cardText({ settings: { rule_extractor_routes: ["gone"] } }, R, names),
  "Standing rules extracted on gone. Subagents: Auto, all routes.");
assert.strictEqual(P.cardText({ settings: { auxiliary: { rule_extraction: q } } }, R, names),
  "Subagents: Auto, all routes.", "the old auxiliary key is ignored");
