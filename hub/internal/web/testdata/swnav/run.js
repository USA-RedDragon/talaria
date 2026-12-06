"use strict";
// Loads static/sw.js in a fake worker scope and fires navigation fetch
// events with a Firefox and a Chrome user agent.
const fs = require("fs");
const vm = require("vm");
const src = fs.readFileSync(process.argv[2], "utf8");

function load(ua) {
  const handlers = {};
  const self = {
    location: { origin: "https://hub.example" },
    navigator: { userAgent: ua },
    addEventListener: (n, f) => { handlers[n] = f; },
    clients: { claim: async () => {} },
    registration: {},
  };
  const caches = { match: async () => ({ offline: true }), open: async () => ({ addAll: async () => {}, match: async () => null, put: async () => {} }), keys: async () => [], delete: async () => {} };
  vm.runInNewContext(src, { self, caches, fetch: async () => ({ ok: true }), URL, Response: { error: () => ({ error: true }) }, Date, Promise, Set, console });
  return handlers.fetch;
}

function fire(fetchHandler, req) {
  let responded = false;
  fetchHandler({ request: req, respondWith: () => { responded = true; } });
  return responded;
}
const nav = (path) => ({ mode: "navigate", method: "GET", url: "https://hub.example" + path });
const FF = "Mozilla/5.0 (X11; Linux x86_64; rv:160.0) Gecko/20100101 Firefox/160.0";
const CH = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36";
let bad = 0;
function check(name, got, want) { if (got !== want) { bad++; console.log("FAIL " + name + ": respondWith=" + got + " want " + want); } }

const ff = load(FF), ch = load(CH);
// Firefox 160+ (bug 2095857): a document the worker delivers leaves the tab
// with the previous site's "public" address space, so navigations must go
// straight to the network.
check("firefox navigation /", fire(ff, nav("/")), false);
check("firefox navigation /chat/1", fire(ff, nav("/chat/1")), false);
check("chrome navigation keeps offline fallback", fire(ch, nav("/")), true);
check("firefox non-navigation untouched", fire(ff, { mode: "cors", method: "GET", url: "https://hub.example/api/x" }), false);
if (bad) process.exit(1);
console.log("ok");
