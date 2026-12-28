"use strict";
// usage: node run.js CASE BROWSER_BIN HUB_URL PROFILE_DIR POKE_URL
// Drives the real hub page (headless Chrome, or Firefox over BiDi) through the
// approved last-read flow. Chat pc/s9 has 120 question/reply pairs: row ids
// 1..240, user rows odd, reply n (0-based) has row id 2n+2; the open window
// holds only the newest rows, so the rest are pages above (and, when opening
// mid-chat, below). Wire (hub lane): GET/PUT {base}/read {key,row_id,next_key,
// next_row_id,unread,...}, PUT {key,client_id}|{unread:true}|{mark:"read"},
// SSE read.changed, GET {base}/history?around=<key>&before=N&after=M.
const assert = require("assert");
const { launch, sleep } = require("./driver.js");
const [name, bin, url, dir, poke] = process.argv.slice(2);
const BASE = "/api/sessions/pc/s9";
const SEED = 100; // row id of reply 49: "read through here"
const LAST = 240;

const make = async (sub, w = 1280, h = 800) => {
  const b = await launch(bin, dir + "/" + sub, { noFocus: name === "unfocusedVisible" });
  const ev = b.ev;
  const until = async (expr, what, ms = require("../cdp.js").TIMEOUT) => {
    const end = Date.now() + ms;
    let v;
    for (;;) {
      v = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (v) return v;
      if (Date.now() > end) throw new Error("timed out waiting for " + what);
      await sleep(40);
    }
  };
  await b.size(w, h);
  const api = (method, p, body) => ev(`(async () => { const me = await (await fetch("/api/me", { credentials: "same-origin" })).json();
    const r = await fetch(${JSON.stringify(BASE)} + ${JSON.stringify(p)}, { method: ${JSON.stringify(method)}, credentials: "same-origin", headers: { "Content-Type": "application/json", "X-CSRF-Token": me.csrf }, body: ${body ? JSON.stringify(JSON.stringify(body)) : "undefined"} });
    return { status: r.status, body: await r.json().catch(() => null) }; })()`);
  const o = {
    b, ev, until, api,
    open: async () => {
      await b.nav(url + "/auth/login?next=" + encodeURIComponent("/#/s/pc/s9"));
      await until(`document.querySelectorAll("#log .msg").length > 0`, "the chat to be drawn");
      await until(`window.HubLogSettled && window.HubLogSettled()`, "the log to settle");
    },
    // A real click on the title: what a user does to focus the chat.
    focus: async () => { const r = await ev(`(() => { const r = document.getElementById("title").getBoundingClientRect(); return { x: r.x + 5, y: r.y + r.height / 2 }; })()`); await b.activate(); await b.click(r.x, r.y); await b.xclick(); await sleep(150); const f = await ev(`document.hasFocus()`); if (!f) throw new Error("the page has no focus after a real click"); return f; },
    reopen: async () => { await b.nav("about:blank"); await until(`location.href === 'about:blank'`, "navigation away"); await o.open(); },
    // The saved position as the hub serves it.
    saved: async () => { const r = await api("GET", "/read"); return r.body || {}; },
    savedRow: async () => { const s = await o.saved(); return Number(s.row_id || 0); },
    // The key of a row: from the history page around it (falls back to the id).
    keyOf: async (row) => (await fetch(poke + "/key?row=" + row)).text(),
    seed: async (row) => {
      await o.open(); // the page must have run for its cookie
      const r = await api("PUT", "/read", { key: await o.keyOf(row), client_id: "seed-" + sub });
      if (r.status >= 300) console.log(`seed ${row}: PUT /read answered ${r.status}`);
      return r;
    },
    log: () => `document.getElementById("log")`,
    rows: () => ev(`Array.from(document.querySelectorAll("#log [data-row]")).map((n) => Number(n.dataset.row))`),
    sep: () => ev(`(() => { const s = document.querySelector('#log .new[role="separator"], #log [role="separator"][aria-label="New messages"]'); if (!s) return null;
      const l = document.getElementById("log").getBoundingClientRect(), r = s.getBoundingClientRect(), n = s.nextElementSibling;
      return { top: r.top - l.top, h: l.height, next: n && n.dataset ? Number(n.dataset.row) : null, text: s.textContent.trim(), n: document.querySelectorAll('#log [role="separator"]').length }; })()`),
    gap: () => ev(`(() => { const l = document.getElementById("log"); return l.scrollHeight - l.scrollTop - l.clientHeight; })()`),
    centre: () => ev(`(() => { const r = document.getElementById("log").getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`),
    unreadDot: () => ev(`!!document.querySelector('#sessions .item[data-key$="s9"] .mark.unread')`),
    hide: (on) => ev(`(() => { const d = document; const v = ${on} ? "hidden" : "visible";
      Object.defineProperty(d, "visibilityState", { configurable: true, get: () => v }); Object.defineProperty(d, "hidden", { configurable: true, get: () => ${on} });
      d.hasFocus = () => !${on}; d.dispatchEvent(new Event("visibilitychange")); window.dispatchEvent(new Event(${on} ? "blur" : "focus")); return 1; })()`),
  };
  return o;
};
const diag = (a, row) => a.ev(`(() => { const ROW = ${row};
      const log = document.getElementById("log"), lr = log.getBoundingClientRect();
      const n = document.querySelector('#log [data-row="' + ROW + '"]');
      if (!n) return { hasFocus: document.hasFocus(), hidden: document.hidden, node: null };
      const r = n.getBoundingClientRect(), x = (r.left + r.right) / 2, y = r.bottom - 2, hit = document.elementFromPoint(x, y);
      return { hasFocus: document.hasFocus(), hidden: document.hidden, vis: document.visibilityState, innerHeight,
        log: { top: lr.top, bottom: lr.bottom, left: lr.left, right: lr.right }, node: { row: n.dataset.row, top: r.top, bottom: r.bottom, w: r.width, h: r.height },
        point: { x, y }, hit: hit && (hit.className || hit.tagName), contains: n.contains(hit), sameMsg: !!hit && hit.closest(".msg.assistant") === n.closest(".msg.assistant"),
        hitMsgRow: hit && hit.closest(".msg.assistant") && hit.closest(".msg.assistant").dataset.row }; })()`);
