"use strict";
// Drives the hub page through the ways an approval card went missing from
// the chat while the chat list said the chat waits for an approval
// (pendingcards_browser_test.go). argv: browser, hub URL, profile dir, fake
// gateway URL (POST /__ctl drives it).
const assert = require("assert");
const [bin, url, dir, gw] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (expr, what, ms = 15000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}; cards ${JSON.stringify(await state())}`);
      await sleep(40);
    }
  };
  const ctl = async (op, id) => {
    const r = await fetch(gw + "/" + op + "/" + (id || ""), { method: "POST" });
    assert.strictEqual(r.status, 204, op);
  };
  // state is each open card: its prompt, its buttons, the tool cards drawn
  // below it, and whether it is on screen with the log at its end.
  const state = () => ev(`(() => {
    const log = document.getElementById("log");
    log.scrollTop = log.scrollHeight;
    return Array.from(log.querySelectorAll(".approval")).map((b) => {
      const r = b.getBoundingClientRect();
      const l = log.getBoundingClientRect();
      let below = 0;
      for (const t of log.querySelectorAll(".tool")) if (b.compareDocumentPosition(t) & Node.DOCUMENT_POSITION_FOLLOWING) below++;
      return { id: (/Prompt (p\\d+)/.exec(b.textContent) || [])[1] || "?", buttons: Array.from(b.querySelectorAll(".actions button")).map((x) => x.textContent),
        below, seen: r.bottom > l.top && r.top < l.bottom };
    });
  })()`);
  const expect = async (ids, what) => {
    const got = await until(`(() => { const ids = Array.from(document.querySelectorAll("#log .approval")).map((b) => (/Prompt (p\\d+)/.exec(b.textContent) || [])[1]); return JSON.stringify(ids.sort()) === ${JSON.stringify(JSON.stringify(ids.slice().sort()))} && ids; })()`, what);
    const s = await state();
    for (const card of s) {
      assert.strictEqual(card.buttons.length, 4, what + ": " + card.id + " has every choice: " + JSON.stringify(card.buttons));
      assert.strictEqual(card.below, 0, what + ": " + card.id + " is below every tool card, not above " + card.below);
    }
    assert.ok(s[s.length - 1].seen, what + ": the newest card is on screen at the end of the log");
    console.log(what + ": " + got.join(","));
  };

  if (firefox) await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  else await c.send("Page.enable");
  const ready = `!document.getElementById("composer").hidden && !document.getElementById("log").hidden`;
  const listed = `document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`;
  if (firefox) { await c.goto(url + "/auth/login?next=/"); await until(listed, "the chat list"); } else await c.load(url + "/auth/login?next=/", listed, "the chat list");
  const show = async (id) => {
    await ev(`(location.hash = "#/s/pc/${id}", 1)`);
    await until(`location.hash === "#/s/pc/${id}" && ${ready} && document.querySelectorAll("#log .msg.user").length > 0`, "chat " + id);
  };

  // A subagent asks while the chat is in the background and the turn that
  // runs since the hub's snapshot goes on: the hub sends that snapshot with
  // the card, then the whole turn.
  await show("c1");
  await ctl("rounds", "r0");
  await sleep(300);
  await show("c2");
  await ctl("rounds", "r1");
  await ctl("subagent", "p1");
  await ctl("rounds", "r2");
  await show("c1");
  await expect(["p1"], "opened again during a long turn");

  // The turn keeps working while the cards wait.
  await ctl("click", "p2");
  await ctl("rounds", "r3");
  await sleep(500);
  await expect(["p1", "p2"], "the turn goes on under the cards");

  // Opened again while Hermes refuses the resume the hub needs: the hub's
  // copy of the chat is all the page gets.
  await ctl("finish");
  await ctl("start");
  await show("c2");
  await ctl("subagent", "p3");
  await ctl("refuse");
  await show("c1");
  await expect(["p1", "p2", "p3"], "opened again while the resume fails");
  await ctl("allow");

  // An approval event the page never gets: the list says the chat waits,
  // and the page asks the hub for its prompts.
  await ev(`(() => {
    const E = window.EventSource;
    class Lossy extends E {
      set onmessage(f) { super.onmessage = (m) => { if (!String(m.data).includes("Prompt p5")) f(m); }; }
      get onmessage() { return super.onmessage; }
    }
    window.EventSource = Lossy;
    return 1;
  })()`);
  await show("c2");
  await show("c1");
  await sleep(500);
  await ctl("subagent", "p5");
  await expect(["p1", "p2", "p3", "p5"], "an event the page missed");
  const clicked = await ev(`(() => {
    const b = Array.from(document.querySelectorAll("#log .approval")).find((x) => x.textContent.includes("Prompt p5"));
    const btn = b && Array.from(b.querySelectorAll(".actions button")).find((x) => /chat/i.test(x.textContent));
    if (!btn) return false;
    btn.click();
    return btn.textContent;
  })()`);
  assert.ok(clicked, "the fetched card has a chat choice");
  await sleep(500);
  await c.close();
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
