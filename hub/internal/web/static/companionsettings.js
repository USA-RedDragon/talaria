"use strict";
// HubCompanionSettings is Settings > Companion: the switch that pauses or resumes the Companion's
// three scheduled jobs, and every setting of it (when it speaks, what it watches, interests, quiet
// topics, topics other chats cover, who you are). It reads and writes through GET
// /api/companion/state and POST /api/companion/settings, for the backend HubCompanion found.
// create({ api, el, backend }): pane(box) draws into box and loads.
window.HubCompanionSettings = {
  create(ctx) {
    const { api, el } = ctx;
    const SOURCES = [
      ["loops", "Open loops in your chats"], ["github", "GitHub"], ["hn", "Hacker News"],
      ["arxiv", "arXiv papers"], ["local_news", "Local news"], ["homelab", "Homelab alerts"],
      ["world", "World news"],
    ];
    // The fork calls the world-news source "wire".
    const key = (k) => (k === "world" ? "wire" : k);
    let box = null;
    let st = null;
    let err = "";
    let busy = false;

    async function load() {
      try {
        st = await api("GET", "/api/companion/state?backend=" + encodeURIComponent(ctx.backend() || ""));
        err = "";
      } catch (e) {
        err = "Could not read the Companion: " + e.message;
      }
      draw();
    }

    // Changes go to the hub one at a time, in the order they were made: each answer is the whole
    // state after its change, so answers applied out of order would put an older state over a newer
    // one. The section redraws once the last queued change has answered.
    let queue = Promise.resolve();
    let waiting = 0;

    function change(body) {
      waiting++;
      busy = true;
      const send = async () => {
        try {
          const out = await api("POST", "/api/companion/settings", Object.assign({ backend: ctx.backend() }, body));
          st = Object.assign({}, st, out);
          err = "";
          if (ctx.changed) ctx.changed();
        } catch (e) {
          err = "Could not change that: " + e.message;
        }
        waiting--;
        busy = waiting > 0;
        if (!busy) draw();
      };
      queue = queue.then(send);
      return queue;
    }

    function toggle(label, on, fn, big) {
      const row = el("label", "switch" + (big ? " mainswitch" + (on ? "" : " off") : ""));
      const g = el("span", "grow");
      g.append(el("b", "", label));
      row.append(g);
      const i = el("input", "toggle");
      i.type = "checkbox";
      i.setAttribute("role", "switch");
      i.setAttribute("aria-label", label);
      i.checked = on;
      i.onchange = () => fn(i.checked);
      row.append(i);
      return [row, g];
    }

    function chips(list, onRemove) {
      const c = el("div", "cchips");
      for (const x of list) {
        const chip = el("span", "cchip", x);
        const b = el("button", "", "✕");
        b.type = "button";
        b.setAttribute("aria-label", "Remove " + x);
        b.onclick = () => onRemove(x);
        chip.append(b);
        c.append(chip);
      }
      return c;
    }

    function row(title, small, ...controls) {
      const r = el("div", "qrow");
      const g = el("div", "grow");
      g.append(el("b", "", title), el("small", "", small || ""));
      r.append(g, ...controls);
      return r;
    }

    function select(label, values, cur, fn, text) {
      const s = el("select");
      s.setAttribute("aria-label", label);
      for (const n of Array.from(new Set(values.concat([cur]))).sort((a, b) => a - b)) {
        const o = el("option", "", text(n));
        o.value = String(n);
        s.append(o);
      }
      s.value = String(cur);
      s.onchange = () => fn(Number(s.value));
      return s;
    }

    function time(label, value, step, fn) {
      const i = el("input");
      i.type = "time";
      if (step) i.step = String(step);
      i.value = value;
      i.setAttribute("aria-label", label);
      i.onchange = () => { if (i.value) fn(i.value); };
      return i;
    }

    function text(label, value, fn) {
      const i = el("input", "wide");
      i.type = "text";
      i.value = value || "";
      i.setAttribute("aria-label", label);
      i.onchange = () => fn(i.value.trim());
      return i;
    }

    function adder(placeholder, label, fn) {
      const r = el("div", "qrow");
      const i = el("input", "add");
      i.type = "text";
      i.placeholder = placeholder;
      i.setAttribute("aria-label", label);
      const go = () => { const v = i.value.trim(); if (v) { i.value = ""; fn(v); } };
      i.onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); go(); } };
      const b = el("button", "", "Add");
      b.type = "button";
      b.onclick = go;
      r.append(i, b);
      return r;
    }

    function sec(title, count) {
      const s = el("div", "qsec");
      if (title) {
        const h = el("h3", "", title);
        if (count !== undefined) h.append(" ", el("span", "none", String(count)));
        s.append(h);
      }
      return s;
    }

    const hour = (h) => String(h % 24).padStart(2, "0") + ":00";

    function draw() {
      if (!box) return;
      const keepFocus = box.contains(document.activeElement) ? document.activeElement.getAttribute("aria-label") : "";
      // A topic being typed survives a save that redraws.
      const drafts = {};
      box.querySelectorAll("input.add").forEach((x) => { drafts[x.getAttribute("aria-label")] = x.value; });
      box.replaceChildren();
      box.append(el("h2", "", "Companion"));
      box.append(el("p", "hint", "Watches your chats and the sources you pick, and writes you a note when something is worth a nudge: a release date, an order, a deadline."));
      if (err) { const p = el("p", "err", err); p.setAttribute("role", "alert"); box.append(p); }
      if (!st) return;
      const s = st.settings || {};
      const on = s.enabled !== false;
      const [sw, g] = toggle("Companion", on, (v) => change({ enabled: v }), true);
      g.append(el("small", "", on ? "On. It checks during your active hours and sends a morning digest."
        : "Paused. No checks, digests or new notes until you turn it on. Your settings are kept."));
      sw.querySelector("input").disabled = busy;
      box.append(sw);

      const f = el("div", "fields" + (on ? "" : " off"));
      const when = sec("When it speaks");
      const hrs = el("div", "qrow hrs");
      const hg = el("div", "grow");
      hg.append(el("b", "", "Active hours"), el("small", "", s.timezone || ""));
      hrs.append(hg,
        time("From", hour(s.active_start_hour), 3600, (v) => change({ active_start_hour: parseInt(v, 10) })),
        time("Until", hour(s.active_end_hour), 3600, (v) => change({ active_end_hour: parseInt(v, 10) })));
      when.append(hrs,
        row("Morning digest", "Sent once a day, inside your active hours",
          time("Morning digest time", s.digest_time || "07:30", 0, (v) => change({ digest_time: v }))),
        row("Notes per day", (st.sent_today || 0) + " of " + (s.daily_cap || 0) + " extra notes today; the morning digest doesn't count",
          select("Notes per day", [1, 2, 3, 5], s.daily_cap || 3, (n) => change({ daily_cap: n }), String)),
        row("Time between notes", "At least this long after the last one",
          select("Time between notes", [1, 2, 3, 4, 6], s.min_gap_hours || 2, (n) => change({ min_gap_hours: n }),
            (n) => n + (n === 1 ? " hour" : " hours"))));

      const watch = sec("What it watches");
      for (const [k, label] of SOURCES) {
        const name = key(k);
        const [r] = toggle(label, !!(s.sources || {})[name], (v) => change({ sources: { [name]: v } }));
        watch.append(r);
      }

      const topics = sec("Interests", (st.interests || []).length);
      topics.append(chips(st.interests || [], (v) => change({ interest_remove: v })));
      topics.append(el("h3", "", "Quiet topics"), chips(st.quiet || [], (v) => change({ quiet_remove: v })),
        adder("Add a topic to leave alone", "Quiet topic to add", (v) => change({ quiet_add: v })));
      topics.append(el("h3", "", "Topics other chats already cover"),
        chips(s.covered_topics || [], (v) => change({ covered_remove: v })),
        adder("Add a topic the digest should skip", "Covered topic to add", (v) => change({ covered_add: v })));

      const you = sec("About you");
      you.append(row("Your name", "How notes address you", text("Your name", s.user_name, (v) => change({ user_name: v }))),
        row("GitHub username", "For pull requests and issues on your projects", text("GitHub username", s.github_user, (v) => change({ github_user: v }))));

      f.append(when, watch, topics, you);
      if (!on) f.querySelectorAll("input,select,button").forEach((x) => { x.disabled = true; });
      box.append(f);
      box.querySelectorAll("input.add").forEach((x) => { x.value = drafts[x.getAttribute("aria-label")] || ""; });
      if (keepFocus) {
        const again = Array.from(box.querySelectorAll("[aria-label]")).find((x) => x.getAttribute("aria-label") === keepFocus && !x.disabled);
        if (again) again.focus({ preventScroll: true });
      }
    }

    return { pane(b) { box = b; draw(); load(); } };
  },
};
