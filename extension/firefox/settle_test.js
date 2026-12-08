// Unit tests of settleNav and the login click check of guardCheck in background.js, with a fake
// browser and page: run with `node --test settle_test.js` (settle_node_test.go does).
"use strict";

const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const src = fs.readFileSync(path.join(__dirname, "background.js"), "utf8");
function slice(head, tail) {
  const start = src.indexOf(head);
  assert.ok(start >= 0, head);
  return src.slice(start, src.indexOf(tail, start) + tail.length);
}

// settle builds settleNav over a tab that shows the given steps one poll each, then the last one.
function settle(steps) {
  let n = 0;
  const browser = { tabs: { get: async () => steps[Math.min(n++, steps.length - 1)] } };
  const fn = new Function("browser", "SETTLE_MAX_MS", "SETTLE_QUIET_MS",
    slice("async function settleNav(", "\n}\n") + "\nreturn settleNav;")(browser, 20000, 1200);
  return fn;
}

const tab = (url, status = "complete") => ({ url, status });

test("a tab that is still redirecting is not judged on a transient address", async () => {
  const run = settle([
    tab("https://id.atlassian.com/login"),
    tab("https://login.w3.ibm.com/authsvc", "loading"),
    tab("https://login.w3.ibm.com/authsvc"),
    tab("https://id.atlassian.com/join/user-access", "loading"),
    tab("https://hashicorp.atlassian.net/wiki/x"),
  ]);
  const out = await run(1, 5000, 300);
  assert.strictEqual(out.url, "https://hashicorp.atlassian.net/wiki/x");
  assert.strictEqual(out.status, "complete");
});

test("a tab that never settles returns at the deadline with its last address", async () => {
  let i = 0;
  const browser = { tabs: { get: async () => tab("https://a.example.com/" + i++) } };
  const fn = new Function("browser", "SETTLE_MAX_MS", "SETTLE_QUIET_MS",
    slice("async function settleNav(", "\n}\n") + "\nreturn settleNav;")(browser, 20000, 1200);
  const out = await fn(1, 600, 300);
  assert.match(out.url, /^https:\/\/a\.example\.com\//);
});

// guard builds guardCheck over a fake document whose password fields hold values.
function guard(values) {
  const document = { querySelectorAll: () => values.map((value) => ({ value })) };
  return new Function("document", slice("function guardCheck(", "\n  }\n") + "\nreturn guardCheck;")(document);
}

const info = (target, sensitive = ["password"]) => ({ host: "login.example.com", sensitive, target });
const g = { login_click: true, autologin_hosts: ["login.example.com"] };

test("a method button is clicked without a person; a field, a password form, a filled password or MFA are not", () => {
  const check = guard([]);
  assert.strictEqual(check(info({ kind: "other" }), "click", false, g), "");
  assert.notStrictEqual(check(info({ kind: "field", field: "password" }), "click", false, g), "");
  assert.notStrictEqual(check(info({ kind: "other", pw_form: true }), "click", false, g), "");
  assert.notStrictEqual(check(info({ kind: "other" }, ["password", "one_time_code"]), "click", false, g), "");
  assert.notStrictEqual(check(info({ kind: "other" }), "type", false, g), "");
  assert.notStrictEqual(guard([""]).call(null, info({ kind: "other" }), "click", false, {}), "");
  assert.notStrictEqual(guard(["secret"])(info({ kind: "other" }), "click", false, g), "");
});

test("a sign-in click that leads off the autologin hosts is refused", () => {
  const check = guard([]);
  assert.strictEqual(check(info({ kind: "link", host: "login.example.com" }), "click", false, g), "");
  assert.notStrictEqual(check(info({ kind: "link", host: "evil.example.net" }), "click", false, g), "");
});
