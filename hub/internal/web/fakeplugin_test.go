package web_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/subagents"
)

// fakePlugin is the subagent-routes plugin of one Hermes, as its dashboard
// API answers under subagents.PluginBase (plugins/subagent-routes/dashboard/
// plugin_api.py): GET /settings, POST /routes, PUT and DELETE /routes/{name},
// POST /profiles, PUT and DELETE /profiles/{id}, GET and PUT
// /sessions/{sid}. One store backs every route, so the Settings screens and
// the chat see the same routes and profiles. It is a device.Requester, so the
// hub reaches it through the real subagents.Service.
type fakePlugin struct {
	mu sync.Mutex
	// old is a plugin from before model profiles: /sessions answers only the
	// choice and its choices, and /settings is not there.
	old        bool
	clock      int
	next       int
	routes     []map[string]any // route rows, in order
	deployment []map[string]any // read-only profiles of the deployment config
	profiles   []map[string]any // the store's profiles: id, name, match, settings
	defaults   map[string]any   // the store's default.settings
	chats      map[string]*fakeChat
	choices    map[string]string
	// main is a chat's main provider and model (its session row).
	main  func(sid string) (string, string)
	calls []string // "METHOD /path body"
	puts  []string // "sid body" of each PUT /sessions/{sid}
}

type fakeChat struct {
	profile   string
	overrides map[string]map[string]any
}

const (
	provClaude = "claude-pool"
	provDeep   = "deepinfra"
	provCustom = "custom-endpoint"
	modHaiku   = "claude-haiku-5-5"
	modSonnet  = "claude-sonnet-5-5"
	modOpus    = "claude-opus-5-5"
	modFable   = "claude-fable-5-2"
	modKimi    = "Kimi K3"
	modFlash   = "DeepSeek V4.1 Flash"
	modQwen    = "Qwen3.6 35B A3B"
	// secID is the Security work profile: the plugin's ids are p_<12 hex>.
	secID       = "p_5ec0de0f1ce5"
	profDefault = "default"
	nameDefault = "Default"
	nameSec     = "Security work"
	routeHaiku  = "haiku"
	routeKimi   = "kimi"
	effHigh     = "high"
	// The mockup's route descriptions (model-profiles-v9.html, ROUTES).
	descHaiku = "Claude Haiku 5.5. Fast and the cheapest Claude route. Volume work and many parallel tasks: searches, reading and summarizing files, data gathering, simple code changes and checks."
	descFlash = "DeepSeek V4.1 Flash on DeepInfra, pay per token and very cheap. Volume work when the Claude accounts are low: searches, reading and summarizing files, data gathering, simple code changes. Weaker than Sonnet on hard agentic work."
	descKimi  = "Kimi K3 on DeepInfra, pay per token. Strong open model for real coding and analysis, close to Sonnet; uses no Claude account limits. Slower to start because it always thinks first."
	descSon   = "Claude Sonnet 5.5. Normal coding and analysis: multi-step changes, debugging with clear evidence, reviews, writing tests. The default choice for real work that is not trivial."
	descOpus  = "Claude Opus 5.5. Hard judgment only: subtle bugs, design decisions, careful reviews of risky changes, or a task a cheaper route already failed. Uses the most of the accounts' limits."
	descFable = "Claude Fable 5.2. Hard judgment only, like opus: a second strong model for the hardest problems, or when opus is stuck. Uses much of the accounts' limits."
	// secHaiku is Security work's own wording of haiku.
	secHaiku = "Claude Haiku 5.5. Fast route for volume work and many parallel tasks: searches, reading and summarizing files, data gathering. Use it for the bulk reading; keep reasoning on Kimi K3."
)

func ref(p, m string) map[string]any { return map[string]any{"provider": p, "model": m} }

// fakeOpts picks the fixture: deployment adds the read-only, fenced "Open
// models" profile; onlyDefault leaves out Security work.
type fakeOpts struct {
	old, deployment, onlyDefault bool
	main                         func(sid string) (string, string)
}