const fails = [];
const dbg = async (a, what) => { if (process.env.LR_DEBUG) console.log("DBG", what, JSON.stringify({ saved: await a.saved(), dot: await a.unreadDot(), sep: await a.sep(), gap: await a.gap(), item: await a.ev(`(document.querySelector('#sessions .item[data-key$="s9"]')||{}).className`) })); };
const check = (cond, msg) => { if (!cond) fails.push(msg); };
const firstUnread = (s) => s && (s.next === 101 || s.next === 102);
const finish = () => { if (fails.length) { console.error("RED:\n  " + fails.join("\n  ")); process.exit(1); } console.log("ok"); process.exit(0); };

// Hold the actual responses, not the requests: each gate is reached only
// when the hub has returned the data that would otherwise move the view.
const frames = a => a.ev(`new Promise(done => requestAnimationFrame(() => requestAnimationFrame(() => done(true))))`);
async function gated(a, paths) {
  await a.ev(`(() => {
    const original = fetch, paths = ${JSON.stringify(paths)};
    window.gates = {};
    window.fetch = async (...args) => {
      // Exercise the old-hub fallback (a read without an inline window)
      // on parked chats. The cold-open case uses the new response.
      if (${name !== "coldOpen"} && typeof args[0] === "string") args[0] = args[0].replace("/read?window=1", "/read");
      const response = await original(...args);
      const path = paths.find(p => response.url.includes('/pc/s9/' + p));
      if (path && !gates[path]) await new Promise(resolve => gates[path] = resolve);
      return response;
    };
    return true;
  })()`);
}
async function release(a, path) {
  await a.ev(`(gates[${JSON.stringify(path)}](), true)`);
  await frames(a);
}
const ready = `document.querySelector('#log .msg')?.checkVisibility({visibilityProperty:true, opacityProperty:true})`;
async function parked(a, middle = false) {
  await a.seed(SEED);
  if (middle) {
    await a.reopen();
    await a.until(`!!document.querySelector('#log .new')`, "mid-chat window");
  }
  await a.ev(`(window.cached = document.querySelector('#log [data-row="${middle ? 102 : 240}"]'), location.hash = '#/s/pc/s10')`);
  await a.until(`!cached.isConnected && document.querySelector('#log [data-row="4"]')`, "second chat");
  await gated(a, ["read", "history?around="]);
  await watchOpen(a);
  await a.until(`!!gates.read && cached.isConnected && ${a.log()}.scrollTop > 0`, "parked log before read response");
  await frames(a);
}
// Record every rendered frame, including any transient tail between gates.
async function watchOpen(a) {
  await a.ev(`(() => {
    window.paintLog = [];
    function sample() {
      const log = document.getElementById('log');
      if (location.hash === '#/s/pc/s9' && !log.querySelector('[data-row="4"]') && ${ready}) {
        const line = log.querySelector('.new');
        paintLog.push([log.scrollTop, line ? line.getBoundingClientRect().top - log.getBoundingClientRect().top : null]);
      }
      requestAnimationFrame(sample);
    }
    requestAnimationFrame(sample);
    location.hash = '#/s/pc/s9';
    return true;
  })()`);
}
async function verifyOpen(a) {
  await release(a, "read");
  if (name !== "coldOpen") {
    await a.until(`!!gates['history?around=']`, "slow divider page");
    await frames(a);
    check(!await a.ev(ready), "painted rows before the divider page");
    await release(a, "history?around=");
  } else {
    assert(!await a.ev(`!!gates['history?around=']`), "opening repeated the history walk");
  }
  await a.until(`${ready} && paintLog.length && window.HubLogSettled()`, "settled first paint");
  const line = await a.sep(), paints = await a.ev(`paintLog`);
  check(firstUnread(line), `first visible page ${JSON.stringify(line)}`);
  check(paints.every(([top, y]) => top === paints[0][0] && Math.abs(y - 65) < 2), `unexpected opening frames ${JSON.stringify(paints.slice(0, 4))}`);
  a.b.close(); finish();
}
const cases = {
  async coldOpen() {
    const a = await make("a");
    await a.b.nav(url + "/auth/login?next=" + encodeURIComponent("/#/s/pc/s10"));
    await a.until(`document.querySelector('#log [data-row="4"]')`, "separate initial chat");
    assert.equal((await a.api("PUT", "/read", {key: await a.keyOf(SEED), client_id: "seed"})).status, 200);
    await gated(a, ["read", "history?around="]);
    await watchOpen(a);
    await a.until(`!!gates.read && document.querySelector('#log [data-row="240"]')`, "tail snapshot before read");
    await frames(a);
    check(!await a.ev(ready), "painted snapshot before /read");
    await verifyOpen(a);
  },
  async gatedOpen() {
    const a = await make("a", 390, 800);
    await a.b.android?.();
    await a.b.size(390, 800, true);
    await parked(a, true);
    check(!await a.ev(ready), `painted stale middle before /read (gap ${await a.gap()}, jump shown ${await a.ev("!document.getElementById('tobottom').hidden")})`);
    await verifyOpen(a);
  },
  async typeOpen() {
    const a = await make("a"); await parked(a);
    await a.ev(`(() => {
      const input = document.getElementById('input'); input.focus(); input.value = 'draft';
      input.dispatchEvent(new InputEvent('input', { bubbles: true })); return true;
    })()`);
    await release(a, "read");
    await a.until(`window.HubLogSettled() && ${ready}`, "typing settled");
    assert(!await a.ev(`!!gates['history?around=']`), "typing did not cancel opening");
    assert(await a.gap() < 2);
    a.b.close(); finish();
  },
  async cancelOpen() {
    const a = await make("a"); await parked(a);
    await release(a, "read");
    await a.until(`!!gates['history?around=']`, "divider page");
    const p = await a.centre();
    await a.b.wheel(p.x, p.y, -410);
    await a.until(`(${a.log()}.scrollHeight - ${a.log()}.clientHeight - ${a.log()}.scrollTop) > 100`, "reader wheel");
    await frames(a);
    const top = await a.ev(`${a.log()}.scrollTop`);
    await release(a, "history?around=");
    await a.until('window.HubLogSettled()', 'settled user scroll');
    check(await a.ev(`cached.isConnected && ${a.log()}.scrollTop === ${top}`), "late page replaced reader's position");
    a.b.close(); finish();
  },
  async timeoutOpen() {
    const a = await make("a"); await parked(a);
    await a.until(ready, "bounded fallback", 7000);
    assert(await a.gap() < 2);
    await release(a, "read");
    await a.until('window.HubLogSettled()', 'late read settled');
    check(!await a.ev(`!!gates['history?around=']`) && !await a.sep(), "late /read reopened timed-out chat");
    a.b.close(); finish();
  },
  async layoutAbove() {
    const a = await make("a"); await a.seed(SEED); await a.reopen();
    const line = await a.sep(), top = await a.ev(`${a.log()}.scrollTop`);
    await a.ev(`(async () => {
      const img = new Image();
      document.querySelector('#log [data-row="101"]').append(img);
      img.src = 'data:image/svg+xml,' + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" width="100" height="225"/>');
      await img.decode(); return true;
    })()`);
    await frames(a);
    const after = await a.sep();
    assert(Math.abs(after.top - line.top) < 2, `image moved New from ${line.top} to ${after.top}`);
    assert(await a.ev(`${a.log()}.scrollTop`) > top + 100, "image did not change layout above New");
    a.b.close(); finish();
  },
  async olderAbove() {
    const a = await make("a"); await a.seed(SEED); await a.reopen();
    await gated(a, ["history?before="]);
    // The tail can be stationary while the around page is still in flight.
    // Do not send the wheel to hidden rows or the previous scroll range.
    await a.until(`${ready} && document.querySelector('#log .new') && window.HubLogSettled()`, "visible divider before paging");
    const p = await a.centre(); await a.b.wheel(p.x, p.y, -10000);
    await a.until(`!!gates['history?before='] && ${a.log()}.scrollTop === 0`, "older response held");
    const at = `window.firstRow.getBoundingClientRect().top`;
    const before = await a.ev(`(window.firstRow = document.querySelector('#log [data-row]'), ${at})`);
    await release(a, "history?before=");
    await a.until(`document.querySelector('#log .older [data-row]') && ${a.log()}.scrollTop > 0`, "older rows placed");
    await frames(a);
    assert(Math.abs(await a.ev(at) - before) < 2, "older page displaced the visible row");
    a.b.close(); finish();
  },
  async caughtUpReturn() {
    const a = await make("a"); await a.seed(LAST - 2); await a.reopen(); await a.focus();
    const last = `document.querySelector('#log [data-row="${LAST}"]')`;
    await a.until(`${last} && document.querySelector('#log .new')`, "last unread reply");
    const point = await a.ev(`(() => { window.keptReply = ${last}; const r = window.keptReply.getBoundingClientRect(); return {x: r.left+10, y: r.bottom-12}; })()`);
    // The transparent hover strip for the reply's own controls intercepts
    // pointer hits at the bottom of the bubble, without hiding its text.
    await a.b.click(point.x, point.y);
    await a.until(`${last}.matches(':hover') || ${last}.nextElementSibling.matches('.acts:hover')`, "hovered last reply");
    const deadline = Date.now() + 15000;
    while (await a.savedRow() !== LAST && Date.now() < deadline) await sleep(100);
    assert.equal(await a.savedRow(), LAST, "last reply was not read: " + JSON.stringify(await diag(a, LAST)));
    assert(await a.sep(), "divider must stay for this visit");
    await a.ev(`location.hash = '#/s/pc/s10'`);
    await a.until(`!window.keptReply.isConnected && document.querySelector('#log [data-row="4"]') && window.HubLogSettled()`, "second chat");
    await a.ev(`location.hash = '#/s/pc/s9'`);
    await a.until(`window.keptReply.isConnected && window.HubLogSettled()`, "restored kept reply");
    await a.until(`!document.querySelector('#log .new')`, "stale New divider to clear on caught-up return");
    a.b.close(); finish();
  },
  // Screenshots of the opened-at-New screen: 1280 and 390, light and dark (Chrome).
  async shots() {
    const out = process.env.LR_SHOTS;
    for (const [w, h, mobile] of [[1280, 800, false], [390, 800, true]]) {
      for (const dark of [false, true]) {
        const a = await make("s" + w + dark, w, h); await a.b.size(w, h, mobile); await a.b.dark(dark);
        await a.seed(SEED); await a.reopen(); await sleep(800);
        require("fs").writeFileSync(`${out}/new-${w}-${dark ? "dark" : "light"}.png`, Buffer.from(await a.b.shot(), "base64"));
        const s = await a.sep(); console.log(w, dark, JSON.stringify(s));
        a.b.close();
      }
    }
    process.exit(0);
  },
  // Open on a chat read through reply 49: the line sits before the first unread
  // row with context above and replies below, and stays put for the visit.
  async openAtNew() {
    const a = await make("a"); await a.seed(SEED); await a.reopen();
    const s = await a.sep();
    check(s, "no New separator after opening a chat with unread replies below the saved place");
    if (s) {
      check(firstUnread(s), `New line is before row ${s.next}, want the first unread row 101/102`);
      check(s.top > 20 && s.top < s.h * 0.5, `New line at ${Math.round(s.top)}px of ${Math.round(s.h)}px, want near the top with context above`);
      check(s.n === 1 && /new/i.test(s.text), "one separator reading New");
    }
    const rows = await a.rows();
    check(rows.some((r) => r <= SEED) && rows.some((r) => r > SEED), "context above and unread rows below the line are drawn");
    check(!(await a.gap() < 3), "opened at the bottom instead of at New");
    await sleep(2500); // dwell saves; the line stays for the visit
    const s2 = await a.sep();
    check(s2 && s && firstUnread(s2) && Math.abs(s2.top - s.top) < 4, "the New line moved during the visit");
    a.b.close(); finish();
  },
  // Pages above and below the opening window load, with no gaps in the rows.
  async pagesAboveBelow() {
    const a = await make("a"); await a.seed(SEED); await a.reopen();
    const p = await a.centre();
    const pageIn = async (dir, want) => {
      for (let i = 0; i < 60; i++) {
        if ((await a.rows()).includes(want)) return true;
        await a.b.wheel(p.x, p.y, dir * 3000); await sleep(120);
      }
      return (await a.rows()).includes(want);
    };
    check(await pageIn(-1, 1), "scrolling up never loaded the first row (page above)");
    check(await pageIn(1, LAST), "scrolling down never loaded the last row (page below)");
    const dom = await a.rows();
    check(dom.every((r, i) => i === 0 || r > dom[i - 1]), "data-row values are not strictly increasing in DOM order (duplicate or out of order)");
    const rows = [...new Set(dom)].sort((x, y) => x - y);
    const gaps = rows.slice(1).filter((r, i) => r - rows[i] > 2);
    check(!gaps.length, "gap in loaded rows after paging both ways: " + JSON.stringify(gaps.slice(0, 5)));
    check(await a.sep(), "no New line to page around");
    a.b.close(); finish();
  },
  // A finished reply counts after one second in view, not before; a fast scroll saves nothing.
  async oneSecondVisible() {
    const a = await make("a"); await a.seed(SEED); await a.reopen();
    await sleep(350);
    check((await a.savedRow()) === SEED, "saved place moved within 350 ms of opening");
    let row = SEED; const t0 = Date.now();
    const hf = await a.focus(); if (process.env.LR_DEBUG) console.log("hasFocus after real click", hf);
    await dbg(a, "osv-open"); if (process.env.LR_DEBUG) console.log("FOCUS", await a.ev(`[document.hasFocus(), document.hidden, document.visibilityState]`));
    while (Date.now() - t0 < 3500 && row === SEED) { await sleep(100); row = await a.savedRow(); }
    await dbg(a, "osv-end");
    if ((await a.savedRow()) === SEED) console.log("DWELL-DIAG", JSON.stringify(await diag(a, 102)));
    check(row > SEED, "a reply fully in view for over a second never saved");
    check(Date.now() - t0 > 600, `saved after only ${Date.now() - t0} ms in view`);
    // Fast scroll: nothing in view for a second.
    const before = row, p = await a.centre();
    for (let i = 0; i < 5; i++) { await a.b.wheel(p.x, p.y, 2500); await sleep(220); }
    check((await a.savedRow()) === before, "a fast scroll past replies saved them");
    a.b.close(); finish();
  },
  // Visible but without focus (a real, never-clicked headless page): nothing saves.
  async unfocusedVisible() {
    const a = await make("a"); await a.seed(SEED); await a.reopen();
    const st = await a.ev(`[document.hasFocus(), document.hidden, document.visibilityState]`);
    check(st[0] === false && st[1] === false && st[2] === "visible", "precondition: page is visible without focus, got " + JSON.stringify(st));
    await sleep(3000);
    check((await a.savedRow()) === SEED, "a visible page without focus saved replies");
    a.b.close(); finish();
  },
  // Hidden or unfocused: nothing saves; visible again: it does.
  async hiddenTab() {
    const a = await make("a"); await a.seed(SEED); await a.reopen(); await a.focus();
    await a.hide(true);
    await sleep(2500);
    check((await a.savedRow()) === SEED, "replies saved while the tab was hidden");
    await a.hide(false);
    let row = SEED; const t0 = Date.now();
    while (Date.now() - t0 < 4000 && row === SEED) { await sleep(100); row = await a.savedRow(); }
    check(row > SEED, "nothing saved after the tab was visible again");
    a.b.close(); finish();
  },
  // Another device reads to the end: the sidebar here updates, the screen and the line do not move.
  async remoteReadChanged() {
    const late = LAST - 6;
    const a = await make("a"), b = await make("b");
    await a.seed(late); await b.open();
    await b.hide(true); // the second client is not the reader
    await a.reopen(); await a.focus();
    const sb = await b.sep(), top = await b.ev(`document.getElementById("log").scrollTop`);
    check(sb, "second client shows no New line");
    check(await b.unreadDot(), "second client shows no unread dot before the remote read");
    const p = await a.centre();
    if (await a.gap() > 3) await a.b.wheel(p.x, p.y, 600);
    await a.until(`((l) => l.scrollHeight - l.clientHeight - l.scrollTop < 3)(${a.log()})`, "last replies in view", 9000);
    try {
      await b.until(`!document.querySelector('#sessions .item[data-key$="s9"] .mark.unread')`, "read.changed clearing the other dot", 6000);
    } catch (err) {
      console.error("next unread", JSON.stringify(await diag(a, (await a.saved()).next_row_id || LAST)));
      throw err;
    }
    const sb2 = await b.sep(), top2 = await b.ev(`document.getElementById("log").scrollTop`);
    check(sb && sb2 && sb.next === sb2.next && Math.abs(sb.top - sb2.top) < 1, "remote read moved this visit's divider");
    check(Math.abs(top2 - top) < 1, `the second client's screen jumped from ${top} to ${top2} on read.changed`);
    await b.reopen(); // only a new visit moves the line
    check(!(await b.sep()), "a new visit to the caught-up chat still shows a New line");
    check((await b.gap()) < 3, "a new visit to the caught-up chat is not at the bottom");
    a.b.close(); b.b.close(); finish();
  },
  // Jump to latest does not save the replies it skipped.
  async jumpDoesNotAdvance() {
    const a = await make("a"); await a.seed(SEED); await a.reopen(); await a.focus();
    await dbg(a, "opened");
    await sleep(300);
    await a.ev(`document.getElementById("tobottom").click()`);
    await a.until(`document.getElementById("log").scrollHeight - document.getElementById("log").scrollTop - document.getElementById("log").clientHeight < 3`, "the log at its end");
    await sleep(2500);
    await dbg(a, "after jump");
    const row = await a.savedRow();
    check(row <= SEED + 4, `Jump to latest saved through row ${row}, skipping unread replies`);
    { const sv = await a.saved(); check(sv.row_id === SEED && sv.next_row_id > SEED, `Jump to latest changed the saved place: ${JSON.stringify([sv.row_id, sv.next_row_id])}`); }
    check(await a.unreadDot(), "the unread dot cleared after Jump to latest");
    await a.reopen();
    const s = await a.sep();
    check(s && firstUnread(s), "after jumping and reopening the New line is not still at the first unread reply");
    a.b.close(); finish();
  },
  // The saved row is gone (rewind, then compaction): resume after the last row that survived, never at the bottom.
  async rewindCompactFallback() {
    const a = await make("a"); await a.seed(SEED); await a.open();
    const userRow = 61;
    const r = await a.api("POST", "/rewind", { row_id: userRow, no_send: true });
    if (r.status >= 300) console.log("rewind answered", r.status);
    await fetch(poke + "/reply?text=" + encodeURIComponent("Replacement reply after the rewind"));
    await a.reopen();
    let s = await a.sep();
    check(s, "after a rewind past the saved row there is no New line");
    check(!s || s.next <= userRow + 1, `rewind: New line before row ${s && s.next}, a replacement reply could be skipped`);
    check(!s || await a.rows().then((rr) => !rr.includes(SEED)), "rewound rows are still shown");
    await fetch(poke + "/compact?keep=6");
    await a.reopen();
    s = await a.sep();
    check(s, "after compaction removed the saved row there is no New line (fallback must not jump to the bottom)");
    check(await a.unreadDot(), "compaction cleared the unread dot");
    a.b.close(); finish();
  },
  watchedTallReply() { return this.watchedReply(true); },
  async watchedReply(tall = false) {
    const a = await make("a");
    await a.b.nav(url + "/auth/login?next=" + encodeURIComponent("/#/s/pc/s10"));
    await a.until(`document.querySelector('#log [data-row="4"]') && window.HubLogSettled()`, "other chat");
    await a.focus();
    assert.equal((await a.api("PUT", "/read", { key: await a.keyOf(2), client_id: "seed" })).status, 200);
    // Hide only the prior reply so it cannot finish its dwell before the
    // live one arrives. Observe the real read.changed on a second stream.
    await a.ev(`(() => {
      window.cover = document.body.appendChild(document.createElement('div'));
      cover.style.cssText = 'position:fixed;inset:0;z-index:99999;background:white';
      window.changes = [];
      window.stream = new EventSource('/api/stream');
      stream.onmessage = m => {
        const e = JSON.parse(m.data);
        if (e.kind === 'hello') window.connected = true;
        if (e.kind === 'read.changed' && e.data.session_id === 's9') changes.push({...e.data, at: performance.now()});
      };
      location.hash = '#/s/pc/s9';
    })()`);
    await a.until(`window.connected && document.querySelector('#log .new') && window.HubLogSettled()`, "short unread chat");
    await a.ev(`(() => {
      const prior = document.querySelector('#log [data-row="4"]');
      prior.style.visibility = 'hidden'; cover.remove(); window.prior = prior;
    })()`);
    const text = encodeURIComponent(tall ? "Watched paragraph.\n\n".repeat(80) : "Watched");
    await fetch(poke + "/start?text=" + text);
    await a.until(`document.querySelector('#log').textContent.includes('Watched')`, "live delta");
    const p = await a.centre();
    if (tall) {
      await a.b.wheel(p.x, p.y, -10000);
      await a.until(`${a.log()}.scrollTop < 3`, "top of the tall reply");
    }
    await fetch(poke + "/finish?text=" + text);
    await a.until(`performance.getEntriesByType('resource').some(e => e.name.includes('/read?window=tail')) && document.querySelector('#log .msg.assistant[data-row="6"][data-key]')`, "completed reply lookup and key binding");
    assert.equal(await a.ev(`performance.getEntriesByType('resource').filter(e => e.name.includes('/history?') && e.name.includes('before=0')).length`), 0);
    assert.equal(await a.savedRow(), 2);
    if (!tall) assert(await a.gap() < 3, "short chat at bottom");
    let start = await a.ev(`(() => { prior.style.visibility = ''; return document.timeline.currentTime; })()`);
    if (tall) {
      await a.until(`changes.some(c => c.row_id === 4 && c.next_row_id === 6)`, "earlier reply read without tall reply");
      assert.equal(await a.savedRow(), 4);
      assert(await a.ev(`(() => {
        const r = Array.from(document.querySelectorAll('#log .msg.assistant')).at(-1).getBoundingClientRect();
        const log = ${a.log()}.getBoundingClientRect();
        return r.top < log.bottom && r.bottom > log.bottom;
      })()`), "only start of tall reply is in view");
      start = await a.ev(`document.timeline.currentTime`);
      await a.b.wheel(p.x, p.y, 10000);
      await a.until(`((l) => l.scrollHeight - l.scrollTop - l.clientHeight < 3)(${a.log()})`, "end of tall reply");
    }
    try {
      await a.until(`changes.some(c => c.row_id === 6 && !c.unread)`, "read.changed through watched reply", 6000);
    } catch (err) {
      console.error(JSON.stringify({saved: await a.saved(), changes: await a.ev('changes'), rows: await a.rows(), next: await diag(a, 6)}));
      throw err;
    }
    const saved = await a.saved();
    assert.equal(saved.row_id, 6);
    assert(!saved.unread);
    const change = await a.ev('changes.find(c => c.row_id === 6)');
    assert.equal(change.key, saved.key);
    assert(change.at - start >= 1000, "saved before a full second in view");
    a.b.close(); finish();
  },
  // A chat with no saved position uses the hub's read time once; with none it opens at the bottom.
  async firstOpen() {
    const a = await make("a"); await a.open();
    const at = new Date((1.7e9 + 50 * 60 + 1) * 1000).toISOString(); // just after reply 49's row
    const r = await a.api("POST", "/read", { unread: false, at });
    if (r.status >= 300) console.log("POST /read answered", r.status);
    await a.reopen();
    const s = await a.sep();
    check(s, "a chat with an old read time and no saved position opens without a New line");
    check(!s || firstUnread(s) || (s.next > 100 && s.next < 110), `old baseline: New line before row ${s && s.next}, want the first row after the read time`);
    check((await a.gap()) >= 3, "old baseline: opened at the bottom");
    // A chat with no history at all keeps opening at the bottom, no line.
    await a.b.nav(url + "/#/s/pc/s10"); await sleep(1500);
    check(!(await a.sep()), "a chat with no read history shows a New line instead of opening at the bottom");
    a.b.close(); finish();
  },
};

(async () => {
  if (!cases[name]) throw new Error("no case " + name);
  await cases[name]();
})().catch((e) => { console.error("ERROR", e && e.stack || e); process.exit(2); });
