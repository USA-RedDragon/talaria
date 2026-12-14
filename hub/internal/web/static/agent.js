"use strict";
// HubAgent is the agent's own settings in the hub: Settings > Agent,
// Skills and tools, Diagnostics, Backup, the admin part of Settings >
// Telegram, the admin-only update banner and the quick panel in a chat.
// Everything goes through the hub's /api/agent/<backend>/... and
// /api/admin/... routes; the hub checks who may change what. The pure
// helpers (doctorSummary, logTone, modeLabel, bannerText, updateSteps,
// liveLine, zones, splitSkills) run against internal/web/testdata/agent/run.js.
window.HubAgent = (() => {
  const modes = [["manual", "Approve every time"], ["smart", "Approve only when a command looks risky"], ["off", "Never require approval"]];
  const shortModes = { manual: "Approve every time", smart: "Approve when risky", off: "Never require approval" };
  // The summary point is a slider: 30% to 90% in steps of 5%.
  const sumMin = 30, sumMax = 90, sumStep = 5, sumDefault = 50;
  // Models with a window under this many tokens summarize at 75% at the earliest.
  const smallWindow = 512000, smallFloor = 75;
  const lockText = "Set in the deployment config.";

  // snapPercent is a saved fraction (0.5) as the slider's percent, moved to
  // the nearest step inside the range. It is for display only; the saved
  // value stays until the user moves the slider.
  function snapPercent(v) {
    const n = Number(v);
    if (!Number.isFinite(n) || n <= 0) return sumDefault;
    const p = Math.round(n * 100 / sumStep) * sumStep;
    return Math.min(sumMax, Math.max(sumMin, p));
  }

  // floorLine is the one line under the slider when the model will summarize
  // later than the chosen percent, or "" (also when the window is unknown).
  function floorLine(info, pct) {
    const n = info && Number(info.effective_context_length);
    if (!n || n >= smallWindow || pct >= smallFloor || !info.model) return "";
    return "With " + info.model + ", summarizing starts at " + smallFloor + "% at the earliest.";
  }

  function modeLabel(m, short) {
    return (short ? shortModes : Object.fromEntries(modes))[m] || "";
  }

  // Warnings about things most installs never set up: a provider login that
  // was never made, a tool whose key or program is absent, a file the
  // deployment manages itself. They are counted, not listed.
  const optionalLine = [
    /\(not logged in\)/i, /\(not configured\)/i, /\(missing [A-Z][A-Z0-9_]*\)/, /system dependency not met/i,
    /generation unavailable/i, /^No [A-Z][A-Z0-9_]*_(TOKEN|KEY)\b/, /^No API key found/i, /not initialized/i, /\.env file missing/i, /config\.yaml not found/i,
  ];

  // quiet rewrites a line of the report in Talaria's words: no command to
  // type on the server and no product name of the agent's maker.
  function quiet(line) {
    return String(line)
      .replace(/\s*\((?:run|fix|try):[^)]*\)/gi, "")
      .replace(/\bHermes(?: Agent)?\b/g, "the agent")
      .replace(/\bhermes\b/g, "agent");
  }

  // doctorSummary reads the health check's output: how many checks passed,
  // the lines to look at (failures, and warnings about things the install
  // uses) and how many warnings were about optional things that are not set
  // up.
  function doctorSummary(lines) {
    let passed = 0;
    let optional = 0;
    const look = [];
    for (const raw of lines || []) {
      const l = String(raw).trim();
      if (/^(✓|✔|\[ok\]|OK\b)/i.test(l)) passed++;
      else if (/^(✗|✘|⚠|!|\[warn|\[fail|\[error|WARN|FAIL|ERROR)/i.test(l)) {
        const text = l.replace(/^(✗|✘|⚠|!)\s*/, "");
        if (optionalLine.some((re) => re.test(text))) optional++;
        else look.push(quiet(text).replace(/\b[a-z]+(?:_[a-z]+)+\b/g, (w) => w.replace(/_/g, " ")));
      }
    }
    return { passed, look, optional };
  }

  // reportText is the full report for the details box: the agent's own
  // banner and its closing list of commands to type are left out, and so
  // are the warnings about optional things (the summary counts them).
  function reportText(lines) {
    const blocks = [];
    let cur = null;
    let skipping = false;
    for (const raw of lines || []) {
      const l = String(raw);
      if (/^[─━-]{8,}/.test(l.trim())) break;
      if (/^\s*[┌│└]/.test(l) || !l.trim()) continue;
      if (/^\s*◆/.test(l)) {
        cur = { head: quiet(l).trim(), body: [] };
        blocks.push(cur);
        skipping = false;
        continue;
      }
      if (/^\s*→/.test(l)) {
        if (!skipping && cur && !/^\s*→\s*Run /.test(l)) cur.body.push(quiet(l).trimEnd());
        continue;
      }
      const text = l.trim().replace(/^(✗|✘|⚠|!)\s*/, "");
      skipping = /^\s*(✗|✘|⚠|!)/.test(l) && optionalLine.some((re) => re.test(text));
      if (!skipping && cur) cur.body.push(quiet(l).trimEnd());
    }
    return blocks.filter((b) => b.body.length).map((b) => b.head + "\n" + b.body.join("\n")).join("\n\n");
  }

  // optionalLineText says how many optional things are not set up.
  function optionalText(n) {
    return n + " optional " + (n === 1 ? "item is" : "items are") + " not set up. That is fine unless you want them.";
  }

  // logTone is the color of one agent log line: w for warnings, e for errors.
  function logTone(line) {
    if (/\b(ERROR|CRITICAL|Traceback)\b/.test(line)) return "e";
    if (/\bWARN(ING)?\b/.test(line)) return "w";
    return "";
  }

  // liveLine says when a change reaches chats.
  function liveLine(what, on, applied) {
    const verb = on === undefined ? "changed" : on ? "on" : "off";
    return applied ? what + " is " + verb + ". Open chats use it from their next message."
      : what + " is " + verb + ". New chats use it.";
  }

  // bannerText is the update banner's line for an admin, or "" when nothing
  // is behind (and always "" for a member: they never get the status).
  function bannerText(me, st) {
    if (!me || !me.admin || !st) return "";
    if (st.latest) return "Talaria " + st.latest.version + " is out. This server runs " + st.current + ".";
    if ((st.agent || []).length) return "A new agent release is out (" + st.agent[0].latest + "). This server runs " + st.agent[0].running + ".";
    if ((st.computers || []).length) {
      const c = st.computers;
      return c.length === 1 ? c[0].name + " runs talaria " + c[0].version + ", and " + c[0].latest + " is out."
        : c.length + " computers run an older talaria. " + c[0].latest + " is out.";
    }
    return "";
  }

  // updateSteps are the steps to update an install of the given type.
  function updateSteps(install) {
    return ({
      compose: ["On the server, in the folder with compose.yaml:",
        "curl -fsSL https://github.com/USA-RedDragon/talaria/archive/refs/heads/main.tar.gz \\\n  | tar -xz --strip-components=3 talaria-main/deploy/compose\ndocker compose up -d --wait",
        "Your .env stays."],
      helm: ["Upgrade the release with the new chart:", "helm upgrade <release> oci://ghcr.io/usa-reddragon/charts/talaria --reuse-values", "Your values stay."],
      aio: ["Pull the new image and start the container again:", "docker pull ghcr.io/usa-reddragon/talaria-aio:latest\ndocker stop talaria && docker rm talaria\n# then run it again with the same docker run command", "Your data volume stays."],
      unraid: ["In Unraid, open Docker, click Talaria and choose Apply Update.", "", "Your settings stay."],
      truenas: ["In TrueNAS, open Apps, pick Talaria and choose Update (or redeploy the custom app with the new image).", "", "Your settings stay."],
    })[install] || ["Pull the new images and start Talaria again the way you installed it.", "", ""];
  }

  // zones lists time zones with the browser's own first.
  function zones(browser, all) {
    const list = (all || []).slice();
    if (!list.includes("UTC")) list.unshift("UTC");
    if (browser) {
      const i = list.indexOf(browser);
      if (i >= 0) list.splice(i, 1);
      list.unshift(browser);
    }
    return list;
  }

  // splitSkills puts skills in the order the lists show: on first, then by name.
  function splitSkills(skills, filter) {
    const f = String(filter || "").toLowerCase();
    return (skills || []).filter((s) => !f || s.name.toLowerCase().includes(f) || String(s.description || "").toLowerCase().includes(f))
      .sort((a, b) => (b.enabled - a.enabled) || (a.label || a.name).localeCompare(b.label || b.name));
  }

  const origin = { bundled: "Came with Talaria", hub: "Added from the catalog", agent: "Made by the agent", external: "From a shared folder" };

  // originText says where a skill came from; an imported one names the file
  // or the person it came from. No provenance: no words.
  function originText(s) {
    const p = (s && s.provenance) || "";
    if (p === "imported") return s.source ? "Imported from " + s.source : "Imported";
    return origin[p] || "";
  }

  const months = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
  // changedText is an ISO time as "2 Dec 2026, 14:07" in the browser's zone.
  function changedText(iso) {
    if (!iso) return "";
    const d = new Date(iso);
    if (isNaN(d.getTime())) return "";
    const two = (n) => String(n).padStart(2, "0");
    return d.getDate() + " " + months[d.getMonth()] + " " + d.getFullYear() + ", " + two(d.getHours()) + ":" + two(d.getMinutes());
  }

  // changedAgo is an ISO time in plain words for a list row: "changed 3 days
  // ago". now is the clock (a Date). Nothing when the time is missing, and a
  // time a little ahead of the clock reads as just now.
  function changedAgo(iso, now) {
    if (!iso) return "";
    const d = new Date(iso);
    if (isNaN(d.getTime())) return "";
    const secs = Math.floor(((now || new Date()).getTime() - d.getTime()) / 1000);
    const n = (v, unit) => "changed " + v + " " + unit + (v === 1 ? "" : "s") + " ago";
    if (secs < 60) return "changed just now";
    if (secs < 3600) return n(Math.floor(secs / 60), "minute");
    if (secs < 86400) return n(Math.floor(secs / 3600), "hour");
    const days = Math.floor(secs / 86400);
    if (days === 1) return "changed yesterday";
    if (days < 14) return n(days, "day");
    if (days < 60) return n(Math.floor(days / 7), "week");
    if (days < 365) return n(Math.floor(days / 30), "month");
    return "changed on " + d.getDate() + " " + months[d.getMonth()] + " " + d.getFullYear();
  }

  // usedText is how often the agent used a skill, "" when the count is unknown.
  function usedText(n) {
    if (n === undefined || n === null || !Number.isFinite(Number(n))) return "";
    n = Number(n);
    return n === 0 ? "Not yet" : n === 1 ? "Once" : n + " times";
  }

  function scopeText(scope, project) {
    return scope === "project" ? "Project: " + project : "Global (every chat)";
  }

  // groupFiles puts a skill's linked files under their top folder, folders by
  // name and files at the top level first; name is the path inside the folder.
  function groupFiles(files) {
    const by = new Map();
    for (const f of files || []) {
      const i = f.path.indexOf("/");
      const folder = i < 0 ? "" : f.path.slice(0, i);
      if (!by.has(folder)) by.set(folder, []);
      by.get(folder).push({ path: f.path, name: i < 0 ? f.path : f.path.slice(i + 1), script: !!f.script });
    }
    return [...by.keys()].sort().map((folder) => ({ folder, files: by.get(folder).sort((a, b) => a.path.localeCompare(b.path)) }));
  }

  // FM is a SKILL.md's front matter block: a first line "---", the block,
  // and a closing "---" line.
  const FM = /^---\r?\n([\s\S]*?)\r?\n---[ \t]*(?:\r?\n|$)/;
  const unquote = (v) => {
    const t = v.trim();
    if (t.length > 1 && t[0] === "\"" && t.endsWith("\"")) {
      try { return JSON.parse(t); } catch (_) { return t.slice(1, -1); }
    }
    if (t.length > 1 && t[0] === "'" && t.endsWith("'")) return t.slice(1, -1).replace(/''/g, "'");
    return t;
  };

  // readFrontMatter reads a SKILL.md's name and description and splits its
  // front matter (fm, without the --- lines) from the body.
  function readFrontMatter(text) {
    const s = String(text || "");
    const m = FM.exec(s);
    if (!m) return { found: false, name: "", description: "", fm: "", body: s };
    const fm = m[1].replace(/\r/g, "");
    const val = (k) => {
      const l = new RegExp("^" + k + ":(.*)$", "m").exec(fm);
      return l ? unquote(l[1]) : "";
    };
    return { found: true, name: val("name"), description: val("description"), fm, body: s.slice(m[0].length) };
  }

  // yamlValue quotes a value only when YAML needs it.
  const yamlValue = (v) => (/^[\w.,()/ -]*$/.test(v) && v === v.trim() && !/^[-?]/.test(v) ? v : JSON.stringify(v));

  // setFrontMatter writes fields (name, description) into a SKILL.md's front
  // matter, keeping every other line; text without one gets one.
  function setFrontMatter(text, fields) {
    const s = String(text || "");
    const m = FM.exec(s);
    const lines = m ? m[1].replace(/\r/g, "").split("\n") : [];
    for (const k of ["name", "description"]) {
      if (fields[k] === undefined) continue;
      const line = k + ": " + yamlValue(String(fields[k]));
      const i = lines.findIndex((l) => l.startsWith(k + ":"));
      if (i >= 0) lines[i] = line; else lines.push(line);
    }
    const head = "---\n" + lines.join("\n") + "\n---\n";
    if (m) return head + s.slice(m[0].length);
    return s ? head + "\n" + s : head;
  }

  // checkRows turns the validate answer's checks into list rows.
  function checkRows(checks) {
    return (checks || []).map((c) => c.status === "ok" ? { cls: "ok", mark: "\u2713", text: c.message }
      : c.status === "error" ? { cls: "no", mark: "\u2715", text: c.message } : { cls: "wn", mark: "!", text: c.message });
  }

  const plural = (n, one, many) => n + " " + (n === 1 ? one : many);

  // exportLine says what an exported file holds.
  function exportLine(files) {
    const fs = files || [];
    if (!fs.length) return "SKILL.md only, no linked files.";
    const sc = fs.filter((f) => f.script).length;
    return "SKILL.md and " + plural(fs.length, "linked file", "linked files") + (sc ? " (" + plural(sc, "script", "scripts") + ")" : "") + " in one file.";
  }

  // dispositionName is the file name a Content-Disposition header gives.
  function dispositionName(h) {
    const s = String(h || "");
    const star = /filename\*\s*=\s*[^']*'[^']*'([^;]+)/i.exec(s);
    if (star) {
      try { return decodeURIComponent(star[1].trim()); } catch (_) { /* fall back to filename= */ }
    }
    const m = /filename\s*=\s*(?:"([^"]*)"|([^;]+))/i.exec(s);
    return m ? (m[1] !== undefined ? m[1] : m[2].trim()) : "";
  }

  // codeLang is the file API's lang as a language of the vendored highlighter.
  const langs = { sh: "bash", bash: "bash", py: "python", js: "javascript", ts: "typescript", json: "json", yaml: "yaml", toml: "ini", md: "markdown" };
  function codeLang(lang) {
    return langs[lang] || "";
  }

  function isMarkdown(lang, path) {
    return lang === "md" || /\.md$/i.test(path || "");
  }

  function scriptTitle(n) {
    return "This skill contains " + plural(n, "script", "scripts");
  }

  // counted fixes a count the scan wrote as plural for one ("1 scripts to
  // read" says "1 script"); every other count stays as it is.
  const counted = (t) => String(t || "").replace(/\b1 (scripts|findings|files|issues|warnings)\b/g, (_, w) => "1 " + w.slice(0, -1));

  // safetyNote is the import scan's result as a tone, a title and a line.
  function safetyNote(scan, scripts) {
    if (!scan || !scan.policy) return { tone: "warn", title: "No safety result", text: "The check gave no answer. Do not install it." };
    if (scan.policy === "block") return { tone: "bad", title: "Not installable: the check found a problem", text: counted(scan.policy_reason || scan.summary) };
    const n = (scan.findings || []).length;
    if (scan.policy === "ask") {
      return { tone: "warn", title: "Safety check: look at this before installing", text: [scan.summary, scan.policy_reason].filter(Boolean).map((t) => counted(t).replace(/\.$/, "")).join(". ") };
    }
    if (n) return { tone: "good", title: "Safety check: " + plural(n, "finding", "findings"), text: (scan.summary ? counted(scan.summary).replace(/\.$/, "") + ". " : "") + "Result: allowed." };
    return { tone: "good", title: "Safety check: no findings",
      text: "Same scan as a catalog skill. Result: allowed" + (scripts ? ", with the " + (scripts === 1 ? "script" : "scripts") + " flagged." : ".") };
  }

  function create(ctx) {
    const { api, el } = ctx;
    const I = window.HubIcons;
    const enc = encodeURIComponent;

    function btn(cls, text, fn, icon) {
      const b = el("button", cls, "");
      b.type = "button";
      if (icon) b.append(I.icon(icon));
      b.append(text);
      if (fn) b.onclick = fn;
      return b;
    }

    function say(tone, title, lines, acts) {
      const box = el("div", "say " + tone);
      box.setAttribute("role", tone === "good" ? "status" : "alert");
      box.append(I.icon(tone === "good" ? "checkcircle" : tone === "lock" ? "lock" : "alert"));
      const body = el("div", "");
      const p = el("p", "");
      if (title) p.append(el("b", "", title));
      body.append(p);
      for (const l of lines || []) if (l) body.append(typeof l === "string" ? el("p", "", l) : l);
      if (acts && acts.length) {
        const row = el("div", "row");
        row.append(...acts);
        body.append(row);
      }
      box.append(body);
      return box;
    }

    function toggle(on, disabled, label) {
      const t = el("input", "toggle");
      t.type = "checkbox";
      t.setAttribute("role", "switch");
      t.checked = !!on;
      t.disabled = !!disabled;
      if (label) t.setAttribute("aria-label", label);
      return t;
    }

    // switchRow is a labeled switch; fn(on) saves and answers a line to show.
    function switchRow(title, small, on, opts) {
      const o = opts || {};
      const row = el("label", "switch");
      const g = el("span", "grow");
      g.append(el("b", "", title));
      if (small) g.append(el("small", "", small));
      if (o.dot) row.append(el("span", "dot " + o.dot));
      const t = toggle(on, o.disabled, title);
      row.append(g);
      if (o.extra) row.append(o.extra);
      row.append(t);
      return { row, t };
    }

    function seg(choices, cur, label, fn, disabled) {
      const box = el("div", "seg");
      box.setAttribute("role", "group");
      box.setAttribute("aria-label", label);
      for (const [v, text] of choices) {
        const b = btn("", text, null);
        b.setAttribute("aria-pressed", String(v === cur));
        b.disabled = !!disabled;
        b.onclick = () => {
          box.querySelectorAll("button").forEach((x) => x.setAttribute("aria-pressed", String(x === b)));
          fn(v);
        };
        box.append(b);
      }
      return box;
    }

    function waitLine(text) {
      const w = el("span", "wait");
      w.append(el("span", "spin"), text);
      return w;
    }

    function shared() {
      const s = el("span", "shared");
      s.append(I.icon("users"), "Applies to everyone on this server");
      return s;
    }

    function lockLine() {
      const p = el("p", "lockline");
      p.append(I.icon("lock"), lockText);
      return p;
    }

    const backends = () => (ctx.me().agent_admin_backends || []);
    let chosen = "";
    function backend() {
      const bs = backends();
      if (!bs.includes(chosen)) chosen = bs.includes(ctx.me().default_backend) ? ctx.me().default_backend : bs[0] || "";
      return chosen;
    }
    const base = (b) => "/api/agent/" + enc(b || backend());
    // shareBackend is the agent that takes a skill shared with the user: the
    // one chosen in Skills and tools for an agent admin, else one of the
    // user's own agents.
    function shareBackend() {
      const me = ctx.me();
      if (me.agent_admin) return backend();
      const bs = me.skill_share_backends || [];
      return bs.includes(me.default_backend) ? me.default_backend : bs[0] || "";
    }

    function head(p, title, hint, withBackend, redraw) {
      p.replaceChildren(el("h2", "", title));
      if (hint) p.append(el("p", "hint", hint));
      if (withBackend && backends().length > 1) {
        const sel = el("select", "f");
        sel.setAttribute("aria-label", "Agent server");
        for (const b of backends()) {
          const o = el("option", "", b);
          o.value = b;
          o.selected = b === backend();
          sel.append(o);
        }
        sel.onchange = () => { chosen = sel.value; redraw(); };
        p.append(sel);
      }
    }

    // ---- Settings > Agent ----
    async function agentPane(p) {
      head(p, "Agent", "How the agent behaves for every chat on this server.", true, () => agentPane(p));
      p.append(shared());
      const wait = waitLine("Loading");
      p.append(wait);
      let st;
      try {
        st = await api("GET", base() + "/settings");
      } catch (e) {
        wait.replaceWith(say("bad", "Could not load the agent's settings.", [e.message]));
        return;
      }
      wait.remove();
      const locked = (k) => (st.locked || []).includes(k);
      const note = (box, el2) => { box.querySelector(".say")?.remove(); if (el2) box.append(el2); };

      // Personality
      const ps = el("div", "field");
      ps.append(el("span", "", "Personality"));
      const ta = el("textarea", "f");
      ta.value = st.soul || "";
      ta.rows = 6;
      ta.setAttribute("aria-label", "Personality");
      ta.disabled = locked("soul");
      ps.append(ta, el("small", "", "What the agent is told about itself in every chat."));
      const pacts = el("div", "acts");
      const saveSoul = async (content) => {
        note(ps);
        try {
          const r = await api("PUT", base() + "/soul", { content });
          ta.value = content || st.soul_default || "";
          note(ps, say("good", liveLine("The personality", undefined, r.applied_live)));
        } catch (e) { note(ps, say("bad", "Not saved.", [e.message])); }
      };
      pacts.append(btn("primary", "Save", () => saveSoul(ta.value)), btn("ghost", "Reset to Talaria's default", () => saveSoul("")));
      if (locked("soul")) ps.append(lockLine()); else ps.append(pacts);
      p.append(ps);

      // Before risky commands
      const ap = el("div", "field");
      ap.append(el("span", "", "Before risky commands"));
      ap.append(seg(modes, st.approvals_mode, "Before risky commands", async (v) => {
        note(ap);
        try {
          await api("PUT", base() + "/settings", { approvals_mode: v });
          note(ap, say("good", "Saved. It applies to the next command in every chat."));
        } catch (e) { note(ap, say("bad", "Not saved.", [e.message])); }
      }, locked("approvals.mode")));
      ap.append(el("small", "", "Risky means things like deleting files or changing the system. You answer in the chat or in a notification."));
      if (locked("approvals.mode")) ap.append(lockLine());
      p.append(ap);

      // Long chats
      const lc = el("div", "field");
      lc.append(el("span", "", "Long chats"));
      const sw = switchRow("Summarize older messages when a chat gets long", "Keeps long chats working. The agent writes a short summary and drops the details it summarized.",
        st.compression_enabled, { disabled: locked("compression.enabled") });
      const th = el("div", "field");
      const thLab = el("span", "title", "Summarize older messages when the chat is this full");
      thLab.id = "sum-label";
      const srow = el("div", "slider-row");
      const rg = el("input", "range");
      rg.type = "range";
      rg.id = "sum-range";
      rg.min = String(sumMin); rg.max = String(sumMax); rg.step = String(sumStep);
      rg.value = String(snapPercent(st.compression_threshold));
      rg.disabled = locked("compression.threshold");
      rg.setAttribute("aria-labelledby", "sum-label");
      const out = el("output", "val", "");
      out.id = "sum-value";
      out.setAttribute("for", "sum-range");
      srow.append(rg, out);
      const sends = el("div", "ends");
      sends.append(el("span", "", sumMin + "%"), el("span", "def", "Default " + sumDefault + "%"), el("span", "", sumMax + "%"));
      const sHint = el("small", "", "Lower keeps chats faster and cheaper; higher keeps more detail before summarizing.");
      const sFloor = el("small", "floor", "");
      sFloor.id = "sum-floor";
      sFloor.hidden = true;
      let winInfo = null;
      let savedPct = Number(rg.value);
      const paint = () => {
        const v = Number(rg.value);
        out.textContent = v + "%";
        rg.style.setProperty("--fill", ((v - sumMin) / (sumMax - sumMin) * 100) + "%");
        rg.setAttribute("aria-valuetext", v + " percent");
        const line = floorLine(winInfo, v);
        sFloor.textContent = line;
        sFloor.hidden = !line;
      };
      paint();
      // The value shows while dragging; it is saved once, on release.
      rg.addEventListener("input", paint);
      // Saves go one at a time, in the order they were made: PUTs sent together
      // can land out of order, and then the last to arrive, not the last
      // chosen, would be the value kept.
      let saves = Promise.resolve();
      let waiting = 0;
      rg.addEventListener("change", () => {
        const v = Number(rg.value);
        note(lc);
        waiting++;
        saves = saves.then(async () => {
          try {
            await api("PUT", base() + "/settings", { compression_threshold: v / 100 });
            savedPct = v;
            if (waiting === 1) note(lc, say("good", "Saved. New chats use it."));
          } catch (e) {
            if (waiting === 1) {
              rg.value = String(savedPct);
              paint();
              note(lc, say("bad", "Not saved.", [e.message]));
            }
          } finally { waiting--; }
        });
      });
      th.append(thLab, srow, sends, sHint, sFloor);
      // The model's window is a hint only: no line when it cannot be read.
      api("GET", "/api/models/" + enc(backend()) + "/info").then((i) => { winInfo = i; paint(); }, () => {});
      th.hidden = !st.compression_enabled;
      sw.t.onchange = async () => {
        note(lc);
        th.hidden = !sw.t.checked;
        try { await api("PUT", base() + "/settings", { compression_enabled: sw.t.checked }); note(lc, say("good", "Saved. New chats use it.")); } catch (e) { sw.t.checked = !sw.t.checked; note(lc, say("bad", "Not saved.", [e.message])); }
      };
      lc.append(sw.row, th);
      if (locked("compression.enabled") || locked("compression.threshold")) lc.append(lockLine());
      p.append(lc);

      // Time zone
      const tz = el("div", "field");
      tz.append(el("span", "", "Time zone"));
      const browser = Intl.DateTimeFormat().resolvedOptions().timeZone;
      const all = typeof Intl.supportedValuesOf === "function" ? Intl.supportedValuesOf("timeZone") : [];
      const sel = el("select", "f");
      sel.setAttribute("aria-label", "Time zone");
      const list = zones(browser, all);
      if (st.timezone && !list.includes(st.timezone)) list.unshift(st.timezone);
      for (const z of list) {
        const o = el("option", "", z === browser ? z + " (this browser)" : z);
        o.value = z;
        o.selected = z === (st.timezone || browser);
        sel.append(o);
      }
      sel.disabled = locked("timezone");
      const row = el("div", "row2");
      row.append(sel);
      if (!locked("timezone")) row.append(btn("primary", "Save", async () => {
        note(tz);
        try { await api("PUT", base() + "/settings", { timezone: sel.value }); note(tz, say("good", "Saved. Scheduled jobs and the agent's clock use it.")); } catch (e) { note(tz, say("bad", "Not saved.", [e.message])); }
      }));
      tz.append(row, el("small", "", st.timezone ? "For scheduled jobs and the agent's clock." : "For scheduled jobs and the agent's clock. Not picked yet: the server's own zone applies."));
      if (locked("timezone")) tz.append(lockLine());
      p.append(tz);
    }

    // ---- Settings > Skills and tools ----
    let toolsTab = "skills";
    async function toolsPane(p) {
      head(p, "Skills and tools", "", true, () => toolsPane(p));
      p.append(seg([["skills", "Skills"], ["tools", "Tools"], ["connections", "Connections"]], toolsTab, "Part", (v) => { toolsTab = v; toolsPane(p); }));
      const box = el("div", "tpart");
      p.append(box);
      if (toolsTab === "skills") return skillsPart(box);
      if (toolsTab === "tools") return toolsetsPart(box);
      return connectionsPart(box);
    }

    function result(box, el2) {
      box.querySelector(":scope > .say")?.remove();
      // Right under the hint: a skills list is long, and a line at its end is out of sight
      if (el2) box.querySelector(":scope > .hint").after(el2);
    }

    // ---- Settings > Skills and tools > Skills ----
    // The Skills tab is a list. A skill, Add a skill, Import and Share each
    // replace the pane with a page of their own (.skv) with a way back.
    const projQ = (ref, sep) => (ref && ref.project ? sep + "project=" + enc(ref.project) : "");
    const fileName = (path) => String(path).split("/").pop();
    const doneLine = (name, live) => name + " is added." + (live ? " Open chats can use it from their next message." : " New chats can use it.");

    function page(p) {
      const v = el("div", "skv");
      p.replaceChildren(v);
      const sc = p.closest(".set-panes");
      if (sc) sc.scrollTop = 0;
      return v;
    }

    function backBtn(label, fn) {
      return btn("ghost back", "\u2190 " + label, fn);
    }

    async function toList(p, note) {
      toolsTab = "skills";
      await toolsPane(p);
      if (note) result(p.querySelector(".tpart"), note);
    }

    function fld(label, input) {
      const f = el("div", "fld");
      const l = el("label", "", label);
      input.id = input.id || "sk-" + Math.random().toString(36).slice(2, 9);
      l.htmlFor = input.id;
      f.append(l, input);
      return f;
    }

    function chev() {
      const s = I.icon("chevright");
      s.setAttribute("class", "chev");
      return s;
    }

    // filetree lists what a skill holds, SKILL.md first, scripts flagged.
    function filetree(files) {
      const ul = el("ul", "filetree");
      ul.append(el("li", "", "SKILL.md"));
      for (const f of [...(files || [])].sort((a, b) => a.path.localeCompare(b.path))) {
        const li = el("li", f.script ? "sc" : "", f.path);
        if (f.script) li.append(" ", el("span", "tag", "runs commands"));
        ul.append(li);
      }
      return ul;
    }

    // scriptWarn lists a skill's scripts, each with a Read switch that shows
    // it; read(path) loads a script the list has no text of.
    function scriptWarn(scripts, read, when) {
      const ul = el("ul", "");
      for (const s of scripts) {
        const li = el("li", "");
        li.append(el("code", "", s.path), s.lines ? " (" + s.lines + (s.lines === 1 ? " line)" : " lines)") : "", " ");
        let shown = null;
        const rb = btn("ghost rd", "Read", async () => {
          if (shown) {
            shown.remove();
            shown = null;
            rb.textContent = "Read";
            rb.setAttribute("aria-expanded", "false");
            return;
          }
          rb.textContent = "Hide";
          rb.setAttribute("aria-expanded", "true");
          shown = waitLine("Loading");
          li.append(shown);
          let text;
          try {
            text = typeof s.content === "string" ? s.content : await read(s.path);
          } catch (e) {
            const err = el("p", "err", e.message);
            shown.replaceWith(err);
            shown = err;
            return;
          }
          const ext = (/\.([a-z]+)$/i.exec(s.path) || [])[1] || "";
          const cb = window.hubMarkdown.codeBlock(codeLang(ext.toLowerCase()), text);
          shown.replaceWith(cb);
          shown = cb;
        });
        rb.setAttribute("aria-expanded", "false");
        rb.setAttribute("aria-label", "Read " + s.path);
        li.append(rb);
        ul.append(li);
      }
      return say("warn", scriptTitle(scripts.length), ["A script can run commands on the agent's computer when the skill uses it. Read it " + when + ".", ul]);
    }

    // previewNotes are the lines under an import preview: a name already in
    // use and the safety scan's result.
    function previewNotes(r) {
      const out = [];
      if (r.exists) out.push(say("warn", "A skill named " + r.name + " is already installed.", ["Installing it again in the same place is refused. Delete the other one first, or pick a project."]));
      const n = safetyNote(r.scan, (r.scripts || []).length);
      const lines = [n.text];
      const fs = (r.scan && r.scan.findings) || [];
      if (fs.length) {
        const ul = el("ul", "");
        for (const f of fs.slice(0, 20)) ul.append(el("li", "", f.severity + ": " + f.description + (f.file ? " (" + f.file + (f.line ? ":" + f.line : "") + ")" : "")));
        lines.push(ul);
      }
      out.push(say(n.tone, n.title, lines));
      return out;
    }

    // scopeSelect picks Global or one of the backend's projects; fixed shows
    // the one scope a skill being edited has.
    function scopeSelect(fixed) {
      const sel = el("select", "");
      const names = {};
      const add = (v, t) => {
        const o = el("option", "", t);
        o.value = v;
        sel.append(o);
      };
      if (fixed) {
        add(fixed.scope === "project" ? fixed.project : "", scopeText(fixed.scope, fixed.projectName || fixed.project));
        sel.disabled = true;
      } else {
        add("", scopeText("global"));
        api("GET", "/api/memory/" + enc(backend()) + "/projects").then((ps) => {
          for (const x of ps || []) {
            names[x.id] = x.name || x.identity;
            add(x.id, scopeText("project", names[x.id]));
          }
        }, () => {});
      }
      return { sel, val: () => ({ scope: sel.value ? "project" : "global", project: sel.value, projectName: names[sel.value] || (fixed && fixed.projectName) || "" }) };
    }

    // download saves a file the hub answers with, under the name it gives.
    async function download(path, fallback) {
      const r = await fetch(path, { credentials: "same-origin" });
      if (!r.ok) {
        let msg = r.statusText;
        try { msg = (await r.json()).error || msg; } catch (_) { /* not JSON */ }
        throw new Error(msg);
      }
      const name = dispositionName(r.headers.get("Content-Disposition")) || fallback;
      const url = URL.createObjectURL(await r.blob());
      const a = document.createElement("a");
      a.href = url;
      a.download = name;
      document.body.append(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 10000);
      return name;
    }

    async function skillsPart(box) {
      const p = box.closest(".set-pane");
      box.append(el("p", "hint", "Skills are instructions the agent loads when a task needs them. Off: the agent does not see it. Tap a skill to read it."));
      const filter = el("input");
      filter.type = "search";
      filter.placeholder = "Find a skill";
      filter.setAttribute("aria-label", "Find a skill");
      const acts = el("div", "acts");
      acts.append(btn("", "Add a skill", () => addPage(p, "write"), "plus"), btn("", "Import", () => importPage(p)), filter);
      const inbox = el("section", "skinbox");
      inbox.hidden = true;
      const list = el("div", "skgroups");
      box.append(acts, inbox, list);
      let skills;
      try {
        skills = await api("GET", base() + "/skills");
      } catch (e) {
        list.replaceWith(say("bad", "Could not load the skills.", [e.message]));
        return;
      }
      // Skills that live in a project come from the project-memory plugin. A server
      // without it has none, and says so with a 404; any other failure is shown.
      const [{ groups, errs }] = await Promise.all([projectSkillGroups(backend()), sharesPart(p, inbox)]);
      const toggleFor = (s, sn) => {
        const t = toggle(s.enabled, false, sn);
        t.onchange = async () => {
          t.disabled = true;
          try {
            const a = await api("PUT", base() + "/skills/" + enc(s.name), { enabled: t.checked });
            s.enabled = t.checked;
            result(box, say("good", liveLine(sn, t.checked, a.applied_live)));
          } catch (e) { t.checked = !t.checked; result(box, say("bad", sn + " was not changed.", [e.message])); }
          t.disabled = false;
        };
        return t;
      };
      // row opens the skill from anywhere but its switch.
      const row = (s, sn, ref) => {
        const r = el("div", "");
        const tx = el("span", "tx go");
        const o = originText(s);
        const sub = el("span", "", (s.description || "") + (o ? (s.description ? " \u00b7 " : "") + o : ""));
        const ago = changedAgo(s.last_changed);
        if (ago) {
          const when = el("span", "when", ago);
          when.title = changedText(s.last_changed);
          sub.append(sub.textContent ? " \u00b7 " : "", when);
        }
        tx.append(el("b", "", sn), sub);
        tx.setAttribute("role", "link");
        tx.tabIndex = 0;
        const open = () => skillPage(p, ref);
        tx.onkeydown = (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); open(); } };
        r.onclick = (e) => { if (!e.target.closest("input, button")) open(); };
        r.append(tx, toggleFor(s, sn), chev());
        return r;
      };
      const group = (title, count, hint, cls) => {
        const g = el("section", "skgroup");
        const h = el("div", "skhead");
        h.append(el("h3", "", title), el("span", cls ? "skpill " + cls : "skpill", String(count)));
        g.append(h);
        if (hint) g.append(el("p", "hint", hint));
        const rows = el("div", "lst");
        g.append(rows);
        return { g, rows };
      };
      const draw = () => {
        list.replaceChildren();
        const mine = splitSkills(skills, filter.value);
        const gl = group("Global", filter.value ? mine.length + " of " + skills.length : skills.length, "Apply in every chat.", "");
        for (const s of mine) gl.rows.append(row(s, s.label || s.name, { name: s.name, label: s.label || s.name }));
        if (!mine.length) gl.rows.append(el("p", "none", filter.value ? "No global skill matches." : "No global skills yet."));
        list.append(gl.g);
        for (const pg of groups) {
          const ps = splitSkills(pg.skills, filter.value);
          if (filter.value && !ps.length && !pg.err) continue;
          const pr = pg.project;
          const pn = pr.name || pr.identity;
          const g = group("Project: " + pn, filter.value ? ps.length + " of " + pg.skills.length : pg.skills.length, "Only in chats bound to " + pr.identity + ".", "proj");
          g.g.dataset.project = pr.id;
          if (pg.err) g.rows.append(say("bad", "Could not load the skills of this project.", [pg.err]));
          for (const s of ps) g.rows.append(row(s, s.name, { name: s.name, label: s.name, project: pr.id, projectName: pn }));
          list.append(g.g);
        }
        for (const e of errs) list.append(say("bad", e));
      };
      filter.oninput = draw;
      draw();
    }

    // projectSkillGroups lists the skills of each project that has some, for the groups under Global.
    async function projectSkillGroups(b) {
      let ps;
      try {
        ps = await api("GET", "/api/memory/" + enc(b) + "/projects");
      } catch (e) {
        return { groups: [], errs: e.status === 404 ? [] : ["Could not load the projects: " + e.message] };
      }
      const groups = await Promise.all(ps.filter((p) => p.skills > 0).map(async (p) => {
        try {
          return { project: p, skills: (await api("GET", "/api/memory/" + enc(b) + "/projects/" + enc(p.id) + "/skills")).skills };
        } catch (e) {
          return { project: p, skills: [], err: e.message };
        }
      }));
      return { groups, errs: [] };
    }

    // ---- Settings > Skills: for a person who is no agent admin, only the skills shared with them ----
    async function sharedPane(p, note) {
      p.replaceChildren(el("h2", "", "Skills"));
      p.append(el("p", "hint", "Skills other people on this hub shared with you. Each one is checked first and installs in your own agent, off until you turn it on."));
      const box = el("section", "skinbox");
      box.hidden = true;
      p.append(box);
      if (note) p.append(note);
      await sharesPart(p, box);
      if (box.hidden && !note) p.append(el("p", "none", "Nothing is waiting for you."));
    }

    // ---- Skills other people on this hub shared with me ----
    async function sharesPart(p, box) {
      if (!ctx.me().skill_shares) return;
      let list;
      try {
        list = await api("GET", "/api/skill-shares");
      } catch (e) {
        if (e.status === 404) return;
        box.hidden = false;
        box.replaceChildren(say("bad", "Could not load the skills shared with you.", [e.message]));
        return;
      }
      drawShares(p, box, list || []);
    }

    function drawShares(p, box, list) {
      box.replaceChildren();
      box.hidden = !list.length;
      if (!list.length) return;
      const h = el("div", "pend");
      h.append(el("b", "", "Shared with you"), el("span", "badge", list.length + " pending"));
      box.append(h);
      for (const sh of list) box.append(shareCard(p, box, list, sh));
      const after = el("span", "");
      if (list.length === 1) {
        after.append("It appears in your Global list as ", el("b", "", (list[0].label || list[0].name) + " \u00b7 Imported from " + list[0].from), ", off until you turn it on.");
      } else {
        after.append("Each appears in your Global list as Imported from its sender, off until you turn it on.");
      }
      box.append(say("good", "After Accept", [after]));
    }

    function shareCard(p, box, list, sh) {
      const label = sh.label || sh.name;
      const c = el("div", "card incoming");
      const h4 = el("h4", "", label + " ");
      h4.append(el("span", "skpill", "from " + sh.from));
      c.append(h4);
      if (sh.description) c.append(el("div", "hint", sh.description));
      if (sh.note) c.append(el("p", "snote", "\u201c" + sh.note + "\u201d"));
      c.append(filetree(sh.files));
      if ((sh.scripts || []).length) c.append(scriptWarn(sh.scripts, null, "before installing"));
      const out = el("div", "");
      const acts = el("div", "acts");
      let token = "";
      const busy = (on) => acts.querySelectorAll("button").forEach((b) => { b.disabled = on; });
      const accept = btn("primary", "Accept and install", async () => {
        busy(true);
        out.replaceChildren(waitLine("Installing"));
        try {
          // The hub previews and scans the stored share again itself; a
          // preview shown here is only for reading.
          await api("POST", "/api/skill-shares/" + enc(sh.id) + "/accept", { backend: shareBackend(), scope: "global", project: "" });
          if (token) api("POST", base(shareBackend()) + "/skills/import/discard", { token }).catch(() => {});
          const done = say("good", label + " is installed. It is off until you turn it on.", []);
          if (ctx.me().agent_admin) await toList(p, done);
          else await sharedPane(p, done);
        } catch (e) { out.replaceChildren(say("bad", label + " was not installed.", [e.message])); busy(false); }
      });
      const preview = btn("", "Preview", async () => {
        busy(true);
        out.replaceChildren(waitLine("Checking"));
        try {
          const r = await api("POST", "/api/skill-shares/" + enc(sh.id) + "/preview", { backend: shareBackend() });
          token = r.token || "";
          out.replaceChildren(...previewNotes(r));
          busy(false);
          accept.disabled = (r.scan || {}).policy === "block";
        } catch (e) { out.replaceChildren(say("bad", "Could not check it.", [e.message])); busy(false); }
      });
      const decline = btn("ghost", "Decline", async () => {
        busy(true);
        try {
          await api("POST", "/api/skill-shares/" + enc(sh.id) + "/decline");
          if (token) api("POST", base(shareBackend()) + "/skills/import/discard", { token }).catch(() => {});
          list.splice(list.indexOf(sh), 1);
          drawShares(p, box, list);
        } catch (e) { out.replaceChildren(say("bad", "Not declined.", [e.message])); busy(false); }
      });
      acts.append(accept, preview, decline);
      c.append(out, acts);
      return c;
    }

    // ---- One skill: its details, files and SKILL.md ----
    async function skillPage(p, ref, note) {
      const v = page(p);
      v.append(backBtn("Skills", () => toList(p)));
      const wait = waitLine("Loading");
      v.append(wait);
      let d;
      try {
        d = await api("GET", base() + "/skills/" + enc(ref.name) + projQ(ref, "?"));
      } catch (e) {
        wait.replaceWith(say("bad", "Could not load the skill.", [e.message]));
        return;
      }
      wait.remove();
      const label = ref.label || d.label || d.name;
      const proj = d.scope === "project";
      const projRef = { ...ref, project: ref.project || d.project };
      const t = el("div", "title");
      t.append(el("h2", "", label), el("span", proj ? "skpill proj" : "skpill", proj ? "Project" : "Global"), el("span", "skpill", d.enabled ? "on" : "off"));
      v.append(t);
      if (d.description) v.append(el("p", "desc", d.description));
      const meta = el("dl", "meta");
      for (const [k, val, cls] of [["Origin", originText(d)], ["Scope", scopeText(d.scope, ref.projectName || d.project)], ["Last changed", changedText(d.last_changed)],
        ["Used", usedText(d.usage)], ["Category", d.category || ""], ["Path", d.path || "", "mono"]]) {
        if (val) meta.append(el("dt", "", k), el("dd", cls || "", val));
      }
      v.append(meta);

      let cur = { path: "SKILL.md", content: d.content || "" };
      const bar = el("div", "skbar");
      const copy = btn("", "Copy SKILL.md", async () => {
        try { await navigator.clipboard.writeText(cur.content); copy.textContent = "Copied"; } catch (_) { copy.textContent = "Could not copy"; }
        setTimeout(() => { copy.textContent = "Copy " + fileName(cur.path); }, 1500);
      });
      const expRow = el("div", "skbar exp");
      expRow.hidden = true;
      const exp = el("div", "");
      if (note) exp.append(note);
      const doExport = async (fmt) => {
        exp.replaceChildren(waitLine("Exporting"));
        try {
          const name = await download(base() + "/skills/" + enc(d.name) + "/export?format=" + fmt + projQ(projRef, "&"), d.name + (fmt === "zip" ? ".zip" : ".skill.md"));
          expRow.hidden = true;
          expBtn.setAttribute("aria-expanded", "false");
          exp.replaceChildren(say("good", "Exported " + name, [exportLine(d.files) + " Origin is not included; whoever imports it sees where it came from."]));
        } catch (e) { exp.replaceChildren(say("bad", "Not exported.", [e.message])); }
      };
      expRow.append(el("span", "hint", "Export as"), btn("", ".zip", () => doExport("zip")), btn("", ".skill.md", () => doExport("skill.md")));
      const expBtn = btn("", "Export", () => {
        expRow.hidden = !expRow.hidden;
        expBtn.setAttribute("aria-expanded", String(!expRow.hidden));
      });
      expBtn.setAttribute("aria-expanded", "false");
      bar.append(copy, expBtn);
      if (!proj && ctx.me().skill_shares) bar.append(btn("", "Share with a user", () => sharePage(p, d, { ...ref, label })));
      if (d.editable) bar.append(btn("", "Edit", () => editPage(p, d, { ...projRef, label })));
      const conf = el("div", "");
      if (d.deletable || proj) {
        bar.append(btn("ghost del", "Delete", () => {
          if (conf.firstChild) return;
          exp.replaceChildren();
          const yes = btn("danger", "Delete", async () => {
            yes.disabled = true;
            no.disabled = true;
            try {
              if (proj) {
                await api("DELETE", "/api/memory/" + enc(backend()) + "/projects/" + enc(projRef.project) + "/skills/" + enc(d.name));
              } else {
                const a = await api("DELETE", base() + "/skills/" + enc(d.name));
                if (a && a.ok === false) throw new Error((a.lines || []).slice(-1)[0] || "The agent could not delete it.");
              }
              await toList(p, say("good", label + " is deleted.", []));
            } catch (e) { conf.replaceChildren(say("bad", label + " was not deleted.", [e.message])); }
          });
          const no = btn("", "Cancel", () => conf.replaceChildren());
          const why = d.provenance === "hub" ? "Removes the skill the agent installed from the catalog. Open chats lose it from their next message."
            : proj ? "Removes it from the project. Chats bound to the project lose it from their next message."
              : "The agent will no longer have it. Open chats lose it from their next message. Export it first if unsure.";
          conf.append(say("bad", "Delete " + label + "?", [why], [yes, no]));
        }));
      }
      v.append(bar, expRow, conf, exp);

      // The files: SKILL.md, then the linked files by folder.
      const files = el("div", "files");
      files.setAttribute("role", "group");
      files.setAttribute("aria-label", "Files");
      const doc = el("div", "doc");
      const cache = { "SKILL.md": { path: "SKILL.md", content: d.content || "", lang: "md" } };
      const chips = [];
      let want = "SKILL.md";
      const show = async (path) => {
        want = path;
        chips.forEach((b) => b.setAttribute("aria-pressed", String(b.dataset.path === path)));
        copy.textContent = "Copy " + fileName(path);
        let f = cache[path];
        if (!f) {
          drawDoc(doc, path, null);
          copy.disabled = true;
          try {
            f = cache[path] = await api("GET", base() + "/skills/" + enc(d.name) + "/file?path=" + enc(path) + projQ(projRef, "&"));
          } catch (e) {
            if (want === path) doc.append(say("bad", "Could not load " + path + ".", [e.message]));
            return;
          }
          if (want !== path) return;
          doc.lastChild.remove();
        }
        cur = { path, content: f.content || "" };
        copy.disabled = !!f.binary;
        drawDoc(doc, path, f);
      };
      const chip = (path, text, script) => {
        const b = btn("", text, () => show(path));
        if (script) b.append(el("span", "tag", "script"));
        b.dataset.path = path;
        b.setAttribute("aria-pressed", String(path === "SKILL.md"));
        if (text !== path) b.setAttribute("aria-label", path + (script ? ", script" : ""));
        chips.push(b);
        return b;
      };
      files.append(chip("SKILL.md", "SKILL.md"));
      for (const g of groupFiles(d.files)) {
        if (g.folder) files.append(el("span", "grp", g.folder));
        for (const f of g.files) files.append(chip(f.path, f.name, f.script));
      }
      drawDoc(doc, "SKILL.md", cache["SKILL.md"]);
      v.append(files, doc);
    }

    // drawDoc shows one file of a skill, read-only: Markdown rendered with
    // its front matter as a block of its own, any other text highlighted.
    function drawDoc(doc, path, f) {
      const head = el("div", "path");
      head.append(el("span", "", path), el("span", "", "read-only"));
      doc.replaceChildren(head);
      if (!f) { doc.append(waitLine("Loading")); return; }
      if (f.binary) { doc.append(el("p", "hint", "This file is not text, or too large to show here.")); return; }
      const M = window.hubMarkdown;
      if (isMarkdown(f.lang, path)) {
        const fm = readFrontMatter(f.content);
        if (fm.found) {
          const cb = M.codeBlock("yaml", fm.fm);
          cb.classList.add("fm");
          doc.append(cb);
        }
        const body = el("div", "md");
        M.render(body, fm.found ? fm.body : f.content || "");
        doc.append(body);
      } else {
        doc.append(M.codeBlock(codeLang(f.lang), f.content || ""));
      }
    }

    // ---- The editor: Write it, Describe it and Edit ----
    // o: content, name, editing (the name of the skill being edited), scope,
    // project, projectName, banner, cancel(), saved(ref, note).
    function editor(v, o) {
      const name = el("input");
      name.type = "text";
      name.autocomplete = "off";
      name.spellcheck = false;
      const desc = el("input");
      desc.type = "text";
      const ta = el("textarea", "");
      ta.rows = 11;
      ta.spellcheck = false;
      ta.value = o.content || "";
      ta.placeholder = "---\nname: my-skill\ndescription: Use when ...\n---\n\n# My skill\n";
      const fm0 = readFrontMatter(ta.value);
      name.value = o.editing || o.name || fm0.name;
      desc.value = fm0.description;
      name.disabled = !!o.editing;
      const scope = scopeSelect(o.editing ? { scope: o.scope, project: o.project, projectName: o.projectName } : null);
      const two = el("div", "two");
      two.append(fld("Name", name), fld("Scope", scope.sel));
      const tf = fld("SKILL.md", ta);
      const checks = el("ul", "checks");
      checks.setAttribute("aria-live", "polite");
      checks.setAttribute("aria-label", "Checks");
      const out = el("div", "");
      const save = btn("primary", "Save skill", null);
      const acts = el("div", "acts");
      acts.append(save, btn("ghost", "Cancel", o.cancel));
      if (o.banner) v.append(o.banner);
      v.append(two, fld("Description", desc), tf, checks, out, acts);

      let seq = 0;
      let timer = 0;
      const check = async () => {
        clearTimeout(timer);
        const my = ++seq;
        if (!ta.value.trim()) { checks.replaceChildren(); save.disabled = true; return; }
        const sv = scope.val();
        const body = { name: (o.editing || name.value).trim(), content: ta.value, scope: sv.scope, project: sv.project };
        if (o.editing) body.editing = o.editing;
        try {
          const r = await api("POST", base() + "/skills/validate", body);
          if (my !== seq) return;
          checks.replaceChildren(...checkRows(r.checks).map((c) => {
            const li = el("li", "");
            li.append(el("span", c.cls, c.mark), el("span", "", c.text));
            return li;
          }));
          save.disabled = !r.ok;
        } catch (e) {
          if (my !== seq) return;
          // A refusal (such as a name the hub does not take) is a failed
          // check; when the check itself could not run, Save stays open.
          const refused = e.status >= 400 && e.status < 500;
          const li = el("li", "");
          li.append(el("span", refused ? "no" : "wn", refused ? "\u2715" : "!"), el("span", "", refused ? e.message : "Could not check it: " + e.message));
          checks.replaceChildren(li);
          save.disabled = refused;
        }
      };
      const later = () => { clearTimeout(timer); timer = setTimeout(check, 400); };
      name.oninput = () => { ta.value = setFrontMatter(ta.value, { name: name.value.trim() }); later(); };
      desc.oninput = () => { ta.value = setFrontMatter(ta.value, { description: desc.value }); later(); };
      ta.oninput = () => {
        const f = readFrontMatter(ta.value);
        if (!o.editing) name.value = f.name;
        desc.value = f.description;
        later();
      };
      scope.sel.onchange = later;
      check();

      save.onclick = async () => {
        clearTimeout(timer);
        save.disabled = true;
        out.replaceChildren();
        const sv = scope.val();
        const nm = (o.editing || name.value).trim();
        try {
          const a = o.editing
            ? await api("PUT", base() + "/skills/" + enc(nm) + "/content", { content: ta.value, project: sv.project })
            : await api("POST", base() + "/skills", { name: nm, content: ta.value, category: "", scope: sv.scope, project: sv.project });
          const live = !!(a && a.applied_live);
          await o.saved({ name: nm, project: sv.project, projectName: sv.projectName },
            say("good", o.editing ? "Saved. " + (live ? "Open chats use it from their next message." : "New chats use it.") : doneLine(nm, live), []));
        } catch (e) { out.replaceChildren(say("bad", "Not saved.", [e.message])); save.disabled = false; }
      };
    }

    function editPage(p, d, ref) {
      const v = page(p);
      const label = ref.label || d.name;
      v.append(backBtn(label, () => skillPage(p, ref)), el("h2", "ph", "Edit " + label),
        el("p", "hint", "Change the SKILL.md. The check updates as you type."));
      editor(v, { content: d.content, editing: d.name, scope: d.scope, project: ref.project, projectName: ref.projectName,
        cancel: () => skillPage(p, ref), saved: (_, note) => skillPage(p, ref, note) });
    }

    // ---- Add a skill: Write it, Describe it, Find in a registry ----
    function addPage(p, tab) {
      const v = page(p);
      const body = el("div", "");
      const tabs = seg([["write", "Write it"], ["describe", "Describe it"], ["registry", "Find in a registry"]], tab, "How to add it", (t) => draw(t));
      tabs.classList.add("tabs");
      v.append(backBtn("Skills", () => toList(p)), el("h2", "ph", "Add a skill"), tabs, body);
      const saved = (ref, note) => skillPage(p, ref, note);
      const draw = (t) => {
        body.replaceChildren();
        if (t === "write") {
          body.append(el("p", "hint", "Paste or write a SKILL.md. The check updates as you type."));
          editor(body, { content: "", cancel: () => toList(p), saved });
        } else if (t === "describe") {
          describeTab(body, p, saved);
        } else {
          registryTab(body, p);
        }
      };
      draw(tab);
    }

    function describeTab(body, p, saved) {
      body.append(el("p", "hint", "Say what it should do; the agent writes the SKILL.md. You review it in the editor before anything is saved."));
      const ta = el("textarea", "words");
      ta.rows = 3;
      ta.maxLength = 2000;
      ta.setAttribute("aria-label", "Describe the skill");
      const f = el("div", "fld");
      f.append(ta);
      const out = el("div", "");
      const go = btn("primary", "Write it for me", async () => {
        const req = ta.value.trim();
        if (!req) { ta.focus(); return; }
        go.disabled = true;
        out.replaceChildren(waitLine("The agent is writing it"));
        try {
          const r = await api("POST", base() + "/skills/draft", { request: req });
          const banner = say("warn", "Written by the agent. Review before saving.", ["It is not installed until you press Save skill."]);
          banner.querySelector("svg").replaceWith(I.icon("edit"));
          out.replaceChildren(el("hr", "sep"));
          editor(out, { content: r.content, name: r.name, banner, cancel: () => toList(p), saved });
        } catch (e) { out.replaceChildren(say("bad", "The agent did not write it.", [e.message])); }
        go.disabled = false;
      });
      const acts = el("div", "acts");
      acts.append(go, el("span", "hint", "Takes a minute. Nothing is saved yet."));
      body.append(f, acts, out);
    }

    function registryTab(body, p) {
      body.append(el("p", "hint", "Search the skill catalog. These are written by other people: each one is checked before install."));
      const f = el("form", "acts");
      const q = el("input");
      q.type = "search";
      q.placeholder = "What should the skill do? For example: weather";
      q.setAttribute("aria-label", "Search the skill catalog");
      const sb = btn("", "Search", null);
      sb.type = "submit";
      f.append(q, sb);
      const out = el("div", "lst");
      out.hidden = true;
      body.append(f, out);
      f.onsubmit = async (e) => {
        e.preventDefault();
        out.hidden = false;
        out.replaceChildren(waitLine("Searching"));
        try {
          const r = await api("GET", base() + "/catalog?q=" + enc(q.value));
          out.replaceChildren();
          for (const m of r.results || []) {
            const d = el("div", "");
            const tx = el("span", "tx");
            tx.append(el("b", "", m.name), el("span", "", (m.description || "") + " · " + (m.trust_level === "builtin" ? "Official catalog" : m.trust_level === "trusted" ? "Trusted source" : "Community")));
            d.append(tx, btn("", "Check", () => check(d, m)));
            out.append(d);
          }
          if (!out.children.length) out.append(el("p", "none", "Nothing found."));
        } catch (err) { out.replaceChildren(say("bad", "The search failed.", [err.message])); }
      };
      async function check(d, m) {
        d.querySelector(".say")?.remove();
        const w = waitLine("Checking");
        d.append(w);
        try {
          const r = await api("GET", base() + "/catalog/check?identifier=" + enc(m.identifier));
          const s = r.scan || {};
          w.remove();
          if (s.policy === "block") {
            d.append(say("bad", "Not added: the check found a problem.", [s.policy_reason || s.summary || ""]));
            return;
          }
          const addBtn = btn("primary", "Add", async () => {
            addBtn.disabled = true;
            addBtn.replaceWith(waitLine("Adding"));
            try {
              const a = await api("POST", base() + "/catalog/install", { identifier: m.identifier });
              if (!a.ok) throw new Error((a.lines || []).slice(-1)[0] || "The agent could not add it.");
              await toList(p, say("good", doneLine(m.name, a.applied_live)));
            } catch (err) { d.append(say("bad", m.name + " was not added.", [err.message])); }
          });
          d.append(say(s.policy === "allow" ? "good" : "warn", s.policy === "allow" ? "Checked: nothing risky found." : "Checked: look at this before you add it.",
            [s.summary || "", s.policy === "ask" ? s.policy_reason || "" : ""], [addBtn]));
        } catch (err) { w.replaceWith(say("bad", "Could not check it.", [err.message])); }
      }
    }

    // ---- Import a skill from a file ----
    function importPage(p) {
      const v = page(p);
      let token = "";
      const discard = () => {
        if (token) api("POST", base() + "/skills/import/discard", { token }).catch(() => {});
        token = "";
      };
      v.append(backBtn("Skills", () => { discard(); toList(p); }), el("h2", "ph", "Import a skill"),
        el("p", "hint", "A .zip or .skill.md exported from Talaria. Nothing is installed until you confirm."));
      const input = el("input");
      input.type = "file";
      input.accept = ".zip,.md";
      input.hidden = true;
      const drop = el("div", "drop");
      const choose = btn("", "Choose a file", () => input.click());
      drop.append("Drop a file here", el("br"), choose, input);
      const out = el("div", "");
      v.append(drop, out);
      drop.ondragover = (e) => { e.preventDefault(); drop.classList.add("over"); };
      drop.ondragleave = () => drop.classList.remove("over");
      drop.ondrop = (e) => {
        e.preventDefault();
        drop.classList.remove("over");
        const f = e.dataTransfer && e.dataTransfer.files[0];
        if (f) load(f);
      };
      input.onchange = () => {
        const f = input.files[0];
        input.value = "";
        if (f) load(f);
      };
      async function load(file) {
        discard();
        if (file.size > 10 * 1024 * 1024) { out.replaceChildren(say("bad", file.name + " is larger than 10 MB.", [])); return; }
        out.replaceChildren(waitLine("Checking " + file.name));
        let r;
        try {
          r = await api("POST", base() + "/skills/import/preview?filename=" + enc(file.name), file);
        } catch (e) {
          out.replaceChildren(say("bad", file.name + " cannot be imported.", [e.message]));
          return;
        }
        token = r.token;
        const card = el("div", "card");
        card.append(el("h4", "", r.name));
        if (r.description) card.append(el("div", "hint", r.description));
        const scope = scopeSelect(null);
        const meta = el("dl", "meta");
        const dd = (k, node) => {
          const x = el("dd", "");
          x.append(node);
          meta.append(el("dt", "", k), x);
        };
        dd("From", file.name);
        dd("Scope", scope.sel);
        dd("Files", filetree(r.files));
        card.append(meta);
        const nodes = [card];
        if ((r.scripts || []).length) nodes.push(scriptWarn(r.scripts, null, "before installing"));
        nodes.push(...previewNotes(r));
        const res = el("div", "");
        const install = btn("primary", "Install", async () => {
          install.disabled = true;
          res.replaceChildren(waitLine("Installing"));
          const sv = scope.val();
          try {
            const a = await api("POST", base() + "/skills/import/install", { token, filename: file.name, scope: sv.scope, project: sv.project, enabled: true });
            token = "";
            const nm = a.name || r.name;
            await skillPage(p, { name: nm, project: sv.project, projectName: sv.projectName }, say("good", nm + " is installed." + (a.applied_live ? " Open chats can use it from their next message." : " New chats can use it."), []));
          } catch (e) { res.replaceChildren(say("bad", "Not installed.", [e.message])); install.disabled = false; }
        });
        install.disabled = (r.scan || {}).policy === "block";
        const acts = el("div", "acts");
        acts.append(install, btn("ghost", "Cancel", () => { discard(); out.replaceChildren(); }));
        const hint = el("p", "hint", "It will show as ");
        hint.append(el("b", "", "Imported from " + file.name), ".");
        nodes.push(res, acts, hint);
        out.replaceChildren(...nodes);
      }
    }

    // ---- Share a skill with another person on this hub ----
    async function sharePage(p, d, ref) {
      const v = page(p);
      const label = ref.label || d.name;
      v.append(backBtn(label, () => skillPage(p, ref)), el("h2", "ph", "Share " + label),
        el("p", "hint", "Send a copy to another person on this hub. They get it as a pending import and decide whether to install it. You keep yours."));
      const to = el("select", "");
      const note = el("input");
      note.type = "text";
      note.maxLength = 500;
      v.append(fld("Send to", to), fld("Note (optional)", note));
      const fs = d.files || [];
      const card = el("div", "card");
      // The file tree names SKILL.md itself, so each file shows once.
      card.append(el("b", "", "Sends:"), filetree(fs));
      v.append(card);
      const scripts = fs.filter((f) => f.script).map((f) => ({ path: f.path }));
      const read = async (path) => {
        const r = await api("GET", base() + "/skills/" + enc(d.name) + "/file?path=" + enc(path));
        return r.binary ? "This file is not text, or too large to show here." : r.content;
      };
      if (scripts.length) v.append(scriptWarn(scripts, read, "before sending"));
      v.append(el("p", "hint", (scripts.length ? "The recipient sees the script warning too. " : "") + "Your chats, memory and other skills are not shared."));
      const out = el("div", "");
      const send = btn("primary", "Send", null);
      send.disabled = true;
      const acts = el("div", "acts");
      acts.append(send, btn("ghost", "Cancel", () => skillPage(p, ref)));
      v.append(out, acts);
      const who = () => (to.selectedOptions[0] ? to.selectedOptions[0].textContent : "");
      const relabel = () => { send.textContent = who() ? "Send to " + who() : "Send"; };
      to.onchange = relabel;
      send.onclick = async () => {
        send.disabled = true;
        out.replaceChildren(waitLine("Sending"));
        try {
          await api("POST", base() + "/skills/" + enc(d.name) + "/share", { to: to.value, note: note.value.trim() });
          await skillPage(p, ref, say("good", "Sent to " + who() + ".", ["They decide whether to install it."]));
        } catch (e) { out.replaceChildren(say("bad", "Not sent.", [e.message])); send.disabled = false; }
      };
      let rs;
      try {
        rs = await api("GET", "/api/skill-shares/recipients");
      } catch (e) {
        out.append(say("bad", "Could not load the people on this hub.", [e.message]));
        return;
      }
      for (const r of rs || []) {
        const o = el("option", "", r.label || r.name);
        o.value = r.name;
        to.append(o);
      }
      relabel();
      if (!to.options.length) out.append(say("warn", "Nobody else on this hub can take a skill.", ["Only people who have an agent on this hub can install one."]));
      else send.disabled = false;
    }

    async function toolsetsPart(box) {
      box.append(el("p", "hint", "Groups of things the agent can do. Off: no chat can use them."));
      const list = el("div", "lst");
      box.append(list);
      let tools;
      try { tools = await api("GET", base() + "/tools"); } catch (e) { list.replaceWith(say("bad", "Could not load the tools.", [e.message])); return; }
      for (const t of tools) {
        const r = el("div", "");
        const tx = el("span", "tx");
        tx.append(el("b", "", t.label || t.name), el("span", "", t.always ? "Always on: runs on your computers or the sandbox" : !t.configured && t.enabled ? "Needs a key" : t.description || ""));
        const tg = toggle(t.enabled, t.always, t.label || t.name);
        tg.onchange = async () => {
          tg.disabled = true;
          try {
            const a = await api("PUT", base() + "/tools/" + enc(t.name), { enabled: tg.checked });
            result(box, say("good", liveLine(t.label || t.name, tg.checked, a.applied_live)));
          } catch (e) { tg.checked = !tg.checked; result(box, say("bad", (t.label || t.name) + " was not changed.", [e.message])); }
          tg.disabled = false;
        };
        r.append(tx);
        if (!t.always && !t.configured) r.append(btn("", "Add key", () => keyForm(r, t)));
        r.append(tg);
        list.append(r);
      }
    }

    async function keyForm(row, t) {
      row.querySelector("form")?.remove();
      const f = el("form", "say");
      const body = el("div", "");
      f.append(body);
      row.append(f);
      let cfg;
      try { cfg = await api("GET", base() + "/tools/" + enc(t.name) + "/keys"); } catch (e) { body.append(el("p", "err", e.message)); return; }
      const inputs = {};
      for (const pr of cfg.providers || []) {
        for (const v of pr.env_vars || []) {
          if (inputs[v.key]) continue;
          const i = el("input");
          i.type = "password";
          i.autocomplete = "off";
          i.placeholder = v.is_set ? "Saved. Enter a new one to replace it." : "";
          inputs[v.key] = i;
          const lab = el("label", "field");
          lab.append(el("span", "", pr.name + ": " + (v.prompt || v.key)), i);
          if (v.url) {
            const a = el("a", "", "Get a key");
            a.href = v.url;
            a.target = "_blank";
            a.rel = "noopener";
            lab.append(a);
          }
          body.append(lab);
        }
      }
      if (!Object.keys(inputs).length) { body.append(el("p", "", "This tool takes no key here.")); return; }
      const save = btn("primary", "Save", null);
      save.type = "submit";
      body.append(save);
      f.onsubmit = async (e) => {
        e.preventDefault();
        const env = {};
        for (const [k, i] of Object.entries(inputs)) if (i.value.trim()) env[k] = i.value.trim();
        try {
          const a = await api("PUT", base() + "/tools/" + enc(t.name) + "/keys", { env });
          for (const i of Object.values(inputs)) i.value = "";
          f.replaceWith(say("good", "Key saved." + (a.applied_live ? " Open chats can use it from their next message." : "")));
        } catch (err) { body.append(el("p", "err", err.message)); }
      };
    }

    async function connectionsPart(box) {
      box.append(el("p", "hint", "Other services the agent can use, such as a calendar or a database. Each adds its own tools."));
      const list = el("div", "lst");
      const acts = el("div", "acts");
      const add = btn("", "Add a connection", () => { add.hidden = true; acts.after(addConnection(box)); }, "plus");
      acts.append(add);
      box.append(list, acts);
      let conns;
      try { conns = await api("GET", base() + "/connections"); } catch (e) { list.replaceWith(say("bad", "Could not load the connections.", [e.message])); return; }
      if (!conns.length) { list.replaceWith(el("p", "none", "No connections yet.")); return; }
      for (const c of conns) {
        const r = el("div", "");
        const dot = el("span", "dot " + (c.enabled ? "" : "off"));
        const tx = el("span", "tx");
        const sub = el("span", "", c.enabled ? (c.url || c.command || "") : "Off");
        const cn = c.label || c.name;
        tx.append(el("b", "", cn), sub);
        const tg = toggle(c.enabled, c.plugin, cn);
        tg.onchange = async () => {
          tg.disabled = true;
          result(box, say("warn", (tg.checked ? "Connecting " : "Disconnecting ") + cn + "...", []));
          try {
            const a = await api("PUT", base() + "/connections/" + enc(c.name), { enabled: tg.checked });
            dot.className = "dot " + (tg.checked ? "" : "off");
            sub.textContent = tg.checked ? (c.url || c.command || "") : "Off";
            result(box, say("good", liveLine(cn, tg.checked, a.applied_live)));
          } catch (e) { tg.checked = !tg.checked; result(box, say("bad", cn + " was not changed.", [e.message])); }
          tg.disabled = false;
        };
        r.append(dot, tx, btn("", "Test", async () => {
          sub.textContent = "Testing...";
          try {
            const a = await api("POST", base() + "/connections/" + enc(c.name) + "/test");
            sub.textContent = a.ok ? "Connected, " + (a.tools || []).length + " tools" : a.error || "Could not connect.";
          } catch (e) { sub.textContent = e.message; }
        }));
        if (!c.plugin) r.append(btn("ghost ib", "", async () => {
          try {
            const a = await api("DELETE", base() + "/connections/" + enc(c.name));
            r.remove();
            result(box, say("good", cn + " is removed." + (a.applied_live ? " Open chats lose its tools from their next message." : "")));
          } catch (e) { result(box, say("bad", cn + " was not removed.", [e.message])); }
        }, "trash"));
        r.lastChild.setAttribute("aria-label", "Remove " + cn);
        r.append(tg);
        list.append(r);
      }
    }

    function addConnection(box) {
      const f = el("form", "say");
      const body = el("div", "");
      const name = el("input");
      name.placeholder = "home-calendar";
      const url = el("input");
      url.placeholder = "https://calendar.example.com/mcp";
      const tok = el("input");
      tok.type = "password";
      tok.autocomplete = "off";
      const lab = (t, i, s) => { const l = el("label", "field"); l.append(el("span", "", t), i); if (s) l.append(el("small", "", s)); return l; };
      const save = btn("primary", "Add", null);
      save.type = "submit";
      const head = el("p");
      head.append(el("b", "", "Add a connection"));
      body.append(head, lab("Name", name), lab("Address", url), lab("Token (optional)", tok, "Only if the service gave you one. Kept by the agent on the server."), save);
      f.append(body);
      f.onsubmit = async (e) => {
        e.preventDefault();
        save.disabled = true;
        body.querySelector(".say")?.remove();
        try {
          const a = await api("POST", base() + "/connections", { name: name.value.trim(), url: url.value.trim(), token: tok.value });
          tok.value = "";
          const pane = box.closest(".set-pane");
          await toolsPane(pane);
          result(pane.querySelector(".tpart"), say("good", name.value.trim() + " is added." + (a.applied_live ? " Open chats can use it from their next message." : "")));
        } catch (err) { body.append(say("bad", "Could not add it.", [err.message])); save.disabled = false; }
      };
      return f;
    }

    // ---- Settings > Diagnostics ----
    let logTimer = 0;
    let logLevel = "";
    async function diagnosticsPane(p) {
      clearInterval(logTimer);
      head(p, "Diagnostics", "Whether each part of Talaria is working. Only admins see this.", true, () => diagnosticsPane(p));
      const parts = el("div", "lst");
      parts.append(waitLine("Checking"));
      p.append(parts);
      let info = null;
      try {
        info = await api("GET", base() + "/diagnostics");
        parts.replaceChildren();
        for (const x of info.parts || []) {
          const r = el("div", "");
          const tx = el("span", "tx");
          tx.append(el("b", "", x.name), el("span", "", x.text));
          r.append(el("span", "dot " + (x.status === "ok" ? "" : x.status)), tx);
          parts.append(r);
        }
      } catch (e) { parts.replaceChildren(say("bad", "Could not check.", [e.message])); }
      const hc = el("div", "");
      const acts = el("div", "acts");
      const run = btn("", "Run a health check", async () => {
        run.disabled = true;
        hc.replaceChildren(waitLine("Running the health check. It takes up to a minute."));
        try {
          const r = await api("POST", base() + "/healthcheck");
          const s = doctorSummary(r.lines);
          const lines = s.look.slice(0, 8);
          const pre = el("pre", "logbox");
          pre.textContent = reportText(r.lines);
          const det = el("details", "adv");
          det.append(el("summary", "", "Full report"), pre);
          hc.replaceChildren(say(s.look.length ? "warn" : "good", "Health check: " + s.passed + " passed" + (s.look.length ? ", " + s.look.length + " to look at" : ""), [...lines, s.optional ? el("small", "muted", optionalText(s.optional)) : null, det]));
        } catch (e) { hc.replaceChildren(say("bad", "The health check did not finish.", [e.message])); }
        run.disabled = false;
      }, "pulse");
      const copy = btn("", "Copy support info", async () => {
        const text = ["Talaria support info", ...((info && info.parts) || []).map((x) => x.name + ": " + x.text), "", ...logBox.textContent.split("\n").slice(-60)].join("\n");
        try { await navigator.clipboard.writeText(text); copy.lastChild.textContent = "Copied"; } catch (_) { copy.lastChild.textContent = "Could not copy"; }
        setTimeout(() => { copy.lastChild.textContent = "Copy support info"; }, 2000);
      }, "copy");
      acts.append(run, copy);
      p.append(acts, hc);
      const lh = el("div", "field");
      lh.append(el("span", "", "Agent log, newest last"));
      const logBox = el("pre", "logbox");
      logBox.setAttribute("aria-live", "off");
      // note shows a message in the box instead of lines.
      const note = (text, bad) => {
        logBox.className = "logbox note" + (bad ? " bad" : "");
        logBox.replaceChildren(...(text.nodeType ? [text] : [document.createTextNode(text)]));
      };
      const noLines = () => logLevel === "ERROR" ? "No errors in the log." : logLevel === "WARNING" ? "No warnings in the log." : "The agent has written no log lines yet.";
      // load reads the log. quiet keeps the lines shown while the refresh runs.
      const load = async (quiet) => {
        if (!quiet) note(waitLine("Loading the log"));
        try {
          const r = await api("GET", base() + "/log?lines=200&level=" + enc(logLevel));
          if (!r.lines || !r.lines.length) { note(noLines()); return; }
          const atEnd = !logBox.scrollTop || logBox.scrollTop + logBox.clientHeight >= logBox.scrollHeight - 4 || logBox.classList.contains("note");
          logBox.className = "logbox";
          logBox.replaceChildren(...r.lines.map((l) => el("span", logTone(l), l.replace(/\n$/, "") + "\n")));
          if (atEnd) logBox.scrollTop = logBox.scrollHeight;
        } catch (e) { note("Could not read the log: " + e.message, true); }
      };
      lh.append(seg([["", "Everything"], ["WARNING", "Warnings"], ["ERROR", "Errors"]], logLevel, "Log lines", (v) => { logLevel = v; load(false); }), logBox,
        el("small", "", "The last 200 lines. It updates every 10 seconds while open."));
      p.append(lh);
      await load(false);
      logTimer = setInterval(() => { if (p.isConnected && !p.hidden && !document.hidden) load(true); else if (!p.isConnected || p.hidden) clearInterval(logTimer); }, 10000);
    }

    // ---- Settings > Backup ----
    async function backupPane(p) {
      head(p, "Backup", "One file with what you need to set this server up again.");
      const f = el("div", "field");
      f.append(el("span", "", "The file holds"));
      const ul = el("ul", "plain");
      for (const t of ["Accounts, paired computers, Telegram links and saved prompts (the hub's data)", "The hub's keys and the Telegram token",
        "Chats, memory, skills, agent settings and model keys (the agent's data)"]) ul.append(el("li", "", t));
      f.append(ul, el("small", "", "Not in it: files on your computers and the sandbox's work folder."));
      p.append(f, say("warn", "The file holds keys. Keep it somewhere private.", []));
      const out = el("div", "");
      const go = btn("primary", "Download backup", async () => {
        go.disabled = true;
        out.replaceChildren(waitLine("Packing the agent's data. A large one takes a few minutes."));
        try {
          const r = await api("POST", "/api/admin/backup", { backend: backend() });
          out.replaceChildren(say("good", "Backup ready. The download starts now.", []));
          const a = document.createElement("a");
          a.href = "/api/admin/backup/" + enc(r.token);
          a.download = "";
          document.body.append(a);
          a.click();
          a.remove();
        } catch (e) { out.replaceChildren(say("bad", "Backup not finished: " + e.message, ["Nothing was downloaded. Try again in a moment."])); }
        go.disabled = false;
      }, "download");
      const acts = el("div", "acts");
      acts.append(go);
      const docs = el("a", "", "How to restore");
      docs.href = "https://usa-reddragon.github.io/talaria/deploy/upgrades.html#back-up";
      docs.target = "_blank";
      docs.rel = "noopener";
      acts.append(docs);
      p.append(acts, out, el("p", "hint", "To restore, start a new install, then follow the steps in the file's README.txt."));
    }

    // ---- Settings > Telegram, admin part ----
    async function telegramAdmin(p) {
      const box = el("div", "tgadmin");
      p.append(box);
      let st;
      try { st = await api("GET", "/api/admin/telegram"); } catch (e) { box.append(say("bad", "Could not read the bot's state.", [e.message])); return; }
      const redraw = () => { box.remove(); telegramAdmin(p); };
      if (st.running || st.install) {
        const r = el("div", "lst");
        const row = el("div", "");
        const tx = el("span", "tx");
        tx.append(el("b", "", st.bot || "The bot"), el("span", "", st.running ? "Running" : "Not running"));
        row.append(el("span", "dot " + (st.running ? "" : "bad")), tx);
        r.append(row);
        box.append(r);
        if (st.install) { box.append(lockLine()); return; }
        const acts = el("div", "acts");
        acts.append(btn("", "Change token", () => { box.replaceChildren(tokenForm(box, redraw)); }),
          btn("danger-text", "Stop", async () => { try { await api("DELETE", "/api/admin/telegram"); redraw(); ctx.refreshMe?.(); } catch (e) { box.append(say("bad", "Not stopped.", [e.message])); } }));
        box.append(acts);
        if (st.error) box.append(say("bad", st.error, []));
        return;
      }
      if (st.error) box.append(say("bad", st.error, []));
      box.append(tokenForm(box, redraw));
    }

    function tokenForm(box, done) {
      const f = el("form", "field");
      const steps = el("ol", "plain");
      for (const t of ["In Telegram, open @BotFather and send /newbot.", "Pick a name and a user name ending in bot.", "Copy the token it sends and paste it here."]) steps.append(el("li", "", t));
      const i = el("input");
      i.type = "password";
      i.autocomplete = "off";
      i.setAttribute("aria-label", "Bot token");
      const pw = el("div", "pw");
      const show = btn("", "Show", () => { i.type = i.type === "password" ? "text" : "password"; show.textContent = i.type === "password" ? "Show" : "Hide"; });
      pw.append(i, show);
      const out = el("div", "");
      const acts = el("div", "acts");
      const test = btn("", "Test", async () => {
        out.replaceChildren(waitLine("Contacting Telegram"));
        try { const r = await api("POST", "/api/admin/telegram/test", { token: i.value }); out.replaceChildren(say("good", "Works: this is " + r.bot + ".", [])); } catch (e) { out.replaceChildren(say("bad", e.message, [])); }
      });
      const save = btn("primary", "Save and start", null);
      save.type = "submit";
      acts.append(test, save);
      f.append(el("span", "", "Make a bot (2 minutes)"), steps, el("span", "", "Bot token"), pw, el("small", "", "Kept by the hub on this server. Nobody can read it back here."), acts, out);
      f.onsubmit = async (e) => {
        e.preventDefault();
        save.disabled = true;
        out.replaceChildren(waitLine("Starting the bot"));
        try { await api("PUT", "/api/admin/telegram", { token: i.value }); i.value = ""; ctx.refreshMe?.(); done(); } catch (err) { out.replaceChildren(say("bad", err.message, [])); save.disabled = false; }
      };
      return f;
    }

    // ---- Update banner (admins only) ----
    async function updateBanner(box) {
      const me = ctx.me();
      box.hidden = true;
      if (!me.admin) return;
      let st;
      try { st = await api("GET", "/api/admin/updates"); } catch (_) { return; }
      const text = bannerText(me, st);
      const key = "talaria.update.dismissed";
      const id = text && (st.latest ? st.latest.version : (st.agent || [])[0]?.latest || (st.computers || [])[0]?.latest);
      if (!text || localStorage.getItem(key) === id) return;
      box.replaceChildren();
      const how = btn("", "How to update", () => updateDialog(st));
      const x = btn("close", "\u00d7", () => { localStorage.setItem(key, id); box.hidden = true; });
      x.setAttribute("aria-label", "Dismiss");
      box.append(el("span", "", text), how, x);
      box.hidden = false;
    }

    function updateDialog(st) {
      const d = document.getElementById("picker");
      d.replaceChildren();
      d.className = "picker connect";
      const h = el("h2", "", "Update Talaria");
      const body = el("div", "pbody");
      const rows = el("div", "lst");
      const line = (name, text) => { const r = el("div", ""); const tx = el("span", "tx"); tx.append(el("b", "", name), el("span", "", text)); r.append(tx); rows.append(r); };
      line("Hub", st.current + " now" + (st.latest ? ", " + st.latest.version + " available" : ", up to date"));
      for (const a of st.agent || []) line("Agent (" + a.backend + ")", a.running + " now, " + a.latest + " available");
      for (const c of st.computers || []) line(c.name, "runs talaria " + c.version + ". It updates itself when it next connects.");
      const [lead, cmd, after] = updateSteps(st.install);
      body.append(rows, el("p", "", lead));
      if (cmd) { const pre = el("pre", "cmd"); pre.textContent = cmd; body.append(pre); }
      if (after) body.append(el("p", "hint", after));
      body.append(el("p", "hint", "Running replies finish first."));
      if (st.latest && st.latest.url) { const a = el("a", "", "What changed"); a.href = st.latest.url; a.target = "_blank"; a.rel = "noopener"; body.append(a); }
      const foot = el("div", "pfoot");
      foot.append(btn("", "Close", () => d.close()));
      d.append(h, body, foot);
      d.showModal();
    }

    // ---- Model profile settings of a chat (in the quick panel) ----
    // The helper models the fork routes per profile, as the sheet names them.
    const helperTasks = [["title_generation", "Chat titles"], ["compression", "Summaries"], ["goal_judge", "Goal checks"], ["approval", "Risky-action review"]];

    // profileSections draws Helpers, Subagent routes and Route descriptions
    // before anchor from the chat's Subagents answer subs (the plugin's
    // session API, through /api/sessions/<b>/<s>/subagents) and the chat's
    // model list. Every change is for this chat only; null puts the
    // profile's setting back. Anyone who may use the chat may change them.
    function profileSections(anchor, sbase, subs, models) {
      let nodes = [];
      const open = new Set();
      const providers = (models && models.providers) || [];
      const connName = (id) => (providers.find((p) => p.id === id) || {}).name || id || "";
      const key = (ref) => (ref && ref.model ? (ref.provider || "") + "\n" + ref.model : "");
      const ref = (k) => { const [provider, model] = k.split("\n"); return { provider, model }; };
      const label = (r) => {
        if (!r) return "";
        for (const p of providers) {
          if (r.provider && p.id !== r.provider) continue;
          const m = p.models.find((x) => x.id === r.model);
          if (m) return m.label || m.id;
        }
        return r.model;
      };
      // modelOptions fills a select with the chat's models, grouped as the
      // Model picker groups them.
      const modelOptions = (sel, want) => {
        const group = (p) => p.group || p.name;
        const many = new Set(providers.map(group)).size > 1;
        const heads = new Map();
        let found = !want;
        for (const p of providers) {
          let parent = sel;
          if (many) {
            parent = heads.get(group(p));
            if (!parent) { parent = el("optgroup"); parent.label = group(p); heads.set(group(p), parent); sel.append(parent); }
          }
          for (const m of p.models) {
            const o = el("option", "", m.label || m.id);
            o.value = p.id + "\n" + m.id;
            if (o.value === want) found = true;
            parent.append(o);
          }
        }
        if (!found) { const o = el("option", "", label(ref(want))); o.value = want; sel.prepend(o); }
      };
      const qsec = (title, cnt) => {
        const s = el("div", "qsec");
        const h3 = el("h3", "");
        h3.append(el("span", "grow", title));
        if (cnt) h3.append(el("span", "cnt", cnt));
        s.append(h3);
        return s;
      };
      const chg = (tag, prof, undo) => {
        const p = el(tag, tag === "p" ? "qchg" : "");
        p.append(el("span", "tag", "Changed for this chat"), prof ? " Profile: " + prof + " " : " ");
        const b = el("button", "link", "Use profile setting");
        b.type = "button";
        b.onclick = (e) => { e.preventDefault(); undo(); };
        p.append(b);
        return p;
      };
      const fit = (ta) => { ta.style.height = "auto"; if (ta.scrollHeight > 0) ta.style.height = ta.scrollHeight + 8 + "px"; };
      const put = async (body, s) => {
        try {
          const s2 = await api("PUT", sbase + "/subagents", body);
          draw(s2);
          // The strip's Subagents picker and its Auto line follow the change.
          ctx.subagentsChanged?.(sbase, s2);
        } catch (e) {
          s.querySelector(":scope > .qchg.bad")?.remove();
          s.append(el("p", "qchg bad", "Not changed: " + e.message));
          s.querySelectorAll("input, select, textarea").forEach((x) => { x.disabled = false; });
        }
      };
      function draw(s) {
        for (const n of nodes) n.querySelectorAll("details[data-k]").forEach((d) => { if (d.open) open.add(d.dataset.k); else open.delete(d.dataset.k); });
        const pn = (s.profile && s.profile.name) || "Default";
        const ps = s.profile_settings || {};
        const ov = s.overrides || {};
        const out = [];

        // Helpers
        const paux = ps.auxiliary || {};
        const oaux = ov.auxiliary || {};
        const eff = (t) => oaux[t] || paux[t] || null;
        const uni = (f) => { const ks = helperTasks.map(([t]) => key(f(t))); return ks.every((k) => k && k === ks[0]) ? ks[0] : "mixed"; };
        const pv = uni((t) => paux[t]);
        const hv = uni(eff);
        const hs = qsec("Helpers");
        hs.classList.add("qhelpers");
        hs.append(el("p", "qnote", "Starts from the " + pn + " profile. Changes here are for this chat only."));
        const row = el("div", "qrow");
        const g = el("span", "grow");
        g.append(el("b", "", "All helpers"));
        const all = el("select");
        all.setAttribute("aria-label", "All helpers");
        if (pv === "mixed" || hv === "mixed") { const o = el("option", "", "Different for each helper"); o.value = "mixed"; all.append(o); }
        modelOptions(all, hv === "mixed" ? "" : hv);
        all.value = hv;
        all.onchange = () => {
          const body = {};
          for (const [t] of helperTasks) body[t] = all.value === pv || all.value === "mixed" ? null : ref(all.value);
          all.disabled = true;
          put({ auxiliary: body }, hs);
        };
        row.append(g, all);
        hs.append(row);
        if (helperTasks.some(([t]) => oaux[t])) {
          hs.append(chg("p", pv === "mixed" ? "" : label(paux[helperTasks[0][0]]), () => {
            const body = {};
            for (const [t] of helperTasks) body[t] = null;
            put({ auxiliary: body }, hs);
          }));
        }
        const each = el("details");
        each.dataset.k = "helpers";
        each.open = open.has("helpers");
        each.append(el("summary", "", "Choose each helper"));
        for (const [t, name] of helperTasks) {
          const r = el("div", "qrow");
          const gg = el("span", "grow");
          gg.append(el("b", "", name));
          const sel = el("select");
          sel.setAttribute("aria-label", name);
          if (!eff(t)) { const o = el("option", "", "Server setting"); o.value = ""; sel.append(o); }
          modelOptions(sel, key(eff(t)));
          sel.value = key(eff(t));
          sel.onchange = () => {
            sel.disabled = true;
            put({ auxiliary: { [t]: !sel.value || sel.value === key(paux[t]) ? null : ref(sel.value) } }, hs);
          };
          r.append(gg, sel);
          each.append(r);
        }
        hs.append(each);
        out.push(hs);

        // Subagent routes: Auto may pick the routes that are on.
        const routes = s.routes;
        const rauto = ov.route_auto || {};
        const base = (r) => (typeof r.auto_profile === "boolean" ? r.auto_profile : !!r.auto);
        const cur = (r) => (typeof rauto[r.name] === "boolean" ? rauto[r.name] : base(r));
        const rs = qsec("Subagent routes", routes.filter(cur).length + " of " + routes.length + " on");
        rs.append(el("p", "qnote", "Auto may pick the routes that are on, for this chat. Those in " + pn + " come first."));
        for (const r of routes.filter((x) => x.in_profile).concat(routes.filter((x) => !x.in_profile))) {
          const sw = switchRow(r.name, (r.title || r.model) + " \u00b7 " + connName(r.provider) + (r.in_profile ? "" : " \u00b7 Not in " + pn), cur(r));
          sw.t.setAttribute("aria-label", "Auto may pick " + r.name);
          sw.t.onchange = () => {
            sw.t.disabled = true;
            put({ route_auto: { [r.name]: sw.t.checked === base(r) ? null : sw.t.checked } }, rs);
          };
          if (cur(r) !== base(r)) sw.row.querySelector(".grow").append(chg("small", base(r) ? "on" : "off", () => put({ route_auto: { [r.name]: null } }, rs)));
          rs.append(sw.row);
        }
        out.push(rs);

        // Route descriptions: the chat's own wording of a route of its profile.
        const rd = ov.route_descriptions || {};
        const ds = qsec("Route descriptions");
        ds.append(el("p", "qnote", "What the main model reads about each route when this chat is on Auto."));
        const tas = [];
        for (const r of routes.filter((x) => x.in_profile)) {
          const d = el("details", "qdesc");
          d.dataset.k = "d:" + r.name;
          const was = typeof rd[r.name] === "string";
          const text = r.description_profile || r.description || "";
          const sm = el("summary", "", r.name + (was ? " (changed for this chat)" : ""));
          d.append(sm);
          d.open = was || open.has(d.dataset.k);
          const ta = el("textarea", "f");
          ta.rows = 4;
          ta.value = was ? rd[r.name] : text;
          ta.setAttribute("aria-label", "Description of " + r.name);
          const tl = chg("p", "", () => put({ route_descriptions: { [r.name]: null } }, ds));
          const ref2 = () => {
            const c = ta.value !== text;
            tl.hidden = !c;
            sm.textContent = r.name + (c ? " (changed for this chat)" : "");
          };
          ta.oninput = () => { ref2(); fit(ta); };
          ta.onchange = () => put({ route_descriptions: { [r.name]: ta.value === text ? null : ta.value } }, ds);
          d.ontoggle = () => fit(ta);
          ref2();
          d.append(ta, tl);
          ds.append(d);
          tas.push(ta);
        }
        out.push(ds);

        if (nodes.length) nodes[0].before(...out);
        else anchor.before(...out);
        nodes.forEach((n) => n.remove());
        nodes = out;
        tas.forEach(fit);
      }
      draw(subs);
    }

    // ---- Quick panel in a chat ----
    // quick builds the panel for the chat view v ({ backend, session }) into
    // box; admin switches change the whole server, everyone can turn asking
    // off for their own chat.
    async function quick(box, v, onClose) {
      box.replaceChildren();
      const grab = el("span", "grab");
      const h = el("div", "qhead");
      const title = el("h2", "", "Tools, skills and safety");
      title.id = "qp-title";
      const close = btn("ghost ib", "", onClose, "close");
      close.setAttribute("aria-label", "Close");
      h.append(title, close);
      box.append(grab, h, waitLine("Loading"));
      let sum, yolo;
      const sbase = "/api/sessions/" + enc(v.backend) + "/" + enc(v.session);
      // The chat's profile settings come in later: the panel does not wait.
      const later = Promise.all([api("GET", sbase + "/subagents").catch(() => null), api("GET", sbase + "/models").catch(() => null)]);
      try {
        [sum, yolo] = await Promise.all([api("GET", "/api/agent/" + enc(v.backend) + "/summary"),
          api("GET", sbase + "/yolo").catch(() => ({ enabled: false }))]);
      } catch (e) {
        box.lastChild.replaceWith(say("bad", "Could not load them.", [e.message]));
        return;
      }
      box.lastChild.remove();
      const b = "/api/agent/" + enc(v.backend);
      const locked = (k) => (sum.locked || []).includes(k);
      const sec = (icon, name, count) => {
        const s = el("div", "qsec");
        const h3 = el("h3", "");
        if (icon) h3.append(I.icon(icon));
        h3.append(el("span", "grow", name));
        if (count) h3.append(el("span", "cnt", count));
        s.append(h3);
        box.append(s);
        return s;
      };
      const flash = (s, el2) => { s.querySelector(":scope > .say")?.remove(); if (el2) s.append(el2); };
      if (sum.admin) {
        const n = el("p", "qnote");
        n.append(I.icon("users"), "Applies to every chat on this server from its next message.");
        box.append(n);
      }
      // Safety
      const safe = sec("shield", "Before risky commands");
      if (sum.admin) {
        safe.append(seg([["manual", shortModes.manual], ["smart", shortModes.smart], ["off", shortModes.off]], sum.approvals_mode, "Before risky commands", async (m) => {
          flash(safe);
          try { await api("PUT", b + "/settings", { approvals_mode: m }); flash(safe, say("good", "Saved. Every chat uses it from its next command.")); } catch (e) { flash(safe, say("bad", "Not changed.", [e.message])); }
        }, locked("approvals.mode")));
        if (locked("approvals.mode")) safe.append(lockLine());
      } else {
        safe.append(el("p", "qnote", (modeLabel(sum.approvals_mode, false) || "Risky commands need approval") + ". An admin sets this for everyone."));
      }
      const ys = switchRow("No approvals in this chat", "Only this chat, until it ends." + (sum.admin ? " Others keep the setting above." : ""), yolo.enabled);
      ys.t.onchange = async () => {
        ys.t.disabled = true;
        flash(safe);
        try {
          const r = await api("PUT", "/api/sessions/" + enc(v.backend) + "/" + enc(v.session) + "/yolo", { enabled: ys.t.checked });
          ys.t.checked = r.enabled;
          if (r.enabled) flash(safe, say("warn", "This chat runs commands without approval. Other agents cannot send it messages while this is on.", []));
        } catch (e) { ys.t.checked = !ys.t.checked; flash(safe, say("bad", "Not changed.", [e.message])); }
        ys.t.disabled = false;
      };
      safe.append(ys.row);
      if (yolo.enabled) safe.append(say("warn", "This chat runs commands without approval. Other agents cannot send it messages while this is on.", []));
      const anchor = document.createComment("profile settings");
      box.append(anchor);
      later.then(([subs, models]) => {
        if (anchor.isConnected && subs && Array.isArray(subs.routes) && subs.routes.length) profileSections(anchor, sbase, subs, models);
      });

      if (!sum.admin) {
        const s = sec("", "On for every chat");
        const names = (xs, f) => xs.map(f).join(", ");
        s.append(el("p", "qnote", "Tools: " + (names(sum.tools, (t) => t.label || t.name) || "none") + "."));
        const sk = sum.skills.map((x) => x.label || x.name);
        s.append(el("p", "qnote", "Skills: " + (sk.length > 3 ? sk.slice(0, 3).join(", ") + " and " + (sk.length - 3) + " more" : sk.join(", ") || "none") + "."));
        s.append(el("p", "qnote", "Connections: " + (names(sum.connections, (c) => c.label || c.name) || "none") + "."));
        s.append(el("p", "qnote", "An admin of this server turns these on and off."));
        return;
      }
      const change = async (s, row, t, url, label, kind) => {
        t.disabled = true;
        const w = waitLine("Saving");
        t.before(w);
        flash(s);
        try {
          const r = await api("PUT", url, { enabled: t.checked });
          flash(s, say("good", liveLine(label, t.checked, r.applied_live)));
          if (kind === "conn") row.querySelector(".dot").className = "dot " + (t.checked ? "" : "off");
          count(s);
        } catch (e) { t.checked = !t.checked; flash(s, say("bad", label + " is still " + (t.checked ? "on" : "off") + ".", [e.message])); }
        w.remove();
        t.disabled = false;
      };
      const count = (s) => {
        const ts = [...s.querySelectorAll("input.toggle")];
        const c = s.querySelector(".cnt");
        if (c) c.textContent = ts.filter((x) => x.checked).length + " of " + ts.length + " on";
      };
      const limited = (s, rows, n, more) => {
        rows.forEach((r, i) => { r.hidden = i >= n; s.append(r); });
        if (rows.length > n) {
          const m = btn("link more", more(rows.length - n, rows.length), () => { rows.forEach((r) => { r.hidden = false; }); m.remove(); });
          s.append(m);
        }
      };
      // Tools
      const ts = sec("", "Tools", " ");
      limited(ts, sum.tools.map((t) => {
        const sw = switchRow(t.label || t.name, t.always ? "Always on: runs on your computers or the sandbox" : (!t.configured && t.enabled ? "Needs a key in Settings" : t.description || ""), t.enabled,
          { disabled: t.always || locked("tools." + t.name) });
        sw.t.onchange = () => change(ts, sw.row, sw.t, b + "/tools/" + enc(t.name), t.label || t.name);
        return sw.row;
      }), 6, (n) => "Show " + n + " more");
      count(ts);
      // Skills
      const ss = sec("", "Skills", " ");
      const find = el("input");
      find.type = "search";
      find.placeholder = "Find a skill";
      find.setAttribute("aria-label", "Find a skill");
      ss.append(find);
      const skillRows = splitSkills(sum.skills).map((k) => {
        const sw = switchRow(k.label || k.name, k.description || "", k.enabled, { disabled: locked("skills." + k.name) });
        sw.row.dataset.name = ((k.label || "") + " " + k.name + " " + (k.description || "")).toLowerCase();
        sw.t.onchange = () => change(ss, sw.row, sw.t, b + "/skills/" + enc(k.name), k.label || k.name);
        return sw.row;
      });
      limited(ss, skillRows, 5, (_, all) => "Show all " + all);
      find.oninput = () => {
        const q = find.value.toLowerCase();
        ss.querySelector(".more")?.remove();
        skillRows.forEach((r) => { r.hidden = !!q && !r.dataset.name.includes(q); });
      };
      count(ss);
      // Connections
      const cs = sec("", "Connections", sum.connections.length ? " " : "");
      if (!sum.connections.length) cs.append(el("p", "qnote", "None yet."));
      for (const c of sum.connections) {
        const sw = switchRow(c.label || c.name, c.enabled ? c.url || "On" : "Off", c.enabled, { dot: c.enabled ? "" : "off", disabled: c.plugin || locked("mcp_servers." + c.name) });
        sw.t.onchange = () => change(cs, sw.row, sw.t, b + "/connections/" + enc(c.name), c.label || c.name, "conn");
        cs.append(sw.row);
      }
      count(cs);
      const foot = el("div", "qfoot");
      foot.append(el("span", "grow", "Add or remove them in Settings."), btn("link", "Skills and tools", () => { onClose(); ctx.openSettings("tools"); }, "chevright"));
      box.append(foot);
    }

    return { agentPane, toolsPane, sharedPane, diagnosticsPane, backupPane, telegramAdmin, updateBanner, quick };
  }

  return { create, doctorSummary, reportText, optionalText, logTone, modeLabel, bannerText, updateSteps, liveLine, zones, splitSkills, snapPercent, floorLine,
    originText, changedText, changedAgo, usedText, scopeText, groupFiles, readFrontMatter, setFrontMatter, checkRows, exportLine, dispositionName, scriptTitle, safetyNote, codeLang, isMarkdown };
})();