// newFakePlugin has the mockup's routes and profiles.
func newFakePlugin(o fakeOpts) *fakePlugin {
	p := &fakePlugin{old: o.old, clock: 3, next: 1, chats: map[string]*fakeChat{}, choices: map[string]string{}, main: o.main}
	route := func(name, title, prov, model, desc string, auto, helper bool) map[string]any {
		return map[string]any{"name": name, "title": title, "model": model, "provider": prov, "base_url": "", "description": desc,
			"auto": auto, "helper": helper, "source": "hub", "description_at": 1}
	}
	p.routes = []map[string]any{
		route(routeHaiku, "Haiku 5.5", provClaude, modHaiku, descHaiku, true, false),
		route("flash", modFlash, provDeep, modFlash, descFlash, false, false),
		route(routeKimi, modKimi, provDeep, modKimi, descKimi, false, false),
		route("sonnet", "Sonnet 5.5", provClaude, modSonnet, descSon, true, false),
		route("opus", "Opus 5.5", provClaude, modOpus, descOpus, true, true),
		route("fable", "Fable 5.2", provClaude, modFable, descFable, true, true),
	}
	// haiku's shared text was edited after Security work reworded it.
	p.routes[0]["description_at"] = 3
	p.defaults = map[string]any{"main": ref(provClaude, modSonnet), "auxiliary": map[string]any{
		"title_generation": ref(provClaude, modHaiku), "compression": ref(provClaude, modHaiku),
		"goal_judge": ref(provCustom, modQwen), "approval": ref(provCustom, modQwen)}}
	if o.old {
		// Before profiles there was no profile to follow.
		p.defaults = map[string]any{}
	}
	if !o.onlyDefault && !o.old {
		p.profiles = []map[string]any{{"id": secID, "name": nameSec,
			"match": map[string]any{"providers": []any{provCustom}, "models": []any{provDeep + "/" + modKimi, provDeep + "/" + modFlash}},
			"settings": map[string]any{"main": ref(provDeep, modKimi), "reasoning_effort": effHigh, "approvals": "smart",
				"auxiliary": map[string]any{"title_generation": ref(provCustom, modQwen), "compression": ref(provCustom, modQwen),
					"goal_judge": ref(provCustom, modQwen), "approval": ref(provCustom, modQwen)},
				"subagents": routeKimi, "rule_extractor_routes": []any{routeKimi}, "subagent_routes": []any{routeHaiku, "flash", routeKimi},
				"route_descriptions": map[string]any{routeHaiku: map[string]any{"text": secHaiku, "base_at": 1}},
				"max_spawn_depth":    2, "max_concurrent_children": 10}}}
	}
	if o.deployment {
		p.deployment = []map[string]any{{"id": "d_Open models", "name": "Open models", "source": "deployment",
			"match":    map[string]any{"providers": []any{"openrouter"}, "models": []any{}},
			"settings": map[string]any{"subagents": "none", "fence": true}, "fence": true, "read_only": true}}
	}
	return p
}

// fakePlugins gives each backend its own plugin and the hub's real
// subagents.Service in front of them, for Options.Subagents and
// Options.ModelSettings.
func fakePlugins(access subagents.Access, by map[string]*fakePlugin) *subagents.Service {
	rs := map[string]device.Requester{}
	for b, p := range by {
		rs[b] = p
	}
	return subagents.New(subagents.Options{Access: access, Requesters: rs})
}

// allowAll lets every user use every backend.
type allowAll struct{}

func (allowAll) Allowed(context.Context, string, string) error { return nil }

// Request answers like the Hermes dashboard in front of the plugin.
func (p *fakePlugin) Request(_ context.Context, method, path string, body []byte) (*http.Response, error) {
	status, v := p.serve(method, path, body)
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(b))}, nil
}

type storeError struct {
	status      int
	code, model string
}

func bad(code, msg string) *storeError { return &storeError{http.StatusBadRequest, code, msg} }

