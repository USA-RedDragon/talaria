"use strict";
// Drives the real hub page in headless Chrome over the DevTools protocol.
// usage: node run.js CHROME HUB_URL PROFILE_DIR (env PERF_RATE throttles
// the CPU, PERF_REPORT=1 prints the numbers)
// The performance budget of opening chats: four long chats (1,500 rows,
// 300 tool cards each) opened once each, then switched back to six times.
// What is budgeted is the work the page does from the click to the end of
// the frame that shows the chat's newest message: the CPU time (thread
// time) of the page's main-thread tasks in that span, from one Chrome trace
// of the whole run with a performance mark at each end of the span. The
// wall clock is not budgeted: a busy machine stretches it by whatever share
// of the CPU it gives the browser, and the work is the same. The budgets
// grow with a calibration (a fixed layout job, its CPU time taken the same
// way), so a slow machine moves both, and sit at about twice what was
// measured. The wall times are still reported. The page must also hold only
// a window of each long chat, and a chat switched back to must come from
// the page's own copy (snapshot.same), with the hub's part under its own
// budget.
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const rate = Number(process.env.PERF_RATE) || 1;
const report = !!process.env.PERF_REPORT;
const { proc, connect } = require("../cdp.js").launch(bin, dir);

const LONG = ["p0", "p1", "p2", "p3"];
const SHORT = "ps";
const last = (c) => (c === SHORT ? "short answer 9" : c + " answer 599");
// The trace of the run: Chrome's toplevel task events (thread time in tdur)
// and the user-timing marks that the page puts at the ends of each span.
const trace = { evs: [], done: null, n: 0 };
const startTrace = async (c) => {
  c.on("Tracing.dataCollected", (p) => trace.evs.push(...p.value));
  trace.done = new Promise((res) => c.on("Tracing.tracingComplete", res));
  await c.send("Tracing.start", { traceConfig: { recordMode: "recordAsMuchAsPossible", includedCategories: ["toplevel", "blink.user_timing"] } });
  // The renderer joins a trace a moment after it starts.
  await new Promise((r) => setTimeout(r, 1000));
};
// markNames gives the page expressions that mark the start and the end of
// one span, and the number to ask cpuOf for.
const span = () => { const id = ++trace.n; return { id, a: `performance.mark("pb${id}a")`, b: `performance.mark("pb${id}b")` }; };
const endTrace = async (c) => { await c.send("Tracing.end"); await trace.done; };
// cpuOf is the CPU time (ms) of the main thread's tasks that ran between a
// span's marks, a task that straddles a mark counting whole.
const cpuOf = (id) => {
  const at = (n) => { const e = trace.evs.find((x) => x.name === n); return e && e.ts; };
  const [t0, t1] = [at(`pb${id}a`), at(`pb${id}b`)];
  assert.ok(t0 !== undefined && t1 !== undefined, `the trace has no marks for span ${id}`);
  const mains = new Set(trace.evs.filter((e) => e.ph === "M" && e.name === "thread_name" && e.args.name === "CrRendererMain").map((e) => e.pid + ":" + e.tid));
  const tasks = trace.evs.filter((e) => e.ph === "X" && e.name === "ThreadControllerImpl::RunTask" && mains.has(e.pid + ":" + e.tid) && e.ts <= t1 && e.ts + e.dur >= t0);
  assert.ok(tasks.length > 0, `the trace has no main-thread task in span ${id}`);
  return tasks.reduce((a, e) => a + (e.tdur || 0), 0) / 1000;
};
const median = (a) => { const s = [...a].sort((x, y) => x - y); return s[s.length >> 1]; };

// The page records the kinds of the chat events it gets.
const preload = `(() => {
  window.__timings = [];
  const f = window.fetch;
  window.fetch = function (u, init) {
    try { if (String(u).includes("/api/view-report") && init && init.body) { const b = JSON.parse(init.body); if (b.kind === "timing" || b.kind === "scroll") window.__timings.push(b); } } catch (_) { /* not ours */ }
    return f.apply(this, arguments);
  };
  const E = window.EventSource;
  window.__kinds = [];
  window.EventSource = function (u, o) {
    const es = new E(u, o);
    es.addEventListener("message", (m) => { try { const d = JSON.parse(m.data); const c = u.replace(/^.*\\/sessions\\/[^/]+\\//, "").replace(/\\/events.*/, ""); window.__kinds.push(c + " " + d.kind); if (d.fp) (window.__fps = window.__fps || {})[c] = d.fp; } catch (_) { /* not JSON */ } });
    return es;
  };
  window.EventSource.prototype = E.prototype;
})()`;

