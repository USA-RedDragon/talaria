"use strict";
// The page chat header's Passkeys button (pagechat.js), against the fake DOM:
// a key button between + and the side-panel button, the Passkeys header with
// an x that replaces it, and the messages to the extension page that draws
// the list (the extension page owns the passkey data; the hub never sees it).
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");
const path = require("path");

const [script, icons, fake] = process.argv.slice(2);
const { El } = require(path.resolve(fake));

const byId = {};
const node = (id, tag, cls) => { const n = new El(tag || "div"); n.className = cls || ""; byId[id] = n; return n; };
const main = new El("section"); main.className = "main";
const log = node("log"), title = node("title", "span"), input = node("input", "textarea"), send = node("send", "button"),
  info = node("info", "details"), composer = node("composer", "form");
title.textContent = "New chat";
const row = new El("div"); row.className = "composer-row";
composer.append(row);
main.append(log, composer);

const qsa = El.prototype.querySelectorAll;
El.prototype.querySelectorAll = function (sel) { return sel.split(",").flatMap((x) => qsa.call(this, x.trim())); };
El.prototype.focus = function () {};
El.prototype.before = function (n) { this.parentNode.insertBefore(n, this); };
const root = new El("html");
root.classList.contains = (c) => root.className.split(/\s+/).includes(c);
const listeners = {};
const parent = {};
const sandbox = {
  window: { parent }, ResizeObserver: class { observe() {} }, MutationObserver: class { observe() {} },
  localStorage: { getItem: () => null, setItem() {} },
  document: {
    documentElement: root, createElement: (t) => new El(t), createElementNS: (ns, t) => new El(t),
    getElementById: (id) => byId[id], querySelector: (s) => (s === ".main" ? main : null),
    addEventListener(t, fn) { (listeners[t] = listeners[t] || []).push(fn); },
  },
  addEventListener(t, fn) { (listeners["w" + t] = listeners["w" + t] || []).push(fn); },
};
sandbox.window.document = sandbox.document;
sandbox.window.addEventListener = sandbox.addEventListener;
root.className = "pagechat";
vm.runInNewContext(fs.readFileSync(icons, "utf8"), sandbox);
vm.runInNewContext(fs.readFileSync(script, "utf8"), sandbox);

const el = (tag, cls, text) => { const n = new El(tag); if (cls) n.className = cls; if (text) n.append(text); return n; };
const page = sandbox.window.HubPageChat({ api: async () => null, el, toast() {}, banner() {}, view: () => null, sessions: () => [],
  open() {}, fresh() {}, hash: () => "", ago: () => "", submit() {}, idle() {} });
assert.ok(page, "page chat mode");
page.start();

const sent = [];
const port = { postMessage: (m) => sent.push(m) };
for (const fn of listeners.wmessage) fn({ data: { type: "talaria-page:init", mode: "popup", device_id: "d_1" }, source: parent, origin: "moz-extension://x", ports: [port] });

const bar = main.querySelector(".phead");
const labels = () => bar.children.filter((c) => c.tagName === "BUTTON" && c.getAttribute("aria-label")).map((b) => b.getAttribute("aria-label"));
const click = (label) => bar.children.find((c) => c.getAttribute("aria-label") === label).onclick({});
const t = (name, fn) => { try { fn(); } catch (e) { console.error("FAIL", name); throw e; } console.log("ok", name); };

t("the header has a Passkeys key between New page chat and Move to the sidebar", () => {
  assert.deepStrictEqual(labels(), ["New page chat", "Passkeys", "Move to the sidebar", "Open in the hub"]);
});

t("clicking Passkeys swaps the header and tells the extension page to show the list", () => {
  sent.length = 0;
  click("Passkeys");
  assert.ok(root.classList.contains("pc-passkeys"));
  assert.ok(bar.textContent.includes("Passkeys"));
  assert.deepStrictEqual(labels(), ["Back to the page chat"]);
  assert.ok(sent.some((m) => m.type === "passkeys" && m.on === true && typeof m.top === "number"), JSON.stringify(sent));
  const keys = sent.filter((m) => m.type === "keys").pop();
  assert.strictEqual(keys.keys.length, 0, "no sidebar button hotspot over the Passkeys header");
});

t("the x returns to the chat header", () => {
  sent.length = 0;
  click("Back to the page chat");
  assert.ok(!root.classList.contains("pc-passkeys"));
  assert.deepStrictEqual(labels(), ["New page chat", "Passkeys", "Move to the sidebar", "Open in the hub"]);
  assert.ok(sent.some((m) => m.type === "passkeys" && m.on === false));
  assert.ok(sent.filter((m) => m.type === "keys").pop().keys.length === 1, "the sidebar hotspot is back");
});

t("Escape closes the Passkeys view, and the extension page can close it too", () => {
  click("Passkeys");
  let stopped = false;
  for (const fn of listeners.keydown) fn({ key: "Escape", stopPropagation() { stopped = true; } });
  assert.ok(!root.classList.contains("pc-passkeys"));
  assert.ok(stopped);
  click("Passkeys");
  sent.length = 0;
  port.onmessage({ data: { type: "passkeys", on: false } });
  assert.ok(!root.classList.contains("pc-passkeys"));
  assert.ok(!sent.some((m) => m.type === "passkeys"), "no echo back to the extension page");
  assert.deepStrictEqual(labels(), ["New page chat", "Passkeys", "Move to the sidebar", "Open in the hub"]);
});
