"use strict";
// Node test of the rewound groups' read in msgacts.js: GET .../rewound goes
// out once per chat while one is in flight (a chat drawn again, a retry),
// and a read asked for after a rewind, which must see the new group, goes
// out once more when the one in flight is back. usage: node run.js msgacts.js
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");
const { el, document, El } = require("../fakedom.js");

const log = new El("div");
const ids = { log, input: new El("textarea") };
const doc = Object.assign({}, document, { getElementById: (id) => ids[id] || new El("div"), hidden: false, addEventListener: () => {}, querySelector: () => null });
class Quiet { observe() {} disconnect() {} }
const sandbox = { window: {}, document: doc, Date, Math, JSON, Intl, Promise, Array, Set, Map, Object, Number, String, Node: { DOCUMENT_POSITION_PRECEDING: 2 },
  setTimeout, clearTimeout, requestAnimationFrame: (fn) => fn(), matchMedia: () => ({ matches: false }), MutationObserver: Quiet,
  localStorage: { getItem: () => null, setItem: () => {} }, location: { hash: "" }, navigator: {}, CSS: { escape: (s) => s } };
sandbox.window = sandbox;
sandbox.HubIcons = { icon: () => el("svg"), button: () => el("button") };
sandbox.HubOrigin = { classify: () => ({ show: "user", text: "" }), line: () => "" };
sandbox.HubTimes = { clock: () => "" };
vm.createContext(sandbox);
vm.runInContext(fs.readFileSync(process.argv[2], "utf8"), sandbox);

const reads = [];
const waiting = [];
const api = (method, path) => {
  reads.push(path);
  return new Promise((res) => waiting.push(() => res({ groups: [] })));
};
const mk = () => ({ base: "/api/sessions/pc/s1", backend: "pc", session: "s1" });
let chat = mk();
const acts = sandbox.HubMsgActions({ api, el, chat: () => chat, running: () => false, stop: async () => {}, reopen() {}, toast() {}, banner() {}, open() {}, stays: () => ({}) });
const flush = () => new Promise((r) => setImmediate(r));

(async () => {
  for (const user of [false, true]) {
    const requests = [];
    const b = el("div", user ? "msg user" : "msg assistant md");
    b.raw = "fork here";
    b.dataset.row = "106795";
    let buttons;
    b.after = (x) => { buttons = x; };
    const query = log.querySelectorAll;
    log.querySelectorAll = (sel) => sel.startsWith(":scope > .msg.") ? [b] : [];
    sandbox.HubIcons.button = (name) => Object.assign(el("button"), { name });
    const fork = sandbox.HubMsgActions({ el, chat: mk, running: () => false, toast() {}, open() {},
      banner(msg) { throw new Error(msg); }, api: async (method, path, body) => {
        if (path.endsWith("/rewound")) return { groups: [] };
        requests.push([method, path, body]);
        if (method === "GET") return { rows: [{ role: "assistant", text: b.raw, row_id: 106795 }] };
        return { backend_id: "pc", session_id: "new" };
      } });
    fork.decorate();
    await flush();
    const btn = Array.from(buttons.children).find((x) => x.name === "branch");
    await btn.hubAct(btn);
    assert.deepStrictEqual(JSON.parse(JSON.stringify(requests[0])), ["POST", mk().base + "/branch",
      user ? { before_row_id: 106795 } : { row_id: 106795 }]);
    if (user) assert.strictEqual(requests[1][2].text, "fork here");
    if (!user) {
      delete b.dataset.row;
      requests.length = 0;
      await btn.hubAct(btn);
      assert.strictEqual(requests[0][1], mk().base + "/earlier?before=0");
      assert.strictEqual(requests[1][2].row_id, 106795);
    }
    log.querySelectorAll = query;
  }
  // Drawn for a chat, then for a second object of the same chat while the
  // first read is out: one read.
  acts.decorate();
  chat = mk();
  acts.decorate();
  await flush();
  assert.deepStrictEqual(reads, ["/api/sessions/pc/s1/rewound"], "one read while one is in flight");
  // The answer comes; the current chat takes it, no second read.
  waiting.shift()();
  await flush();
  assert.strictEqual(reads.length, 1);
  // Another chat is its own read.
  chat = { base: "/api/sessions/pc/s2", backend: "pc", session: "s2" };
  acts.decorate();
  await flush();
  assert.strictEqual(reads.length, 2);
  waiting.shift()();
  await flush();
  // A read that must see a rewind, asked for while one is out, goes out
  // once more when that one is back, however often it is asked.
  chat = mk();
  acts.decorate();
  await flush();
  const before = reads.length;
  acts.reload(chat);
  acts.reload(chat);
  await flush();
  assert.strictEqual(reads.length, before, "the read in flight is not repeated");
  waiting.shift()();
  await flush();
  assert.strictEqual(reads.length, before + 1, "one fresh read after it");
  waiting.shift()();
  await flush();
})().then(() => process.exit(0), (e) => { console.error(e); process.exit(1); });
