"use strict";
// HubProfiles builds Settings > Profiles and Settings > Subagent routes: a
// profile is a saved set of model settings for chats, a route is a named
// model that subagents can run on. Both live in the backend's
// subagent-routes plugin; the hub reads and writes them through
// /api/backends/<backend>/model-settings, /routes and /profiles. Routes are
// changed by the backend's model admins only (the hub refuses anyone else),
// profiles by any user of the backend. The connections and models come from
// GET /api/backends/<backend>/models, the list the model picker uses.
// The pure helpers (readText, cardText, routeLine) run against
// internal/web/testdata/profilestext/run.js.
// ctx: api, el, me() (the /api/me answer).
window.HubProfiles = (() => {
  const EFFORTS = [["", "Default"], ["none", "Off"], ["minimal", "Minimal"], ["low", "Low"], ["medium", "Medium"], ["high", "High"], ["xhigh", "Extra high"], ["max", "Max"]];
  const APPROVALS = [["manual", "Approve every time"], ["smart", "Approve when risky"], ["off", "Never require approval"]];
  // HELPERS are the helper tasks of Choose each helper, by their auxiliary key.
  const HELPERS = [["title_generation", "Chat titles"], ["compression", "Summaries"],
    ["goal_judge", "Goal checks"], ["approval", "Risky-action review"]];
  const SHARED = "Shared text changed";
  // HELPER_WORDS name a helper task in a profile's summary line.
  const HELPER_WORDS = { title_generation: "titles", compression: "summaries", goal_judge: "checks", approval: "risky-action review" };

  // ---------- the text the main model reads (pure) ----------
  const titleOf = (r) => r.title || r.model;
  function pickList(rs) {
    const t = rs.map(titleOf);
    return t.length < 2 ? t.join("") : t.slice(0, -1).join(", ") + " or " + t[t.length - 1];
  }
  const autoOf = (r, auto) => (auto && auto[r.name] != null ? auto[r.name] : r.auto);
  // descOf: the layers are objects name -> text, the last one that has the name wins.
  function descOf(r, layers) {
    for (let i = layers.length - 1; i >= 0; i--) if (layers[i] && layers[i][r.name] != null) return layers[i][r.name];
    return r.description;
  }
  // readText is what the main model reads for a chat on Auto, for the routes
  // named in names (in order), with the layers of descriptions and the Auto
  // switches of the chat's profile.
  function readText(routes, names, layers, auto) {
    const by = new Map(routes.map((r) => [r.name, r]));
    const list = names.map((n) => by.get(n)).filter(Boolean);
    const pick = list.filter((r) => autoOf(r, auto));
    let out = "Message note:\n[Subagents in this chat (this replaces any earlier subagent note): auto. Pick each subagent's `option` from the routes Auto may pick:" +
      pick.map((r) => "\n- " + r.name + ": " + descOf(r, layers)).join("") + "]\n\n";
    out += "Subagent tool description:\nEach task may set `option` to run that subagent on one of the listed routes. The user can pin a chat's subagents to one route, allow only one helper, or turn subagents off; a note in the user's message then says so, and that rule wins.\n\n";
    out += "Route list:\nWhich model route runs this subagent. Omit for the chat's default route.";
    for (const r of list) out += "\n" + r.name + ": " + descOf(r, layers) + (autoOf(r, auto) ? "" : " Only when the user pins this chat's subagents to it.");
    return out;
  }
  // routeLine is the text of one route on Edit route.
  function routeLine(r) {
    return r.name + ": " + r.description + (r.auto ? "" : " Only when the user pins this chat's subagents to it.");
  }
  function subLabel(v, routes) {
    if (!v || v === "auto") return "Auto";
    if (v === "none") return "No subagents";
    if (v.startsWith("help-")) return v.slice(5) + " when stuck";
    return "every subagent on " + v;
  }
  const sameModel = (a, b) => !!a && !!b && a.provider === b.provider && a.model === b.model;
  // cardText is the summary line of a profile card; names turns a
  // {provider, model} into words.
  function cardText(p, routes, names) {
    const s = p.settings || {};
    const parts = [];
    if (s.main && s.main.model) parts.push("Main model " + names(s.main) + ".");
    const aux = s.auxiliary || {};
    const vals = HELPERS.map(([k]) => aux[k]).filter((x) => x && x.model);
    if (vals.length === HELPERS.length && vals.every((v) => sameModel(v, vals[0]))) parts.push("All helpers on " + names(vals[0]) + ".");
    else if (vals.length) {
      const groups = [];
      for (const [k] of HELPERS) {
        const v = aux[k];
        if (!v || !v.model) continue;
        const g = groups.find((x) => sameModel(x.v, v));
        if (g) g.tasks.push(HELPER_WORDS[k]); else groups.push({ v, tasks: [HELPER_WORDS[k]] });
      }
      const and = (l) => (l.length < 2 ? l.join("") : l.slice(0, -1).join(", ") + " and " + l[l.length - 1]);
      parts.push("Helpers: " + groups.map((g) => names(g.v) + " for " + and(g.tasks)).join(", ") + ".");
    }
    const extract = s.rule_extractor_routes || [];
    if (extract.length) parts.push("Standing rules extracted on " + extract.map((n) => { const r = routes.find((x) => x.name === n); return r ? titleOf(r) : n; }).join(", ") + ".");
    const chosen = s.subagent_routes || [];
    parts.push("Subagents: " + subLabel(s.subagents) + (chosen.length ? "; routes " + chosen.join(", ") : ", all routes") + ".");
    return parts.join(" ");
  }

  function create(ctx) {
    const { api, el } = ctx;
    const E = encodeURIComponent;
    const st = { backend: "", backends: [], data: null, catalog: null, hostRules: null, err: "", busy: false, loaded: false };
    const panes = {}; // kind -> { box, view, editing, draft, note }

    const base = () => "/api/backends/" + E(st.backend);
    const isAdmin = () => ((ctx.me() || {}).models_admin_backends || []).includes(st.backend);
    const routes = () => (st.data && st.data.routes) || [];
    const profiles = () => (st.data && st.data.profiles) || [];
    const route = (n) => routes().find((r) => r.name === n);

    // Names of connections and models, from the catalog.
    const provName = (id) => {
      const p = ((st.catalog && st.catalog.providers) || []).find((x) => x.id === id);
      return p ? p.name || p.id : id || "Default connection";
    };
    const modelLabel = (prov, id) => {
      const p = ((st.catalog && st.catalog.providers) || []).find((x) => x.id === prov);
      const m = p && p.models.find((x) => x.id === id);
      return (m && m.label) || id;
    };
    const names = (v) => modelLabel(v.provider, v.model);

    function btn(cls, text, fn) {
      const b = el("button", cls, text);
      b.type = "button";
      if (fn) b.onclick = fn;
      return b;
    }
    const div = (cls, text) => el("div", cls, text);

    // ---------- loading ----------
    async function load(kind) {
      const p = panes[kind];
      st.err = "";
      try {
        if (!st.backends.length) {
          const all = await api("GET", "/api/backends");
          st.backends = all.map((b) => ({ id: b.id, name: b.name || b.id }));
        }
        // Only the backends whose plugin backs profiles: the hub shows no screen an agent server cannot serve.
        let ids = st.backends.map((b) => b.id).filter((id) => ((ctx.me() || {}).model_settings_backends || []).includes(id));
        if (kind === "routes") ids = ids.filter((id) => ((ctx.me() || {}).models_admin_backends || []).includes(id));
        p.ids = ids;
        if (!ids.includes(p.backend)) p.backend = ids.includes(ctx.me().default_backend) ? ctx.me().default_backend : ids[0] || "";
        st.backend = p.backend;
        const backend = p.backend;
        if (!backend) throw new Error("No agent server is available.");
        const [data, cat, rules] = await Promise.all([
          api("GET", base() + "/model-settings"), api("GET", base() + "/models").catch(() => ({ providers: [] })),
          window.HubHostRules?.read(api, backend).catch(() => null),
        ]);
        if (p.backend !== backend || st.backend !== backend) return;
        st.data = data;
        st.catalog = cat;
        st.hostRules = { backend, doc: rules };
        st.loaded = true;
      } catch (e) {
        st.data = null;
        st.err = /no subagent-routes plugin/i.test(e.message) ? "This agent server has no subagent routes or profiles." : e.message;
      }
      draw(kind);
    }

    async function save(kind, method, path, body, done) {
      const p = panes[kind];
      p.note = "";
      st.busy = true;
      draw(kind);
      try {
        st.backend = p.backend;
        const out = await api(method, base() + path, body);
        // A profile's POST and PUT answer the profile alone; the lists are read again.
        st.data = Array.isArray(out && out.routes) && Array.isArray(out.profiles) ? out : await api("GET", base() + "/model-settings");
        st.busy = false;
        done && done(st.data);
      } catch (e) {
        st.busy = false;
        p.note = e.message;
      }
      drawAll();
    }
    function drawAll() { for (const k of Object.keys(panes)) draw(k); }

    function draw(kind) {
      const p = panes[kind];
      p.box.replaceChildren();
      p.box.classList.add("pf");
      if (st.err) {
        p.box.append(el("h2", "", kind === "routes" ? "Subagent routes" : "Profiles"), el("p", "err", st.err));
        return;
      }
      if (!st.data) { p.box.append(el("p", "hint", "Loading...")); return; }
      p.box.dataset.backend = p.backend;
      if (p.ids && p.ids.length > 1 && !p.view) {
        const s = el("select", "f", "");
        s.setAttribute("aria-label", "Agent server");
        for (const id of p.ids) { const o = el("option", "", (st.backends.find((b) => b.id === id) || {}).name || id); o.value = id; s.append(o); }
        s.value = p.backend;
        s.onchange = () => { p.backend = s.value; load(kind); };
        p.box.append(s);
      }
      if (kind === "routes") (p.view === "edit" ? drawEditRoute : drawRoutes)(p);
      else (p.view === "edit" ? drawEditProfile : drawProfiles)(p);
      if (p.note) p.box.append(el("p", "err", p.note));
      fitAll(p.box);
      if (!p.fits) {
        // Textareas grow with their text, as the mockup draws them: on
        // typing, when a details opens, and when the pane changes width.
        p.fits = true;
        p.box.addEventListener("input", (e) => { if (e.target.tagName === "TEXTAREA") fit(e.target); });
        p.box.addEventListener("toggle", () => fitAll(p.box), true);
        new ResizeObserver(() => fitAll(p.box)).observe(p.box);
      }
    }
    function fit(t) {
      if (!t.getClientRects().length) return;
      t.style.height = "auto";
      t.style.height = t.scrollHeight + (t.offsetHeight - t.clientHeight) + "px";
    }
    function fitAll(box) { for (const t of box.querySelectorAll("textarea")) fit(t); }

    // ---------- 1 · routes list ----------
    function flags(r) {
      const f = div("flags");
      f.append(el("span", "flag" + (r.auto ? " yes" : ""), r.auto ? "Auto may pick this route" : "Auto may not pick this route"),
        el("span", "flag" + (r.helper ? " yes" : ""), r.helper ? "Can be a when-stuck helper" : "Not a when-stuck helper"));
      return f;
    }
    function drawRoutes(p) {
      const h = p.box;
      const top = div("row"), t = div("grow");
      t.append(el("h2", "", "Subagent routes"), el("p", "hint", "Named models that subagents can run on. Every profile and every chat can use any of them. The main model reads each description to choose a route when a chat is on Auto."));
      const add = btn("primary", "Add route", () => {
        p.view = "edit";
        p.editing = null;
        p.draft = { name: "new-route", provider: (st.catalog.providers[0] || {}).id || "", model: "", description: "", auto: true, helper: false };
        const pr = st.catalog.providers.find((x) => x.id === p.draft.provider);
        p.draft.model = pr && pr.models[0] ? pr.models[0].id : "";
        p.note = "";
        draw("routes");
      });
      add.id = "route-add";
      top.append(t, add);
      h.append(top);
      for (const r of routes()) {
        const c = div("rcard"), hd = div("row"), n = div("grow");
        n.append(el("h4", "", r.name), div("muted", modelLabel(r.provider, r.model) + " · " + provName(r.provider)));
        const e = btn("", "Edit", () => {
          p.view = "edit";
          p.editing = r.name;
          p.draft = { ...r };
          p.note = "";
          draw("routes");
        });
        e.setAttribute("aria-label", "Edit " + r.name);
        hd.append(n, e);
        c.append(hd, flags(r));
        c.append(div("muted", "Description the main model reads:"), div("desc", r.description || "(empty)"));
        h.append(c);
      }
      h.append(div("sec", "What the main model reads on Auto, with all routes"));
      const pv = div("read", readText(routes(), routes().map((r) => r.name), [null], null));
      pv.id = "pv1";
      h.append(pv);
    }

    // ---------- 2 · edit one route ----------
    function kv(h, label, node, hint) {
      const d = div("kv");
      d.append(div("", label));
      const w = div("");
      w.append(node);
      if (hint) w.append(div("muted", hint));
      d.append(w);
      h.append(d);
    }
    function showHostLink(box, backend, selected) {
      box.replaceChildren();
      box.hidden = true;
      const hosts = window.HubHostRules;
      const doc = st.hostRules?.backend === backend && st.hostRules.doc;
      if (!ctx.openHostRule || !hosts?.supported(doc) || !selected?.provider || !selected?.model) return;
      const p = { connection_id: selected.provider, model: selected.model };
      const existing = hosts.releaseFor(doc, p);
      if (!existing && !((ctx.me() || {}).models_admin_backends || []).includes(backend)) return;
      const b = btn("ghost", existing ? "Allowed hosts for this model" : "Set allowed hosts for this model", () => ctx.openHostRule(backend, p));
      b.setAttribute("data-host-rule-link", "");
      box.append(b);
      box.hidden = false;
    }

    function drawEditRoute(p) {
      const h = p.box, r = p.draft;
      const readonlyConn = p.editing && (route(p.editing) || {}).source === "deployment";
      h.append(el("h2", "keep", "Edit route"), el("p", "hint", "Shared by every profile. Changing it changes it everywhere unless a profile or chat has its own wording."));
      const nm = el("input", "");
      nm.type = "text";
      nm.value = r.name;
      nm.setAttribute("aria-label", "Name");
      nm.oninput = () => { r.name = nm.value; pv(); };
      if (readonlyConn) nm.disabled = true;
      kv(h, "Name", nm, readonlyConn ? "Set in the deployment config" : "What you and the main model call this route.");
      const provs = st.catalog.providers.slice();
      if (r.provider && !provs.some((x) => x.id === r.provider)) provs.push({ id: r.provider, name: r.provider, models: [] });
      const cs = el("select", "f");
      cs.setAttribute("aria-label", "Connection");
      for (const x of provs) { const o = el("option", "", x.name || x.id); o.value = x.id; cs.append(o); }
      cs.value = r.provider;
      const ms = el("select", "f");
      ms.setAttribute("aria-label", "Model");
      const fillModels = () => {
        ms.replaceChildren();
        const x = provs.find((q) => q.id === cs.value);
        const list = x ? x.models.slice() : [];
        if (r.model && !list.some((m) => m.id === r.model) && cs.value === r.provider) list.push({ id: r.model, label: r.model });
        for (const m of list) { const o = el("option", "", m.label || m.id); o.value = m.id; ms.append(o); }
        ms.value = list.some((m) => m.id === r.model) ? r.model : (list[0] || {}).id || "";
        r.model = ms.value;
      };
      // A route's title is its model's label, set when the model is picked.
      const retitle = () => { const o = ms.selectedOptions[0]; r.title = o ? o.textContent : r.model; };
      const hostLink = el("div", "host-rule-link");
      const link = () => showHostLink(hostLink, p.backend, { provider: cs.value, model: ms.value });
      cs.onchange = () => { r.provider = cs.value; fillModels(); retitle(); pv(); link(); };
      ms.onchange = () => { r.model = ms.value; retitle(); pv(); link(); };
      fillModels();
      if (!p.editing) retitle();
      if (readonlyConn) { cs.disabled = ms.disabled = true; }
      kv(h, "Connection", cs, readonlyConn ? "Set in the deployment config" : "");
      kv(h, "Model", ms, "Any model the connection lists.");
      h.append(hostLink);
      link();
      const d = div("ov"), dl = div("lab");
      const ta = el("textarea", "");
      ta.rows = 5;
      ta.value = r.description || "";
      ta.setAttribute("aria-label", "Description the main model reads");
      ta.oninput = () => { r.description = ta.value; pv(); };
      dl.append(el("span", "", "Description the main model reads when choosing a route on Auto"));
      d.append(dl, div("muted", "This is the text itself, word for word."), ta);
      h.append(d);
      const cb = (label, key, hint, id) => {
        const lb = el("label", "opt"), c = el("input", "");
        c.type = "checkbox";
        c.id = id;
        c.checked = !!r[key];
        c.onchange = () => { r[key] = c.checked; hintEl.textContent = hintFor(); pv(); };
        const x = div("grow");
        x.append(div("", label), div("muted", hint));
        lb.append(c, x);
        h.append(lb);
      };
      const hintEl = div("muted");
      const hintFor = () => "Adds “" + r.name + " when stuck” to the Subagents choices: subagents run on the chat's own model and may ask this route for help, one at a time.";
      cb("Auto may pick this route", "auto", "When off, the main model uses it only if you pick it for a chat or profile. It is still listed, with that said.", "route-auto");
      cb("Can be a when-stuck helper", "helper", "", "route-helper");
      // The helper hint names the route, so it is set from the live name.
      const helperHint = h.lastChild.querySelector(".muted");
      helperHint.textContent = hintFor();
      nm.addEventListener("input", () => { helperHint.textContent = hintFor(); });
      h.append(div("sec", "What the main model reads for this route"));
      const pvEl = div("read");
      pvEl.id = "pv2";
      h.append(pvEl);
      function pv() { pvEl.textContent = routeLine(r); }
      pv();
      const a = div("actions");
      const sv = btn("primary", "Save route", () => {
        const body = { description: r.description, auto: !!r.auto, helper: !!r.helper };
        // A route of the deployment config keeps its name and connection.
        if (!readonlyConn) Object.assign(body, { name: r.name, provider: r.provider, model: r.model, title: r.title || r.model });
        if (p.editing) save("routes", "PUT", "/routes/" + E(p.editing), body, () => { p.view = ""; });
        else save("routes", "POST", "/routes", body, () => { p.view = ""; });
      });
      sv.id = "route-save";
      sv.disabled = st.busy;
      a.append(sv, btn("", "Cancel", () => { p.view = ""; p.note = ""; draw("routes"); }));
      if (p.editing) {
        const del = btn("danger-btn", "Delete route", () => {
          if (!p.confirm) { p.confirm = true; del.textContent = "Delete " + p.editing + "? Click again"; return; }
          p.confirm = false;
          save("routes", "DELETE", "/routes/" + E(p.editing), null, () => { p.view = ""; });
        });
        del.id = "route-delete";
        a.append(del);
      }
      h.append(a);
    }

    // ---------- 3 · profiles list ----------
    function connChips(match) {
      const m = match || {};
      const chips = div("chips");
      const provs = m.providers || [], singles = m.models || [];
      // In the catalog's order: a ticked connection by its name, else its single models.
      const seenIds = new Set();
      for (const pv of st.catalog.providers || []) {
        seenIds.add(pv.id);
        if (provs.includes(pv.id)) { chips.append(el("span", "chip", pv.name || pv.id)); continue; }
        const mine = singles.filter((q) => q.startsWith(pv.id + "/")).map((q) => modelLabel(pv.id, q.slice(pv.id.length + 1)));
        if (mine.length) chips.append(el("span", "chip", (pv.name || pv.id) + ": " + mine.join(", ")));
      }
      // A connection the catalog no longer lists keeps its id.
      for (const id of provs) if (!seenIds.has(id)) chips.append(el("span", "chip", id));
      return chips;
    }
    function drawProfiles(p) {
      const h = p.box;
      const top = div("row"), t = div("grow");
      t.append(el("h2", "", "Profiles"), el("p", "hint", "A profile is a saved set of model settings for chats."));
      const nw = btn("primary", "New profile", () => {
        p.view = "edit";
        p.opened = new Set();
        p.editing = null;
        p.draft = { name: "", match: { providers: [], models: [] }, settings: {} };
        p.note = "";
        draw("profiles");
      });
      nw.id = "profile-new";
      top.append(t, nw);
      h.append(top);
      // The plugin lists profiles in match order, Default last; the list
      // shows Default first, as the one new chats use.
      const listed = [...profiles()].sort((x, y) => (y.source === "default") - (x.source === "default"));
      for (const pr of listed) {
        const c = div("card");
        c.dataset.id = pr.id;
        const hd = el("h4", "", pr.name);
        if (pr.source === "default") hd.append(" ", el("span", "tag", "Used for new chats"));
        c.append(hd);
        const m = pr.match || {};
        // A match on "*" (Default's) or on nothing is every connection.
        const some = !(m.providers || []).includes("*") && ((m.providers || []).length || (m.models || []).length);
        if (some) c.append(connChips(m));
        c.append(div("muted", (some ? "" : "Every connection. ") + cardText(pr, routes(), names)));
        if (pr.source === "deployment") c.append(div("muted", "Set in the deployment config"));
        const rw = div("row");
        if (pr.source !== "deployment") {
          const e = btn("", "Edit", () => {
            p.view = "edit";
            p.opened = new Set();
            p.editing = pr.id;
            p.draft = JSON.parse(JSON.stringify(pr));
            p.note = "";
            draw("profiles");
          });
          e.setAttribute("aria-label", "Edit " + pr.name);
          rw.append(e);
        }
        const dup = btn("link", "Duplicate", () => {
          const copy = JSON.parse(JSON.stringify(pr));
          // A copy of Default does not take its "*": it would match every chat before Default.
          const match = { providers: ((copy.match || {}).providers || []).filter((x) => x !== "*"), models: (copy.match || {}).models || [] };
          save("profiles", "POST", "/profiles", { name: pr.name + " copy", match, settings: copy.settings });
        });
        dup.setAttribute("aria-label", "Duplicate " + pr.name);
        rw.append(dup);
        if (pr.source === "hub") {
          let sure = false;
          const del = btn("link", "Delete", () => {
            if (!sure) { sure = true; del.textContent = "Delete " + pr.name + "? Click again"; return; }
            save("profiles", "DELETE", "/profiles/" + E(pr.id), null);
          });
          del.setAttribute("aria-label", "Delete " + pr.name);
          rw.append(del);
        }
        c.append(rw);
        h.append(c);
      }
    }

    // ---------- 4 · edit one profile ----------
    // inScope lists the models a profile's connections allow, as {provider, model, label}.
    function inScope(match) {
      const m = match || {};
      const all = [];
      for (const pv of st.catalog.providers) for (const x of pv.models) all.push({ provider: pv.id, model: x.id, label: x.label || x.id });
      const provs = m.providers || [], singles = m.models || [];
      if (!provs.length && !singles.length) return all;
      return all.filter((x) => provs.includes(x.provider) || singles.includes(x.provider + "/" + x.model));
    }
    const mkey = (v) => (v && v.model ? v.provider + "\u0000" + v.model : "");
    function modelSelect(label, list, cur, onpick, firstLabel) {
      const s = el("select", "f");
      s.setAttribute("aria-label", label);
      const items = list.slice();
      if (cur && cur.model && !items.some((x) => mkey(x) === mkey(cur))) items.push({ provider: cur.provider, model: cur.model, label: modelLabel(cur.provider, cur.model) });
      if (firstLabel) { const o = el("option", "", firstLabel); o.value = ""; s.append(o); }
      for (const x of items) { const o = el("option", "", x.label); o.value = mkey(x); s.append(o); }
      s.value = cur && cur.model ? mkey(cur) : firstLabel ? "" : s.value;
      s.onchange = () => {
        const x = items.find((q) => mkey(q) === s.value);
        onpick(x ? { provider: x.provider, model: x.model } : null);
      };
      return s;
    }
    function drawEditProfile(p) {
      const h = p.box, d = p.draft;
      d.match = d.match || { providers: [], models: [] };
      d.match.providers = d.match.providers || [];
      d.match.models = d.match.models || [];
      d.settings = d.settings || {};
      const s = d.settings;
      const isDefault = d.source === "default";
      const redraw = () => draw("profiles");
      h.append(el("h2", "keep", "Edit profile"), el("p", "hint", "Chats on the connections ticked below start with these settings. Any setting can still be changed for a single chat."));
      h.append(div("sec", "Name"));
      const ni = el("input", "");
      ni.type = "text";
      ni.value = d.name;
      ni.id = "profile-name";
      ni.style.cssText = "width:100%;max-width:360px";
      ni.setAttribute("aria-label", "Name");
      ni.oninput = () => { d.name = ni.value; };
      h.append(ni);
      if (!isDefault) {
        h.append(div("sec", "Use this profile for chats on"), div("muted", "Tick a connection for all its models, including ones it adds later. Open it to tick single models."));
        const pv = div("");
        for (const prov of st.catalog.providers) pv.append(connRow(d, prov, redraw, p.opened || (p.opened = new Set())));
        h.append(pv);
      }
      h.append(div("sec", "Settings for chats in this profile"));
      const scope = inScope(isDefault ? null : d.match);
      const row = (label, node) => { const k = div("kv"); k.append(div("", label)); const w = div(""); w.append(node); k.append(w); h.append(k); };
      const hostLink = el("div", "host-rule-link");
      row("Main model", modelSelect("Main model", scope, s.main, (v) => {
        if (v) s.main = v;
        else delete s.main;
        showHostLink(hostLink, p.backend, v);
      }, "Default"));
      h.append(hostLink);
      showHostLink(hostLink, p.backend, s.main);
      const th = el("select", "f");
      th.setAttribute("aria-label", "Thinking");
      for (const [v, l] of EFFORTS) { const o = el("option", "", l); o.value = v; th.append(o); }
      th.value = s.reasoning_effort || "";
      th.onchange = () => { if (th.value) s.reasoning_effort = th.value; else delete s.reasoning_effort; };
      row("Thinking", th);
      const ap = el("select", "f");
      ap.setAttribute("aria-label", "Before risky commands");
      for (const [v, l] of APPROVALS) { const o = el("option", "", l); o.value = v; ap.append(o); }
      ap.value = s.approvals || "smart";
      ap.onchange = () => { s.approvals = ap.value; };
      row("Before risky commands", ap);
      s.auxiliary = s.auxiliary || {};
      const aux = s.auxiliary;
      const keys = HELPERS.map(([k]) => k);
      const same = keys.every((k) => aux[k] && mkey(aux[k]) === mkey(aux[keys[0]]));
      const allSel = modelSelect("All helpers", scope, same ? aux[keys[0]] : null, (v) => {
        for (const k of keys) { if (v) aux[k] = { ...v }; else delete aux[k]; }
        redraw();
      }, same ? "Default" : "Different for each helper");
      if (!same && keys.some((k) => aux[k])) allSel.options[0].textContent = "Different for each helper";
      else allSel.options[0].textContent = "Default";
      row("All helpers", allSel);
      const hd = el("details", "");
      hd.id = "helpers";
      if (!same && keys.some((k) => aux[k])) hd.open = true;
      hd.append(el("summary", "", "Choose each helper"));
      for (const [k, label] of HELPERS) {
        const q = div("kv");
        q.append(div("", label));
        const w = div("");
        w.append(modelSelect(label, scope, aux[k], (v) => { if (v) aux[k] = v; else delete aux[k]; }, "Default"));
        q.append(w);
        hd.append(q);
      }
      h.append(hd);
      // Standing-rule extraction runs on a subagent route; unset is the instance's default.
      const xs = el("select", "f");
      xs.setAttribute("aria-label", "Standing-rule extraction");
      const xo = (v, l) => { const o = el("option", "", l); o.value = v; xs.append(o); };
      xo("", "Default");
      const picked = (s.rule_extractor_routes || [])[0] || "";
      for (const r of routes()) xo(r.name, titleOf(r));
      if (picked && !route(picked)) xo(picked, picked);
      xs.value = picked;
      xs.onchange = () => { if (xs.value) s.rule_extractor_routes = [xs.value]; else delete s.rule_extractor_routes; };
      row("Standing-rule extraction", xs);

      // subagents
      h.append(div("sec", "Subagents"));
      const chosen = new Set(s.subagent_routes || []);
      const all = routes();
      const inP = (r) => !chosen.size || chosen.has(r.name);
      const ss = el("select", "f");
      ss.setAttribute("aria-label", "Subagents for new chats");
      const addOpt = (v, l) => { const o = el("option", "", l); o.value = v; ss.append(o); };
      addOpt("auto", "Auto (model chooses)");
      for (const r of all) if (inP(r)) addOpt(r.name, "Every subagent on " + titleOf(r));
      for (const r of all) if (inP(r) && r.helper) addOpt("help-" + r.name, r.name + " when stuck");
      addOpt("none", "No subagents");
      ss.value = [...ss.options].some((o) => o.value === (s.subagents || "auto")) ? s.subagents || "auto" : "auto";
      ss.onchange = () => { s.subagents = ss.value; pvr(); };
      row("Choice for new chats", ss);
      h.append(div("sec", "Routes in this profile"), div("muted", "Tick any route, from any connection. A chat in this profile can use the ticked routes first; it can still pick any other route for itself."));
      s.route_auto = s.route_auto || {};
      s.route_descriptions = s.route_descriptions || {};
      const changedShared = new Set(d.shared_changed || []);
      for (const r of all) h.append(routeRow(d, r, chosen, changedShared, redraw, () => pvr()));
      h.append(div("sec", "Limits"));
      const num = (label, key, hint) => {
        const k = div("kv");
        k.append(div("", label));
        const w = div(""), n = el("input", "");
        n.type = "number";
        n.min = 1;
        n.value = s[key] || "";
        n.setAttribute("aria-label", label);
        n.oninput = () => { if (n.value) s[key] = +n.value; else delete s[key]; };
        w.append(n, div("muted", hint));
        k.append(w);
        h.append(k);
      };
      num("Levels of nested helpers", "max_spawn_depth", "How many levels deep a subagent may start helpers of its own.");
      num("Background subagents at once, per chat", "max_concurrent_children", "More than this wait in a queue and start when one of the chat's slots frees.");
      h.append(div("sec", "What the main model reads on Auto in this profile"), div("muted", "Only the routes ticked above."));
      const pvEl = div("read");
      pvEl.id = "pv4";
      h.append(pvEl);
      function pvr() {
        const names2 = all.filter(inP).map((r) => r.name);
        const texts = {};
        for (const [n, v] of Object.entries(s.route_descriptions)) texts[n] = v.text;
        pvEl.textContent = readText(all, chosen.size ? [...chosen].filter((n) => route(n)) : names2, [texts], s.route_auto);
      }
      pvr();
      const a = div("actions");
      const sv = btn("primary", "Save profile", () => {
        if (!d.name.trim()) { p.note = "Give the profile a name."; draw("profiles"); return; }
        const body = { name: d.name.trim(), match: d.match, settings: cleanSettings(s) };
        if (p.editing) save("profiles", "PUT", "/profiles/" + E(p.editing), body, () => { p.view = ""; });
        else save("profiles", "POST", "/profiles", body, () => { p.view = ""; });
      });
      sv.id = "profile-save";
      sv.disabled = st.busy;
      a.append(sv, btn("", "Cancel", () => { p.view = ""; p.note = ""; draw("profiles"); }));
      h.append(a);
    }
    // cleanSettings drops the empty parts, so a profile only holds what it sets.
    function cleanSettings(s) {
      const o = JSON.parse(JSON.stringify(s));
      if (o.auxiliary && !Object.keys(o.auxiliary).length) delete o.auxiliary;
      for (const k of ["route_auto", "route_descriptions"]) if (o[k] && !Object.keys(o[k]).length) delete o[k];
      if (o.subagent_routes && !o.subagent_routes.length) delete o.subagent_routes;
      return o;
    }
    // connRow is one connection with its models, the connection's box
    // three-state: all models (ticked, "including new ones"), some or none.
    function connRow(d, prov, redraw, opened) {
      const wrap = div("prov"), lab = el("label", "opt"), cb = el("input", "");
      cb.type = "checkbox";
      cb.setAttribute("aria-label", prov.name || prov.id);
      cb.dataset.provider = prov.id;
      const m = d.match;
      const all = m.providers.includes(prov.id);
      const text = div("grow", prov.name || prov.id), note = div("muted");
      text.append(note);
      lab.append(cb, text);
      wrap.append(lab);
      const det = el("details", "");
      det.append(el("summary", "", "Models (" + prov.models.length + ")"));
      const subs = [];
      for (const x of prov.models) {
        const l = el("label", "opt"), c = el("input", "");
        c.type = "checkbox";
        c.dataset.model = prov.id + "/" + x.id;
        c.setAttribute("aria-label", x.label || x.id);
        c.checked = all || m.models.includes(prov.id + "/" + x.id);
        subs.push([c, x]);
        l.append(c, div("", x.label || x.id));
        det.append(l);
      }
      // A connection with only some models ticked, or one the person opened, stays open.
      det.open = opened.has(prov.id) || (!all && m.models.some((q) => q.startsWith(prov.id + "/")));
      // Only the person's own opening and closing is remembered, not the one made above.
      det.firstChild.onclick = () => setTimeout(() => { if (det.open) opened.add(prov.id); else opened.delete(prov.id); });
      const sync = () => {
        const n = subs.filter(([c]) => c.checked).length;
        cb.checked = n === subs.length && n > 0;
        cb.indeterminate = n > 0 && n < subs.length;
        note.textContent = n === 0 ? "" : n === subs.length ? "All models, including new ones" : n + " of " + subs.length + " models";
      };
      // store writes the boxes back into match.
      const store = () => {
        m.providers = m.providers.filter((x) => x !== prov.id);
        m.models = m.models.filter((q) => !subs.some(([c]) => c.dataset.model === q));
        const n = subs.filter(([c]) => c.checked).length;
        if (subs.length && n === subs.length) m.providers.push(prov.id);
        else for (const [c] of subs) if (c.checked) m.models.push(c.dataset.model);
      };
      for (const [c] of subs) c.onchange = () => { sync(); store(); redraw(); };
      cb.onchange = () => { for (const [c] of subs) c.checked = cb.checked; sync(); store(); redraw(); };
      sync();
      wrap.append(det);
      return wrap;
    }
    // routeRow is one route's tick with its Auto switch and its description for this profile.
    function routeRow(d, r, chosen, changedShared, redraw, preview) {
      const s = d.settings;
      const box = div("rt"), lb = el("label", "opt"), c = el("input", "");
      c.type = "checkbox";
      c.dataset.route = r.name;
      c.setAttribute("aria-label", r.name);
      const on = chosen.size ? chosen.has(r.name) : true;
      c.checked = on;
      c.onchange = () => {
        // Nothing ticked means every route; the first change makes the list explicit.
        const cur = chosen.size ? new Set(chosen) : new Set(routes().map((x) => x.name));
        if (c.checked) cur.add(r.name); else {
          cur.delete(r.name);
          delete s.route_auto[r.name];
          delete s.route_descriptions[r.name];
          if (s.subagents === r.name || s.subagents === "help-" + r.name) s.subagents = "auto";
        }
        s.subagent_routes = routes().map((x) => x.name).filter((n) => cur.has(n));
        redraw();
      };
      const x = div("grow"), t = div("");
      t.append(el("b", "", r.name), "  " + modelLabel(r.provider, r.model) + " · " + provName(r.provider));
      x.append(t);
      const fl = [r.auto ? "Auto may pick" : "Auto may not pick"];
      if (r.helper) fl.push("can be a when-stuck helper");
      x.append(div("muted", fl.join(" · ")));
      lb.append(c, x);
      box.append(lb);
      if (!on) return box;
      const ap = el("label", "opt"), ac = el("input", "");
      ap.style.cssText = "border-top:0;margin-left:32px;padding:2px 0";
      ac.type = "checkbox";
      ac.dataset.autoRoute = r.name;
      ac.checked = s.route_auto[r.name] != null ? s.route_auto[r.name] : r.auto;
      ac.setAttribute("aria-label", "Auto may pick " + r.name + " in this profile");
      ac.onchange = () => {
        if (ac.checked === r.auto) delete s.route_auto[r.name]; else s.route_auto[r.name] = ac.checked;
        redraw();
      };
      ap.append(ac, div("grow", ac.checked === r.auto ? "Auto may pick this route in this profile" : "Auto may pick this route in this profile (changed from the shared setting)"));
      box.append(ap);
      const own = s.route_descriptions[r.name];
      const det = el("details", "");
      det.dataset.route = r.name;
      if (own) det.open = true;
      const sm = el("summary", "", own ? "Description for this profile (changed)" : "Description for this profile");
      det.append(sm);
      if (own && changedShared.has(r.name)) {
        const sc = div("muted");
        sc.append(el("span", "tag", SHARED), " The shared description of " + r.name + " was edited after this one was written. This profile keeps its own.");
        det.append(sc);
      }
      const w = div("ov"), lab = div("lab"), tag = el("span", "tag", "Changed for this profile"), rs = btn("link", "Use shared text");
      const ta = el("textarea", "");
      ta.rows = 4;
      ta.value = own ? own.text : r.description;
      ta.setAttribute("aria-label", "Description the main model reads for " + r.name);
      const refresh = () => { const c2 = !!s.route_descriptions[r.name]; tag.hidden = !c2; rs.hidden = !c2; sm.textContent = c2 ? "Description for this profile (changed)" : "Description for this profile"; };
      ta.oninput = () => {
        if (ta.value === r.description) delete s.route_descriptions[r.name];
        else s.route_descriptions[r.name] = { text: ta.value, base_at: r.description_at || 0 };
        refresh();
        preview();
      };
      rs.onclick = () => { delete s.route_descriptions[r.name]; ta.value = r.description; refresh(); preview(); };
      // The tag and its link stay on one line, as the mockup draws them.
      const pair = el("span", "pair");
      pair.append(tag, rs);
      lab.append(el("span", "", "Description the main model reads for " + r.name), pair);
      w.append(lab, ta);
      det.append(w);
      refresh();
      box.append(det);
      return box;
    }

    function pane(kind, box) {
      const p = panes[kind] || (panes[kind] = { box, view: "", backend: "", ids: [] });
      p.box = box;
      p.view = "";
      p.note = "";
      p.opened = new Set();
      draw(kind);
      load(kind);
    }
    return { routesPane: (box) => pane("routes", box), profilesPane: (box) => pane("profiles", box) };
  }

  return { create, readText, routeLine, cardText, subLabel };
})();