(async () => {
  const c = await connect();
  const { ev, send } = c;
  await send("Page.enable");
  await send("Page.addScriptToEvaluateOnNewDocument", { source: preload });
  await send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
  if (rate > 1) await send("Emulation.setCPUThrottlingRate", { rate });
  await c.load(url + "/auth/login?next=/%23/s/pc/" + SHORT, `document.querySelectorAll("#sessions .item").length >= 5 && document.getElementById("log").textContent.includes(${JSON.stringify(last(SHORT))})`, "the short chat");
  await c.frames(10);
  await startTrace(c);

  // The hub follows each long chat first, as it does a chat it has shown:
  // the first open of a chat since the hub started waits for Hermes, which
  // is not the page's time (and is slow under the race detector).
  for (const chat of LONG) {
    await ev(`(async () => {
      const ac = new AbortController();
      const r = await fetch("/api/sessions/pc/${chat}/events", { signal: ac.signal });
      const rd = r.body.getReader(); const dec = new TextDecoder(); let got = "";
      while (!got.includes('"kind":"snapshot"')) { const { value, done } = await rd.read(); if (done) break; got += dec.decode(value, { stream: true }); }
      ac.abort();
      return 1;
    })()`);
  }

  // calibration: lay out a fixed block of 1,500 rows, five times.
  const cal = [];
  const calSpans = [];
  for (let i = 0; i < 5; i++) {
    const sp = span();
    calSpans.push(sp.id);
    cal.push(await ev(`(() => {
      const box = document.createElement("div");
      box.style.cssText = "position:absolute;left:0;top:0;width:600px;visibility:hidden";
      ${sp.a};
      const t0 = performance.now();
      for (let j = 0; j < 1500; j++) { const d = document.createElement("div"); d.className = "msg assistant"; d.textContent = "calibration row " + j + " with a few words to wrap in it"; box.append(d); }
      document.body.append(box);
      void box.offsetHeight;
      const ms = performance.now() - t0;
      ${sp.b};
      box.remove();
      return ms;
    })()`));
    await c.frames(2);
  }
  const kWall = median(cal);

  let lastSpan = 0;
  const open = async (chat) => {
    const sp = span();
    lastSpan = sp.id;
    const ms = await ev(`(async () => {
      const a = document.querySelector('#sessions a.go[href="#/s/pc/${chat}"]');
      if (!a) return -1;
      performance.clearResourceTimings();
      ${sp.a};
      const t0 = performance.now();
      a.click();
      for (;;) {
        await new Promise((r) => requestAnimationFrame(r));
        const l = document.getElementById("log");
        if (l.querySelector(".msg") && l.textContent.includes(${JSON.stringify(last(chat))})) {
          await new Promise((r) => { const ch = new MessageChannel(); ch.port1.onmessage = r; ch.port2.postMessage(0); });
          const ms = performance.now() - t0;
          ${sp.b};
          window.__painted = { nodes: l.getElementsByTagName("*").length, rows: l.querySelectorAll(".msg").length };
          return ms;
        }
        if (performance.now() - t0 > 20000) return -2;
      }
    })()`);
    assert.ok(ms > 0, `${chat} did not show its newest message (${ms})`);
    // Let the rest of the open (older rows, the list) settle before the next.
    await c.frames(30);
    return ms;
  };
  // hubTime is the hub's own time (Server-Timing hub) before the first
  // byte of a request, read from its headers; an event stream is cut off
  // once they are in.
  const hubTime = (path, q) => ev(`(async () => {
    const ac = new AbortController();
    const r = await fetch(${JSON.stringify(path)} + ${JSON.stringify(q || "")}, { signal: ac.signal, credentials: "same-origin" });
    const m = /hub;dur=([\\d.]+)/.exec(r.headers.get("Server-Timing") || "");
    ac.abort();
    return m ? Number(m[1]) : -1;
  })()`);

  const first = [];
  const firstSpans = [];
  const backSpans = [];
  const back = [];
  const hubBack = [];
  const hubList = [];
  for (const chat of LONG) {
    first.push(await open(chat));
    firstSpans.push(lastSpan);
    const { nodes, rows } = await ev(`window.__painted`);
    // The first frame of a long chat draws its newest rows, not 1,500;
    // older ones follow in idle time.
    assert.ok(nodes <= 6000 && rows <= 160, `${chat} drew ${nodes} nodes and ${rows} rows in its first frame; the budget is 6000 and 160`);
    await open(SHORT);
  }
  for (let i = 0; i < 6; i++) {
    const chat = LONG[i % LONG.length];
    await ev(`window.__kinds.length = 0`);
    back.push(await open(chat));
    backSpans.push(lastSpan);
    const fp = await ev(`(() => { const k = window.__fps && window.__fps[${JSON.stringify(chat)}]; return k || ""; })()`);
    hubBack.push(await hubTime("/api/sessions/pc/" + chat + "/events", fp ? "?fp=" + fp : ""));
    hubList.push(await hubTime("/api/sessions"));
    const kinds = await ev(`window.__kinds.slice()`);
    assert.ok(kinds.includes(chat + " snapshot.same") && !kinds.includes(chat + " snapshot"),
      `switching back to ${chat} drew it again from a snapshot: ${JSON.stringify(kinds)}`);
    await open(SHORT);
  }
  // The page reported each open and switch to the hub, with its paint
  // time, its counts and the hub's time for its requests.
  await c.until(`window.__timings.filter((t) => t.kind === "timing").length >= 20`, "the timing reports", 30000);
  const timings = await ev(`window.__timings.filter((t) => t.kind === "timing")`);
  const backs = timings.filter((t) => t.what === "back");
  assert.ok(backs.length >= 6 && backs.every((t) => t.paint > 0 && t.rows > 0 && t.nodes > 0), "switch back timings: " + JSON.stringify(backs.slice(0, 2)));
  assert.ok(timings.some((t) => t.what === "open" && t.srv.some((x) => x.st && x.st.hub >= 0)), "an open with the hub's request times: " + JSON.stringify(timings.slice(0, 2)));
  await endTrace(c);
  const k = median(calSpans.map(cpuOf));
  const firstCpu = firstSpans.map(cpuOf);
  const backCpu = backSpans.map(cpuOf);
  const out = { rate, calibration: k, calibrationWall: kWall, first, back, firstCpu, backCpu, hubBack, hubList, firstRatio: median(firstCpu) / k, backRatio: median(backCpu) / k };
  if (report) console.log(JSON.stringify(out));
  // Budgets: a fixed part and a part that grows with the calibration, about
  // twice the page's CPU time measured on a fast machine alone, with six busy
  // loops on four CPUs, and at a 4x CPU throttle.
  const backBudget = 10 + 1.5 * k;
  const firstBudget = 20 + 3 * k;
  const wall = `(wall ${median(back).toFixed(1)} ms, calibration ${kWall.toFixed(1)} ms)`;
  assert.ok(median(backCpu) <= backBudget, `switching back took ${median(backCpu).toFixed(1)} ms of the page's CPU time (median), budget ${backBudget.toFixed(1)} (calibration ${k.toFixed(1)} ms) ${wall}`);
  assert.ok(median(firstCpu) <= firstBudget, `opening a long chat took ${median(firstCpu).toFixed(1)} ms of the page's CPU time (median), budget ${firstBudget.toFixed(1)} (calibration ${k.toFixed(1)} ms) ${wall}`);
  // The hub answers a chat it holds, and the chat list, from memory.
  assert.ok(median(hubBack) >= 0 && median(hubBack) <= 25, `the hub took ${median(hubBack)} ms before the first byte of a chat it holds; budget 25`);
  assert.ok(median(hubList) >= 0 && median(hubList) <= 25, `the hub took ${median(hubList)} ms for the chat list; budget 25`);
  c.close();
})().catch((e) => {
  console.error(e.stack || String(e));
  proc.kill();
  process.exit(1);
});
