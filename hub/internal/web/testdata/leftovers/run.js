"use strict";
// Checks leftovers.js: sizes, ages, and who made an item ("by:" shows a task
// name, never an ID). There is no card for a chat.
// usage: node run.js leftovers.js fakedom.js
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");
const { el, El, document } = require(require("path").resolve(process.argv[3]));

const window = { HubIcons: { icon: () => el("svg", "ico") } };
const doc = Object.assign({}, document, { getElementById: () => null });
vm.runInNewContext(fs.readFileSync(process.argv[2], "utf8"), { window, document: doc, Map, Set, Array, Object, String, Number, Math, Date, Promise, encodeURIComponent });
const L = window.HubLeftovers;
L.setup({ el, api: async () => ({}), enabled: () => true });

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

assert.strictEqual(L.card, undefined, "a chat never shows a leftovers card");
assert.strictEqual(L.check, undefined, "a chat never reads leftovers");
console.log("ok");
