"use strict";

// CI-only probe for the stage 2 blocker test (blocker_test.go). The test
// harness loads it into the Firefox background page and the Chromium
// worker after background.js and the platform script, never into a
// shipped package. It adds three things to talariaPlatform:
//
//   resolve(host)       Firefox only, and only after the test sends
//                       blocker_dns with synthetic:true. Answers from the
//                       test's table: addresses, an error, a delay or no
//                       answer at all. Chromium keeps its real daemon RPC.
//   beforeHeaders(d)    awaited by the response-header handler before it
//                       decides. Delays /slow* by the blocker_hook delay
//                       and records what it saw.
//   onErrorOccurred    passive log of every cancelled request (url, error,
//                       start and end time), the evidence that a denied
//                       request really reached the guard.
//   blocker_post        drives a real form POST from an open page and then
//                       runs the real attachDownload once interception is
//                       confirmed, so nothing races the page's own load.
//   blocker_* ops       wrapped around platform.handler, so the test reaches
//                       them with an ordinary broker call.
//
// The probe never changes a decision: it only supplies answers and time.
(() => {
  const platform = globalThis.talariaPlatform;
  if (!platform || typeof platform.handler !== "function") {
    throw new Error("blocker.js must load after background.js and the platform script");
  }
  // A timer may fire early; measure on the same clock as the probe and
  // keep the answer pending until the whole requested interval has elapsed.
  const sleep = async (ms) => {
    const due = Date.now() + ms;
    do { await new Promise(resolve => setTimeout(resolve, due - Date.now())); } while (Date.now() < due);
  };
  const state = { answers: new Map(), lookups: [], unexpected: [], headers: [], errors: [], starts: new Map(), delayMS: 0, prefix: "/slow" };
  const filter = { urls: ["http://*/*"] };
  browser.webRequest.onBeforeRequest.addListener((d) => {
    state.starts.set(d.requestId, Math.floor(d.timeStamp));
  }, filter);
  browser.webRequest.onErrorOccurred.addListener((d) => {
    state.errors.push({ url: d.url, error: String(d.error), type: d.type, method: d.method, start: state.starts.get(d.requestId) || 0, end: Math.floor(d.timeStamp) });
  }, filter);

  function synthetic() {
    return async (host) => {
      state.lookups.push(host);
      const answer = state.answers.get(host);
      if (!answer) {
        state.unexpected.push(host);
        throw new Error("blocker.js: no DNS fixture for " + host);
      }
      if (answer.hang) {
        await new Promise(() => {});
      }
      if (answer.delay_ms) {
        await sleep(answer.delay_ms);
      }
      if (answer.error) {
        throw new Error(answer.error);
      }
      return { addresses: [...(answer.addrs || [])] };
    };
  }

  platform.beforeHeaders = async (details) => {
    let path = "";
    try {
      path = new URL(details.url).pathname;
    } catch (e) {
      path = "";
    }
    state.headers.push({ url: details.url, method: details.method, status: details.statusCode });
    if (state.delayMS > 0 && path.startsWith(state.prefix)) {
      await sleep(state.delayMS);
    }
  };

  const ops = {
    async blocker_dns({ answers, synthetic: on }) {
      state.answers = new Map(Object.entries(answers || {}));
      state.lookups = [];
      state.unexpected = [];
      if (on) {
        platform.resolve = synthetic();
      } else if (typeof platform.resolve !== "function") {
        throw new Error("managed fixture has no native resolver");
      }
      return { hosts: state.answers.size, synthetic: Boolean(on) };
    },
    async blocker_hook({ delay_ms: delay, prefix }) {
      state.delayMS = Number(delay) || 0;
      state.prefix = typeof prefix === "string" && prefix ? prefix : "/slow";
      state.headers = [];
      return { delay_ms: state.delayMS, prefix: state.prefix };
    },
    async blocker_log() {
      return { lookups: [...state.lookups], unexpected: [...state.unexpected], headers: [...state.headers], errors: [...state.errors] };
    },
    async blocker_post({ tab_id: tabId }) {
      // These are background.js's own bindings; a missing one must fail loudly.
      const arrived = new Promise((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error("blocker_post: no interception within 8s")), 8000);
        intercepted.delete(tabId);
        downloadListeners.set(tabId, () => {
          clearTimeout(timer);
          downloadListeners.delete(tabId);
          resolve();
        });
      });
      arrived.catch(() => {});
      const submit = () => document.forms[0].submit();
      if (browser.scripting) {
        await browser.scripting.executeScript({ target: { tabId, frameIds: [0] }, func: submit });
      } else {
        await browser.tabs.executeScript(tabId, { code: "document.forms[0].submit()", frameId: 0 });
      }
      await arrived;
      const result = { tab_id: tabId };
      await attachDownload(result);
      return result;
    },
  };

  const real = platform.handler;
  platform.handler = function handler(op, args) {
    return Object.hasOwn(ops, op) ? ops[op] : real.call(this, op, args);
  };
})();
