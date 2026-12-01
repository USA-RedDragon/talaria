"use strict";
// Checks leftovers.js: sizes, ages, who made an item ("by:" shows a task
// name, never an ID), which items the end-of-task card asks about, and the
// card's choices, confirm and apply.
// usage: node run.js leftovers.js fakedom.js
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");
const { el, El, document } = require(require("path").resolve(process.argv[3]));

const window = { HubIcons: { icon: () => el("svg", "ico") } };
const doc = Object.assign({}, document, { getElementById: () => null });
vm.runInNewContext(fs.readFileSync(process.argv[2], "utf8"), { window, document: doc, Map, Set, Array, Object, String, Number, Math, Date, Promise, encodeURIComponent });
const L = window.HubLeftovers;
const calls = [];
L.setup({ el, api: async (method, path, body) => {
  calls.push([method, path, body]);
  if (path.endsWith("/keep")) return { kept: body.paths };
  return { deleted: true };
}, enabled: () => true });

assert.strictEqual(L.size(0), "0 B");
assert.strictEqual(L.size(4096), "4 KB");
assert.strictEqual(L.size(18 * 1048576), "18 MB");
assert.strictEqual(L.size(1288 * 1048576), "1.3 GB");
const now = 1700000000 * 1000;
assert.strictEqual(L.age(1700000000 - 40 * 60, now), "40 min ago");
assert.strictEqual(L.age(1700000000 - 3 * 3600, now), "3 h ago");
assert.strictEqual(L.age(1700000000 - 9 * 86400, now), "9 d ago");
assert.strictEqual(L.age(0, now), "");

const long = "Build file tracking and the end-of-task card for agent leftovers";
assert.strictEqual(L.byLabel({ by: "sa-0-32c7822c", by_name: long }), "Build file tracking and the…");
assert.strictEqual(L.byLabel({ by: "sa-0-32c7822c", by_name: "Fix the build" }), "Fix the build");
assert.strictEqual(L.byLabel({ by: "sa-0-32c7822c", by_name: "" }), "");
assert.strictEqual(L.byLabel({ by: "root", by_name: "" }), "");
assert.strictEqual(L.byLabel({ by: "sa-1-9be41d07", by_name: "sa-1-9be41d07" }), "");
assert.strictEqual(L.byLabel({ by: "x", by_name: "20261112_103549_47fb42" }), "");

const item = (path, o) => Object.assign({ backend_id: "pc", chat: "root", session_id: "s1", chat_title: "Build", path, dir: false, size: 1048576,
  time: Date.now() / 1000 - 3600, by: "root", by_name: "", tool: "write_file", command: "", decision: { action: "hand_over", reason: "Needed later." },
  user: null, machine: "desktop" }, o);
const items = [
  item("/w/worktree", { size: 1288 * 1048576, by: "sa-0-32c7822c", by_name: long, tool: "terminal", command: "git worktree add /w/worktree" }),
  item("/w/out.bin", { decision: { action: "hand_over", reason: "Looks like a test output." } }),
  item("/w/scratch", { by: "sa-1-9be41d07", by_name: "" }),
  item("/w/kept", { user: "keep" }),
  item("/w/nodecision", { decision: null }),
  item("/w/agentkept", { decision: { action: "keep", reason: "The build the user asked for." } }),
];
assert.deepStrictEqual(L.forChat(items).map((x) => x.path), ["/w/worktree", "/w/out.bin", "/w/scratch"]);
assert.deepStrictEqual(L.forSubagent(items, "sa-0-32c7822c").map((x) => x.path), ["/w/worktree"]);
assert.deepStrictEqual(L.forSubagent(items, ""), []);

// all the text and attributes of a node and its children
function strings(n) {
  if (!(n instanceof El)) return [n.textContent];
  const out = [n.textContent, ...Object.values(n.attrs), n.title || ""];
  for (const c of n.children) out.push(...strings(c));
  return out;
}
const buttons = (n, label) => n.querySelectorAll("button").filter((b) => b.textContent === label);
const flush = () => new Promise((r) => setTimeout(r, 0));