func (p *fakePlugin) serve(method, full string, body []byte) (int, any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	path := strings.TrimPrefix(full, subagents.PluginBase)
	p.calls = append(p.calls, method+" "+path+" "+string(body))
	var in any
	_ = json.Unmarshal(body, &in)
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	notFound := map[string]any{"detail": "Not Found"}
	if p.old && parts[0] != "sessions" {
		return http.StatusNotFound, notFound
	}
	var err *storeError
	var out any
	switch {
	case path == "/settings" && method == http.MethodGet:
		out = p.settings()
	case parts[0] == "routes":
		name := ""
		if len(parts) > 1 {
			name = parts[1]
		}
		if method == http.MethodDelete {
			err = p.deleteRoute(name)
		} else {
			err = p.saveRoute(method, name, in)
		}
		out = p.settings()
	case parts[0] == "profiles":
		id := ""
		if len(parts) > 1 {
			id = parts[1]
		}
		if method == http.MethodDelete {
			err = p.deleteProfile(id)
			out = p.settings()
		} else {
			id, err = p.saveProfile(method, id, in)
			out = p.profileRow(id)
		}
	case parts[0] == "sessions" && len(parts) == 2:
		sid := parts[1]
		if method == http.MethodPut {
			p.puts = append(p.puts, sid+" "+string(body))
			err = p.editChat(sid, in)
		}
		out = p.answer(sid)
	default:
		return http.StatusNotFound, notFound
	}
	if err != nil {
		return err.status, map[string]any{"error": err.code, "message": err.model}
	}
	return http.StatusOK, out
}

// ---- routes

func (p *fakePlugin) findRoute(name string) int {
	return slices.IndexFunc(p.routes, func(r map[string]any) bool { return r["name"] == name })
}

func (p *fakePlugin) route(name string) map[string]any {
	if i := p.findRoute(name); i >= 0 {
		return p.routes[i]
	}
	return nil
}

func (p *fakePlugin) saveRoute(method, name string, in any) *storeError {
	body, ok := in.(map[string]any)
	if !ok {
		return bad("bad_route", "Send the route as a JSON object.")
	}
	fields := map[string]any{}
	for _, k := range []string{"title", "description", "provider", "model", "base_url"} {
		if v, ok := body[k]; ok {
			s, ok := v.(string)
			if !ok {
				return bad("bad_route", "`"+k+"` must be text.")
			}
			fields[k] = strings.Join(strings.Fields(s), " ")
		}
	}
	for _, k := range []string{"auto", "helper"} {
		if v, ok := body[k]; ok {
			if _, ok := v.(bool); !ok {
				return bad("bad_route", "`"+k+"` must be true or false.")
			}
			fields[k] = v
		}
	}
	complete := func(r map[string]any) bool {
		return r["description"] != "" && r["model"] != "" && (r["provider"] != "" || r["base_url"] != "")
	}
	if method == http.MethodPost {
		n, _ := body["name"].(string)
		if n == "" {
			return bad("bad_route", "A route name is 1-64 letters, digits, dots, dashes or underscores.")
		}
		if p.findRoute(n) >= 0 {
			return &storeError{http.StatusConflict, "exists", "A route named `" + n + "` already exists."}
		}
		p.clock++
		r := map[string]any{"name": n, "title": "", "model": "", "provider": "", "base_url": "", "description": "",
			"auto": true, "helper": false, "source": "hub", "description_at": p.clock}
		for k, v := range fields {
			r[k] = v
		}
		if r["title"] == "" {
			r["title"] = r["model"]
		}
		if !complete(r) {
			return bad("bad_route", "A route needs a description, a model and a connection or base URL.")
		}
		p.routes = append(p.routes, r)
		return nil
	}
	r := p.route(name)
	if r == nil {
		return &storeError{http.StatusNotFound, "not_found", "There is no route `" + name + "`."}
	}
	if d, ok := fields["description"]; ok && d != r["description"] {
		p.clock++
		r["description_at"] = p.clock
	}
	for k, v := range fields {
		r[k] = v
	}
	if t, _ := r["title"].(string); t == "" {
		r["title"] = r["model"]
	}
	if n, ok := body["name"].(string); ok && n != name {
		if p.findRoute(n) >= 0 {
			return &storeError{http.StatusConflict, "exists", "A route named `" + n + "` already exists."}
		}
		r["name"] = n
	}
	return nil
}

