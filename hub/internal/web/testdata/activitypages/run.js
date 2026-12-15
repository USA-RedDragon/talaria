"use strict";
// Drives the real hub page in headless Chrome (a Pixel-sized phone, touch) or headless Firefox (WebDriver BiDi, a
// desktop window) on the Activity panel of a chat with many finished subagents and commands.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR SUBAGENTS COMMANDS
//
// The panel shows the running ones and the first page of the finished ones (the newest 50 subagents and 50
// commands, listed by start as the panel always does), each titled with its goal, under a header that counts every finished one. Opening, scrolling and loading a
// page never stall the page (no task over 200 ms), nothing is asked for a later page before "Show N more done" is
// pressed, and a reload starts from the first page again.
const assert = require("assert");
const [bin, url, dir, subsArg, cmdsArg] = process.argv.slice(2);
const SUBS = Number(subsArg), CMDS = Number(cmdsArg), PAGE = 50;
const firefox = /firefox/.test(bin);

// How long the panel may take to show its rows after it is opened, and the longest the page may stall.
const OPEN_BOUND_MS = Number(process.env.ACTIVITY_OPEN_BOUND_MS || 1000);
const STALL_BOUND_MS = 200;

const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const { connect } = open;

(async () => {
  const c = await connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (expr, what, ms = 30000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}`);
      await sleep(40);
    }
  };
  if (firefox) {
    await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  } else {
    await c.send("Page.enable");
    await c.send("Emulation.setDeviceMetricsOverride", { width: 412, height: 915, deviceScaleFactor: 2.625, mobile: true });
    await c.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  }
  const goto = async (u, ready) => {
    if (firefox) { await c.goto(u); await until(ready, "the page"); } else await c.load(u, ready, "the page");
  };
  const tap = async (sel, text) => {
    const find = `Array.from(document.querySelectorAll(${JSON.stringify(sel)})).find((n) => ${text ? `n.textContent.includes(${JSON.stringify(text)})` : "true"})`;
    await until(find, "to see " + sel);
    await sleep(120);
    const p = await ev(`(() => { const n = ${find}; n.scrollIntoView({ block: "center" }); const r = n.getBoundingClientRect(); return { x: r.x + Math.min(r.width / 2, 60), y: r.y + r.height / 2, w: r.width }; })()`);
    assert.ok(p && p.w, "no box for " + sel);
    if (firefox) await c.click(p.x, p.y);
    else {
      await c.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: p.x, y: p.y }] });
      await sleep(40);
      await c.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    }
  };
  const isOpen = () => ev(`!document.getElementById("app").classList.contains("act-closed")`);
  const ready = `document.getElementById("todostrip") && !document.getElementById("composer").hidden && document.querySelector("#log") && !document.getElementById("log").hidden`;
  const rows = () => ev(`document.querySelectorAll("#actbody .row").length`);
  const goals = () => ev(`Array.from(document.querySelectorAll("#actbody .row .row-head .goal")).map((n) => n.textContent)`);
  const ids = () => ev(`Array.from(document.querySelectorAll("#actbody .row")).map((n) => n.dataset.act)`);
  const header = () => ev(`(document.getElementById("actsum") || {}).textContent`);
  const secs = () => ev(`Array.from(document.querySelectorAll("#actbody .sec")).map((n) => n.textContent.replace(/\\s+/g, " ").trim())`);
  const moreCalls = () => ev(`performance.getEntriesByType("resource").filter((r) => r.name.includes("/activity/more")).map((r) => r.name)`);
  const stalls = () => ev(`(() => {
    if (window.__tasks) window.__record(window.__tasks.takeRecords());
    return { gap: window.__gap, long: window.__long };
  })()`);
  // Start both probes together, before opening Activity. Buffered entries would replay
  // unrelated tasks from login and app startup. Drain pending entries at each assertion
  // as well, so a stall just before the check counts even before callback delivery.
  const watch = () => ev(`(() => { window.__gap = 0; window.__long = 0; let last = performance.now();
    setInterval(() => { const n = performance.now(); window.__gap = Math.max(window.__gap, n - last - 10); last = n; }, 10);
    if (!${firefox} || PerformanceObserver.supportedEntryTypes.includes("longtask")) {
      window.__record = (entries) => { for (const e of entries) window.__long = Math.max(window.__long, e.duration); };
      window.__tasks = new PerformanceObserver((l) => window.__record(l.getEntries()));
      window.__tasks.observe({ type: "longtask" });
    }
    return 1; })()`);

  const openPanel = async (when) => {
    await goto(url + "/auth/login?next=/", `document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`);
    await ev(`(location.hash = "#/s/pc/s1", 1)`);
    await until(`location.hash === "#/s/pc/s1" && ${ready}`, "chat s1");
    await watch();
    const t0 = await ev(`performance.now()`);
    if (!(await isOpen())) await tap("#actbtn");
    await until(`document.querySelector('#actbody .row[data-act="sa-run"]') && document.querySelectorAll("#actbody .row").length > 2`, `${when}: the rows`);
    await ev(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`);
    const shown = (await ev(`performance.now()`)) - t0;
    console.log(`${when}: the panel showed ${await rows()} rows in ${Math.round(shown)} ms`);
    return shown;
  };

  const checkFirstPage = async (when) => {
    // The running ones and one page of each finished list, no more.
    await until(`document.querySelectorAll("#actbody .row").length >= 2 + ${PAGE}`, `${when}: the first page`);
    await sleep(500);
    const n = await rows();
    assert.strictEqual(n, 2 + 2 * PAGE, `${when}: ${n} rows drawn, want the 2 running and one page of each finished list`);
    const all = await goals();
    assert.ok(all.every((g) => g !== "Subagent" && g !== "Command"), `${when}: a row has no title: ${JSON.stringify(all.filter((g) => g === "Subagent"))}`);
    const lanes = all.filter((g) => /^Lane \d+$/.test(g));
    assert.strictEqual(lanes.length, PAGE, `${when}: ${lanes.length} finished subagents drawn`);
    // The page is the newest ones, listed newest first (latest start at the top).
    assert.strictEqual(lanes[0], `Lane ${SUBS - 1}`, `${when}: the page starts ${lanes.slice(0, 3)}`);
    assert.strictEqual(lanes[PAGE - 1], `Lane ${SUBS - PAGE}`, `${when}: the page ends ${lanes[PAGE - 1]}`);
    assert.ok(await ev(`(() => { const rows = document.querySelectorAll("#actbody .row"), b = document.querySelector("#actbody .plan-fold"); return !!b && !!(rows[rows.length - 1].compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING); })()`), `${when}: the control is not below the last row`);
    const sum = await header();
    assert.ok(new RegExp(`2 running, ${SUBS + CMDS} finished`).test(sum), `${when}: the header counts all of them: ${sum}`);
    const s = await secs();
    assert.ok(s.some((t) => new RegExp(`^Finished ?${SUBS + CMDS}$`).test(t)), `${when}: the Finished heading counts all of them: ${JSON.stringify(s)}`);
    assert.deepStrictEqual(await moreCalls(), [], `${when}: a later page was asked for before the user pressed the control`);
    const label = await ev(`Array.from(document.querySelectorAll("#actbody .plan-fold")).map((n) => n.textContent)`);
    assert.deepStrictEqual(label, [`Show ${2 * PAGE} more done`], `${when}: the load-more control: ${JSON.stringify(label)}`);
  };

  const opened = await openPanel("first open");
  assert.ok(opened < OPEN_BOUND_MS, `the panel took ${Math.round(opened)} ms to show; the bound is ${OPEN_BOUND_MS} ms`);
  await checkFirstPage("first open");

  // Scrolling the list from end to end never stalls the page.
  for (let i = 0; i < 12; i++) {
    await ev(`(() => { const b = document.getElementById("actbody"); b.scrollTop += b.clientHeight; })()`);
    await ev(`new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))`);
  }
  await ev(`(() => { const b = document.getElementById("actbody"); b.scrollTop = b.scrollHeight; })()`);
  await sleep(300);
  let st = await stalls();
  console.log(`opening and scrolling: longest stall ${JSON.stringify(st)}`);
  assert.ok(st.gap < STALL_BOUND_MS && st.long < STALL_BOUND_MS, `opening and scrolling stalled the page: ${JSON.stringify(st)}`);
  assert.deepStrictEqual(await moreCalls(), [], "scrolling to the end asked for the next page");

  // The next page loads when asked.
  const before = await ids();
  await tap("#actbody .plan-fold", "more done");
  await until(`document.querySelectorAll("#actbody .row").length > ${before.length}`, "the next page");
  await sleep(500);
  const after = await ids();
  assert.strictEqual(after.length, before.length + 2 * PAGE, `the next page added ${after.length - before.length} rows`);
  assert.strictEqual(new Set(after).size, after.length, "a row came twice");
  assert.ok(before.every((i) => after.includes(i)), "a row of the first page went away");
  const lanes = (await goals()).filter((g) => /^Lane \d+$/.test(g));
  assert.strictEqual(lanes.length, 2 * PAGE);
  assert.strictEqual(lanes[0], `Lane ${SUBS - 1}`, "the first page stays on top");
  assert.strictEqual(lanes[PAGE - 1], `Lane ${SUBS - PAGE}`, "the first page ends where it did");
  assert.strictEqual(lanes[PAGE], `Lane ${SUBS - PAGE - 1}`, "the second page is appended below the first (older ones come after)");
  assert.strictEqual(lanes[2 * PAGE - 1], `Lane ${SUBS - 2 * PAGE}`, "the second page ends with the oldest");
  const asked = await moreCalls();
  assert.strictEqual(asked.length, 2, `the press asked for ${asked.length} pages: ${asked}`);
  const sum = await header();
  assert.ok(new RegExp(`${SUBS + CMDS} finished`).test(sum), `the header keeps the total: ${sum}`);
  st = await stalls();
  console.log(`loading a page: longest stall ${JSON.stringify(st)}`);
  assert.ok(st.gap < STALL_BOUND_MS && st.long < STALL_BOUND_MS, `loading a page stalled the page: ${JSON.stringify(st)}`);

  // A reload starts from the first page again, and asks for nothing more.
  const again = await openPanel("after a reload");
  assert.ok(again < OPEN_BOUND_MS, `after a reload the panel took ${Math.round(again)} ms; the bound is ${OPEN_BOUND_MS} ms`);
  await checkFirstPage("after a reload");
  st = await stalls();
  assert.ok(st.gap < STALL_BOUND_MS && st.long < STALL_BOUND_MS, `a reload stalled the page: ${JSON.stringify(st)}`);
  console.log("ok");
  c.close();
})().catch((e) => { console.error(e); process.exit(1); });