(async () => {
  const card = L.card(L.forChat(items), { el });
  const box = card.node;
  const text = box.textContent;
  assert.ok(text.includes("3 things this task created still exist"), text);
  assert.ok(text.includes("by: Build file tracking and the…"), text);
  assert.ok(text.includes("with git worktree add /w/worktree"), text);
  assert.ok(text.includes("Handed to you: looks like a test output."), text);
  assert.ok(text.includes("Handed to you: needed later."), text);
  assert.ok(!/could not decide/i.test(text) && !text.includes("agentkept"), text);
  for (const s of strings(box)) assert.ok(!/\bsa-\d/.test(s) && !s.includes("root"), "an ID shows: " + s);
  const rows = box.querySelectorAll(".lo-it");
  assert.strictEqual(rows.length, 3);
  assert.strictEqual(rows.filter((r) => r.textContent.includes("by:")).length, 1, "only a subagent with a task name has by:");
  // Nothing is selected: every button acts. No Apply.
  assert.strictEqual(buttons(box, "Apply").length, 0);
  assert.ok(!box.querySelectorAll("button").some((x) => x.getAttribute("aria-pressed")));

  // Keep on one row keeps it at once.
  buttons(rows[2], "Keep")[0].onclick();
  await flush(); await flush();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(calls)), [["POST", "/api/leftovers/pc/keep", { chat: "root", paths: ["/w/scratch"] }]]);
  assert.strictEqual(box.querySelectorAll(".lo-it").length, 2);

  // Delete on a row asks first, Cancel deletes nothing, Delete deletes it.
  buttons(box.querySelectorAll(".lo-it")[1], "Delete")[0].onclick();
  assert.ok(box.textContent.includes("Delete 1 item (1 MB) from disk?"), box.textContent);
  buttons(box.querySelector(".lo-confirm"), "Cancel")[0].onclick();
  assert.strictEqual(calls.length, 1);
  buttons(box.querySelectorAll(".lo-it")[1], "Delete")[0].onclick();
  buttons(box.querySelector(".lo-confirm"), "Delete")[0].onclick();
  await flush(); await flush();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(calls[1])), ["POST", "/api/leftovers/pc/delete", { chat: "root", path: "/w/out.bin" }]);
  assert.strictEqual(box.querySelectorAll(".lo-it").length, 1);

  // Keep all keeps the rest at once; the card settles.
  const two = L.card([item("/w/a"), item("/w/b")], { el }).node;
  buttons(two, "Keep all")[0].onclick();
  await flush(); await flush();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(calls[2])), ["POST", "/api/leftovers/pc/keep", { chat: "root", paths: ["/w/a", "/w/b"] }]);
  assert.strictEqual(two.textContent, "Leftovers: kept 2.");
  // Delete all asks first, then deletes everything.
  const three = L.card([item("/w/c"), item("/w/d")], { el }).node;
  buttons(three, "Delete all")[0].onclick();
  assert.ok(three.textContent.includes("Delete 2 items (2 MB) from disk?"), three.textContent);
  assert.strictEqual(calls.length, 3);
  buttons(three.querySelector(".lo-confirm"), "Delete")[0].onclick();
  await flush(); await flush(); await flush();
  assert.deepStrictEqual(JSON.parse(JSON.stringify(calls.slice(3).map((c) => c[2].path))), ["/w/c", "/w/d"]);
  assert.strictEqual(three.textContent, "Leftovers: deleted 2 (2 MB).");
  // Applied items are no longer asked about.
  assert.deepStrictEqual(JSON.parse(JSON.stringify(L.forChat(items).map((x) => x.path))), ["/w/worktree"]);
  console.log("ok");
})().catch((e) => { console.error(e); process.exit(1); });