func (p *fakePlugin) deleteRoute(name string) *storeError {
	i := p.findRoute(name)
	if i < 0 {
		return &storeError{http.StatusNotFound, "not_found", "There is no route `" + name + "`."}
	}
	p.routes = slices.Delete(p.routes, i, i+1)
	for _, set := range p.holders() {
		for _, k := range []string{"subagent_routes", "rule_extractor_routes"} {
			if l, ok := set[k].([]any); ok {
				set[k] = slices.DeleteFunc(slices.Clone(l), func(x any) bool { return x == name })
			}
		}
		for _, k := range []string{"route_auto", "route_descriptions"} {
			if m, ok := set[k].(map[string]any); ok {
				delete(m, name)
			}
		}
		if set["subagents"] == name || set["subagents"] == "help-"+name {
			delete(set, "subagents")
		}
	}
	return nil
}

func (p *fakePlugin) holders() []map[string]any {
	out := []map[string]any{p.defaults}
	for _, pr := range p.profiles {
		if s, ok := pr["settings"].(map[string]any); ok {
			out = append(out, s)
		}
	}
	return out
}

// ---- profiles

// profileList is every profile in match order, as profile_list: the
// deployment's, the store's, then Default.
func (p *fakePlugin) profileList() []map[string]any {
	out := make([]map[string]any, 0, len(p.deployment)+len(p.profiles)+1)
	out = append(out, p.deployment...)
	for _, pr := range p.profiles {
		out = append(out, map[string]any{"id": pr["id"], "name": pr["name"], "source": "hub", "match": pr["match"],
			"settings": pr["settings"], "fence": false, "read_only": false})
	}
	return append(out, map[string]any{"id": profDefault, "name": nameDefault, "source": "default",
		"match": map[string]any{"providers": []any{"*"}, "models": []any{}}, "settings": p.defaults, "fence": false, "read_only": false})
}

func (p *fakePlugin) sharedChanged(pr map[string]any) []string {
	out := []string{}
	set, _ := pr["settings"].(map[string]any)
	rd, _ := set["route_descriptions"].(map[string]any)
	for _, r := range p.routes {
		v, ok := rd[r["name"].(string)].(map[string]any)
		if ok && num(r["description_at"]) > num(v["base_at"]) {
			out = append(out, r["name"].(string))
		}
	}
	return out
}

func (p *fakePlugin) profileRows() []map[string]any {
	rows := p.profileList()
	for _, r := range rows {
		r["shared_changed"] = p.sharedChanged(r)
	}
	return rows
}

func (p *fakePlugin) profileRow(id string) any {
	for _, r := range p.profileRows() {
		if r["id"] == id {
			return r
		}
	}
	return nil
}

func (p *fakePlugin) settings() map[string]any {
	routes := make([]map[string]any, 0, len(p.routes))
	for _, r := range p.routes {
		c := map[string]any{}
		for k, v := range r {
			c[k] = v
		}
		routes = append(routes, c)
	}
	return map[string]any{"routes": routes, "profiles": p.profileRows()}
}

func num(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

func (p *fakePlugin) validChoice(c string) bool {
	if c == "auto" || c == "none" || p.findRoute(c) >= 0 {
		return true
	}
	r := p.route(strings.TrimPrefix(c, "help-"))
	return strings.HasPrefix(c, "help-") && r != nil && r["helper"] == true
}

func connection(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for k, x := range m {
		if _, ok := x.(string); !ok || (k != "provider" && k != "model") {
			return false
		}
	}
	return true
}

// validate is validate_settings: each key checked, unknown keys refused.
func (p *fakePlugin) validate(v any) (map[string]any, *storeError) {
	set, ok := v.(map[string]any)
	if !ok {
		return nil, bad("bad_settings", "Settings are a JSON object.")
	}
	routeName := func(x any) bool { s, _ := x.(string); return p.findRoute(s) >= 0 }
	for k, item := range set {
		ok := true
		switch k {
		case "main":
			ok = connection(item)
		case "reasoning_effort", "approvals":
			_, ok = item.(string)
		case "auxiliary":
			m, isMap := item.(map[string]any)
			ok = isMap
			for _, c := range m {
				ok = ok && connection(c)
			}
		case "subagents":
			s, _ := item.(string)
			ok = p.validChoice(s)
		case "subagent_routes", "rule_extractor_routes":
			l, isList := item.([]any)
			ok = isList
			for _, x := range l {
				ok = ok && routeName(x)
			}
		case "route_auto":
			m, isMap := item.(map[string]any)
			ok = isMap
			for n, x := range m {
				_, isBool := x.(bool)
				ok = ok && isBool && routeName(n)
			}
		case "route_descriptions":
			m, isMap := item.(map[string]any)
			ok = isMap
			for n, x := range m {
				d, isMap := x.(map[string]any)
				_, isText := d["text"].(string)
				ok = ok && isMap && isText && routeName(n)
				if ok {
					if _, has := d["base_at"]; !has {
						d["base_at"] = p.route(n)["description_at"]
					}
				}
			}
		case "max_spawn_depth", "max_concurrent_children":
			n, isNum := item.(float64)
			ok = isNum && n >= 0 && n == float64(int(n))
		default:
			return nil, bad("bad_settings", "`"+k+"` is not a profile setting.")
		}
		if !ok {
			return nil, bad("bad_settings", "`"+k+"` is not a valid "+k+".")
		}
	}
	return set, nil
}

func (p *fakePlugin) saveProfile(method, id string, in any) (string, *storeError) {
	body, ok := in.(map[string]any)
	if !ok {
		return "", bad("bad_settings", "Send the profile as a JSON object.")
	}
	if method == http.MethodPut {
		var found map[string]any
		for _, pr := range p.profileList() {
			if pr["id"] == id {
				found = pr
			}
		}
		if found == nil {
			return "", &storeError{http.StatusNotFound, "not_found", "There is no such profile."}
		}
		if found["read_only"] == true {
			return "", bad("read_only", "This profile is set in the deployment config.")
		}
	}
	if _, has := body["name"]; has || method == http.MethodPost {
		if n, _ := body["name"].(string); strings.TrimSpace(n) == "" {
			return "", bad("bad_settings", "A profile needs a name.")
		}
	}
	var set map[string]any
	if s, has := body["settings"]; has || method == http.MethodPost {
		if !has {
			s = map[string]any{}
		}
		var err *storeError
		if set, err = p.validate(s); err != nil {
			return "", err
		}
	}
	if id == profDefault {
		if set != nil {
			p.defaults = set
		}
		return id, nil
	}
	if method == http.MethodPost {
		p.next++
		id = fmt.Sprintf("p_%012x", p.next)
		p.profiles = append(p.profiles, map[string]any{"id": id, "name": "", "match": map[string]any{"providers": []any{}, "models": []any{}},
			"settings": map[string]any{}})
	}
	i := slices.IndexFunc(p.profiles, func(pr map[string]any) bool { return pr["id"] == id })
	if n, ok := body["name"].(string); ok {
		p.profiles[i]["name"] = strings.Join(strings.Fields(n), " ")
	}
	if m, ok := body["match"].(map[string]any); ok {
		p.profiles[i]["match"] = map[string]any{"providers": orEmpty(m["providers"]), "models": orEmpty(m["models"])}
	}
	if set != nil {
		p.profiles[i]["settings"] = set
	}
	return id, nil
}

func orEmpty(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{}
}

func (p *fakePlugin) deleteProfile(id string) *storeError {
	i := slices.IndexFunc(p.profiles, func(pr map[string]any) bool { return pr["id"] == id })
	if i < 0 {
		if id == profDefault || slices.ContainsFunc(p.deployment, func(d map[string]any) bool { return d["id"] == id }) {
			return bad("read_only", "Default and deployment profiles cannot be deleted.")
		}
		return &storeError{http.StatusNotFound, "not_found", "There is no such profile."}
	}
	p.profiles = slices.Delete(p.profiles, i, i+1)
	for _, c := range p.chats {
		if c.profile == id {
			c.profile, c.overrides = "", nil
		}
	}
	return nil
}

// ---- one chat

func matches(pr map[string]any, provider, model string) bool {
	m, _ := pr["match"].(map[string]any)
	has := func(l any, s string) bool {
		for _, x := range orEmpty(l) {
			if xs, _ := x.(string); strings.EqualFold(xs, s) && s != "" {
				return true
			}
		}
		return false
	}
	return has(m["providers"], "*") || has(m["providers"], provider) || has(m["models"], model) || has(m["models"], provider+"/"+model)
}

type chatState struct {
	profile                map[string]any
	settings               map[string]any
	locked                 bool
	offered                []map[string]any
	profileRoutes, order   []string
	auto                   []string
	descriptions           map[string]string
	choice                 string
	overrides              map[string]map[string]any
	profileAuto, profileTx map[string]any
}

func (p *fakePlugin) state(sid string) chatState {
	profiles := p.profileList()
	c := p.chats[sid]
	if c == nil {
		c = &fakeChat{}
	}
	prov, model := "", ""
	if len(profiles) > 1 && p.main != nil {
		prov, model = p.main(sid)
	}
	var st chatState
	for _, pr := range profiles {
		if pr["fence"] == true && matches(pr, prov, model) {
			st.profile, st.locked = pr, true
			break
		}
	}
	if st.profile == nil {
		for _, pr := range profiles {
			if pr["id"] == c.profile {
				st.profile = pr
			}
		}
	}
	if st.profile == nil {
		for _, pr := range profiles {
			if matches(pr, prov, model) {
				st.profile = pr
				break
			}
		}
	}
	st.offered = profiles
	if st.locked {
		st.offered = []map[string]any{st.profile}
	}
	st.settings, _ = st.profile["settings"].(map[string]any)
	st.overrides = c.overrides
	if st.overrides == nil {
		st.overrides = map[string]map[string]any{}
	}
	names := make([]string, 0, len(p.routes))
	for _, r := range p.routes {
		names = append(names, r["name"].(string))
	}
	if l, ok := st.settings["subagent_routes"].([]any); ok {
		for _, n := range names {
			if slices.Contains(l, any(n)) {
				st.profileRoutes = append(st.profileRoutes, n)
			}
		}
	} else {
		st.profileRoutes = names
	}
	st.order = slices.Clone(st.profileRoutes)
	if st.profile["fence"] != true {
		for _, n := range names {
			if !slices.Contains(st.profileRoutes, n) {
				st.order = append(st.order, n)
			}
		}
	}
	st.profileAuto, _ = st.settings["route_auto"].(map[string]any)
	st.profileTx, _ = st.settings["route_descriptions"].(map[string]any)
	for _, n := range st.order {
		on, _ := p.route(n)["auto"].(bool)
		if v, ok := st.profileAuto[n].(bool); ok {
			on = v
		}
		if v, ok := st.overrides["route_auto"][n].(bool); ok {
			on = v
		}
		if on {
			st.auto = append(st.auto, n)
		}
	}
	st.descriptions = map[string]string{}
	for _, n := range names {
		d, _ := p.route(n)["description"].(string)
		if v, ok := st.profileTx[n].(map[string]any); ok {
			if t, _ := v["text"].(string); t != "" {
				d = t
			}
		}
		if t, ok := st.overrides["route_descriptions"][n].(string); ok && strings.TrimSpace(t) != "" {
			d = t
		}
		st.descriptions[n] = d
	}
	fallback, _ := st.settings["subagents"].(string)
	stored := p.choices[sid]
	switch {
	case stored != "" && p.validChoice(stored):
		st.choice = stored
	case stored == "" && fallback != "" && p.validChoice(fallback):
		st.choice = fallback
	default:
		st.choice = "auto"
	}
	return st
}

func pickList(titles []string) string {
	if len(titles) < 2 {
		return strings.Join(titles, "")
	}
	return strings.Join(titles[:len(titles)-1], ", ") + " or " + titles[len(titles)-1]
}

// choiceList is choices(): Auto, the profile's routes, their helpers, No
// subagents, then the other routes after a line.
func (p *fakePlugin) choiceList(st chatState) []map[string]any {
	titles := []string{}
	for _, n := range st.auto {
		titles = append(titles, p.route(n)["title"].(string))
	}
	routeChoice := func(r map[string]any, group string) map[string]any {
		t := r["title"].(string)
		line := "Every subagent runs on " + t + "."
		if pv, _ := r["provider"].(string); pv != "" {
			line = "Every subagent runs on " + t + ", through " + pv + "."
		}
		return map[string]any{"id": r["name"], "label": t, "group": group, "line": line, "em": t}
	}
	out := []map[string]any{{"id": "auto", "label": "Auto (model chooses)", "group": "",
		"line": "The model picks a route for each subagent: " + pickList(titles) + ".", "em": ""}}
	for _, n := range st.profileRoutes {
		out = append(out, routeChoice(p.route(n), "Every subagent on"))
	}
	for _, n := range st.profileRoutes {
		if r := p.route(n); r["helper"] == true {
			t := r["title"].(string)
			out = append(out, map[string]any{"id": "help-" + n, "label": strings.Fields(t)[0] + " when stuck", "group": "Ask for help",
				"line": "Subagents run on the chat's own model; when stuck, it may ask " + t + " for help, at most one at a time.", "em": t})
		}
	}
	out = append(out, map[string]any{"id": "none", "label": "No subagents", "group": "", "line": "This chat does not start subagents.", "em": ""})
	if st.profile["fence"] == true {
		return out
	}
	first := true
	for _, n := range st.order {
		if slices.Contains(st.profileRoutes, n) {
			continue
		}
		c := routeChoice(p.route(n), "Other routes, every subagent on")
		if first {
			c["sep"], first = true, false
		}
		out = append(out, c)
	}
	return out
}

// answer is session_answer: what the chat's strip and sheet show.
func (p *fakePlugin) answer(sid string) map[string]any {
	st := p.state(sid)
	if p.old {
		return map[string]any{"choice": st.choice, "choices": p.choiceList(st)}
	}
	rows := []map[string]any{}
	for _, n := range st.order {
		r := p.route(n)
		autoP, _ := r["auto"].(bool)
		if v, ok := st.profileAuto[n].(bool); ok {
			autoP = v
		}
		dp, _ := r["description"].(string)
		if v, ok := st.profileTx[n].(map[string]any); ok {
			if t, _ := v["text"].(string); t != "" {
				dp = t
			}
		}
		rows = append(rows, map[string]any{"name": n, "title": r["title"], "model": r["model"], "provider": r["provider"],
			"in_profile": slices.Contains(st.profileRoutes, n), "auto_profile": autoP, "auto": slices.Contains(st.auto, n),
			"description_profile": dp, "description": st.descriptions[n]})
	}
	cp, _ := st.settings["subagents"].(string)
	if !p.validChoice(cp) {
		cp = "auto"
	}
	offered := []map[string]any{}
	for _, pr := range st.offered {
		offered = append(offered, map[string]any{"id": pr["id"], "name": pr["name"]})
	}
	ov := map[string]any{}
	for _, k := range []string{"route_auto", "route_descriptions", "auxiliary"} {
		m := map[string]any{}
		for n, v := range st.overrides[k] {
			m[n] = v
		}
		ov[k] = m
	}
	return map[string]any{"choice": st.choice, "choices": p.choiceList(st), "choice_profile": cp,
		"profile": map[string]any{"id": st.profile["id"], "name": st.profile["name"]}, "profiles": offered,
		"profile_locked": st.locked, "profile_settings": st.settings, "routes": rows, "overrides": ov}
}

// editChat is put_choice and edit_chat.
func (p *fakePlugin) editChat(sid string, in any) *storeError {
	body, ok := in.(map[string]any)
	if !ok || len(body) == 0 {
		return bad("bad_choice", "Send choice, profile, route_auto, route_descriptions or auxiliary.")
	}
	st := p.state(sid)
	offered := func(st chatState) bool {
		c, _ := body["choice"].(string)
		return slices.ContainsFunc(p.choiceList(st), func(x map[string]any) bool { return x["id"] == c })
	}
	if _, only := body["choice"]; only && len(body) == 1 {
		if !offered(st) {
			return bad("bad_choice", "That is not a Subagents choice here.")
		}
		p.choices[sid] = body["choice"].(string)
		return nil
	}
	c := p.chats[sid]
	if c == nil {
		c = &fakeChat{}
	}
	next := &fakeChat{profile: c.profile, overrides: map[string]map[string]any{}}
	for k, m := range c.overrides {
		next.overrides[k] = map[string]any{}
		for n, v := range m {
			next.overrides[k][n] = v
		}
	}
	clear := false
	if v, has := body["profile"]; has {
		pid, _ := v.(string)
		if !slices.ContainsFunc(p.profileList(), func(pr map[string]any) bool { return pr["id"] == pid }) {
			return bad("bad_profile", "There is no such profile.")
		}
		if st.locked && pid != st.profile["id"] {
			return bad("fenced", "This chat runs on a model the "+st.profile["name"].(string)+" profile fences, so it keeps that profile.")
		}
		if pid != st.profile["id"] || (c.profile != "" && c.profile != pid) {
			next.overrides, clear = map[string]map[string]any{}, true
		}
		next.profile = pid
	}
	for _, k := range []string{"route_auto", "route_descriptions", "auxiliary"} {
		v, has := body[k]
		if !has {
			continue
		}
		m, ok := v.(map[string]any)
		if !ok {
			return bad("bad_"+k, "`"+k+"` is a JSON object.")
		}
		held := next.overrides[k]
		if held == nil {
			held = map[string]any{}
		}
		for n, x := range m {
			if k != "auxiliary" && p.findRoute(n) < 0 {
				return bad("bad_"+k, "`"+k+"` names routes.")
			}
			if s, isText := x.(string); x == nil || (isText && strings.TrimSpace(s) == "") {
				delete(held, n)
			} else if isText {
				held[n] = strings.Join(strings.Fields(s), " ")
			} else {
				held[n] = x
			}
		}
		next.overrides[k] = held
	}
	p.chats[sid] = next
	if clear {
		delete(p.choices, sid)
	}
	if ch, has := body["choice"].(string); has {
		if !offered(p.state(sid)) {
			return bad("bad_choice", "That is not a Subagents choice here.")
		}
		p.choices[sid] = ch
	}
	return nil
}

// ---- for the tests

func (p *fakePlugin) allPuts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.puts)
}

func (p *fakePlugin) lastPut() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.puts) == 0 {
		return ""
	}
	return p.puts[len(p.puts)-1]
}

func (p *fakePlugin) allCalls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

// doc is GET /settings, decoded.
func (p *fakePlugin) doc() (routes, profiles []map[string]any) {
	_, v := p.serve(http.MethodGet, subagents.PluginBase+"/settings", nil)
	b, _ := json.Marshal(v)
	var d struct{ Routes, Profiles []map[string]any }
	_ = json.Unmarshal(b, &d)
	return d.Routes, d.Profiles
}
