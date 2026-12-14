package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// pluginSettings is the subagent-routes plugin's routes and profiles, kept
// in memory: the answers have the shape of GET /settings of the plugin.
// Each backend has its own (see settingsHermes).
type pluginSettings struct {
	mu       sync.Mutex
	clock    int
	routes   []map[string]any
	profiles []map[string]any
	next     int
	calls    []string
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
	profID     = "p_security"
	descHaiku  = "Claude Haiku 5.5. Fast and the cheapest Claude route. Volume work and many parallel tasks."
)

func ref(p, m string) map[string]any { return map[string]any{"provider": p, "model": m} }

func newPluginSettings() *pluginSettings {
	ps := &pluginSettings{clock: 2, next: 1}
	route := func(name, prov, model, desc string, auto, helper bool) map[string]any {
		return map[string]any{"name": name, "title": model, "model": model, "provider": prov, "base_url": "", "description": desc,
			"auto": auto, "helper": helper, "source": "hub", "description_at": 1}
	}
	ps.routes = []map[string]any{
		route("haiku", provClaude, modHaiku, descHaiku, true, false),
		route("flash", provDeep, modFlash, "DeepSeek V4.1 Flash on DeepInfra, pay per token and very cheap.", false, false),
		route("kimi", provDeep, modKimi, "Kimi K3 on DeepInfra, pay per token. Strong open model for real coding and analysis.", false, false),
		route("sonnet", provClaude, modSonnet, "Claude Sonnet 5.5. Normal coding and analysis.", true, false),
		route("opus", provClaude, modOpus, "Claude Opus 5.5. Hard judgment only.", true, true),
		route("fable", provClaude, modFable, "Claude Fable 5.2. Hard judgment only, like opus.", true, true),
	}
	ps.routes[0]["description_at"] = 3
	ps.clock = 3
	ps.profiles = []map[string]any{
		{"id": "default", "name": "Default", "source": "default", "match": map[string]any{"providers": []string{}, "models": []string{}},
			"settings": map[string]any{"main": ref(provClaude, modSonnet), "auxiliary": map[string]any{
				"title_generation": ref(provClaude, modHaiku), "compression": ref(provClaude, modHaiku),
				"goal_judge": ref(provCustom, modQwen), "approval": ref(provCustom, modQwen)}},
			"fence": false, "read_only": false, "shared_changed": []string{}},
		{"id": profID, "name": "Security work", "source": "hub",
			"match": map[string]any{"providers": []string{provCustom}, "models": []string{provDeep + "/" + modKimi, provDeep + "/" + modFlash}},
			"settings": map[string]any{"main": ref(provDeep, modKimi), "reasoning_effort": "high", "approvals": "smart",
				"auxiliary": map[string]any{"title_generation": ref(provCustom, modQwen), "compression": ref(provCustom, modQwen),
					"goal_judge": ref(provCustom, modQwen), "approval": ref(provCustom, modQwen)},
				"subagents": "kimi", "rule_extractor_routes": []string{"kimi"}, "subagent_routes": []string{"haiku", "flash", "kimi"},
				"route_descriptions": map[string]any{"haiku": map[string]any{"text": "Claude Haiku 5.5. Fast route for volume work. Use it for the bulk reading; keep reasoning on Kimi K3.", "base_at": 1}},
				"max_spawn_depth":    2, "max_concurrent_children": 10},
			"fence": false, "read_only": false, "shared_changed": []string{"haiku"}},
		{"id": "p_open", "name": "Open models", "source": "deployment",
			"match":    map[string]any{"providers": []string{provDeep}, "models": []string{}},
			"settings": map[string]any{"subagents": "none"}, "fence": true, "read_only": true, "shared_changed": []string{}},
	}
	return ps
}

func (p *pluginSettings) doc() json.RawMessage {
	for _, pr := range p.profiles {
		var changed []string
		set, _ := pr["settings"].(map[string]any)
		rd, _ := set["route_descriptions"].(map[string]any)
		for name, v := range rd {
			vm, _ := v.(map[string]any)
			base := num(vm["base_at"])
			for _, r := range p.routes {
				if r["name"] == name && num(r["description_at"]) > base {
					changed = append(changed, name)
				}
			}
		}
		if changed == nil {
			changed = []string{}
		}
		pr["shared_changed"] = changed
	}
	return settingsJSON(map[string]any{"routes": p.routes, "profiles": p.profiles})
}

// settingsJSON is v as JSON; the fake's values always encode.
func settingsJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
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

func badReq(code, msg string) error {
	return &hub.ModelSettingsError{Status: http.StatusBadRequest, Code: code, Message: msg}
}

func (p *pluginSettings) call(method, path string, body []byte) (json.RawMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, method+" "+path+" "+string(body))
	var in map[string]any
	_ = json.Unmarshal(body, &in)
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch {
	case path == "":
	case parts[0] == "routes":
		if err := p.changeRoute(method, parts, in); err != nil {
			return nil, err
		}
	case parts[0] == "profiles":
		if err := p.changeProfile(method, parts, in); err != nil {
			return nil, err
		}
		// Like the plugin, a profile's POST and PUT answer the profile alone.
		if method == http.MethodPost || method == http.MethodPut {
			id := parts[len(parts)-1]
			if method == http.MethodPost {
				id, _ = p.profiles[len(p.profiles)-1]["id"].(string)
			}
			for _, pr := range p.profiles {
				if pr["id"] == id {
					return settingsJSON(pr), nil
				}
			}
		}
	}
	return p.doc(), nil
}

func (p *pluginSettings) findRoute(name string) int {
	return slices.IndexFunc(p.routes, func(r map[string]any) bool { return r["name"] == name })
}

func (p *pluginSettings) changeRoute(method string, parts []string, in map[string]any) error {
	switch method {
	case http.MethodPost:
		name, _ := in["name"].(string)
		if name == "" || p.findRoute(name) >= 0 {
			return badReq("bad_name", "A route needs its own name.")
		}
		p.clock++
		if t, _ := in["title"].(string); strings.TrimSpace(t) == "" {
			in["title"] = in["model"]
		}
		in["source"], in["base_url"], in["description_at"] = "hub", "", p.clock
		p.routes = append(p.routes, in)
	case http.MethodPut:
		i := p.findRoute(parts[1])
		if i < 0 {
			return &hub.ModelSettingsError{Status: http.StatusNotFound, Code: "no_route", Message: "No such route."}
		}
		r := p.routes[i]
		if in["description"] != r["description"] {
			p.clock++
			r["description_at"] = p.clock
		}
		for _, k := range []string{"name", "provider", "model", "title", "description", "auto", "helper"} {
			if v, ok := in[k]; ok {
				r[k] = v
			}
		}
		if t, _ := r["title"].(string); t == "" {
			r["title"] = r["model"]
		}
	case http.MethodDelete:
		if i := p.findRoute(parts[1]); i >= 0 {
			p.routes = slices.Delete(p.routes, i, i+1)
		}
	}
	return nil
}

func (p *pluginSettings) changeProfile(method string, parts []string, in map[string]any) error {
	find := func(id string) int {
		return slices.IndexFunc(p.profiles, func(r map[string]any) bool { return r["id"] == id })
	}
	switch method {
	case http.MethodPost:
		if n, _ := in["name"].(string); strings.TrimSpace(n) == "" {
			return badReq("bad_name", "A profile needs a name.")
		}
		if err := p.checkSettings(in["settings"]); err != nil {
			return err
		}
		p.next++
		in["id"], in["source"], in["fence"], in["read_only"], in["shared_changed"] = "p_n"+strconv.Itoa(p.next), "hub", false, false, []string{}
		p.profiles = append(p.profiles, in)
	case http.MethodPut:
		i := find(parts[1])
		if i < 0 || p.profiles[i]["read_only"] == true {
			return badReq("read_only", "That profile is set in the deployment config.")
		}
		if err := p.checkSettings(in["settings"]); err != nil {
			return err
		}
		for _, k := range []string{"name", "match", "settings"} {
			if v, ok := in[k]; ok {
				p.profiles[i][k] = v
			}
		}
	case http.MethodDelete:
		i := find(parts[1])
		if i < 0 || p.profiles[i]["source"] != "hub" {
			return badReq("cannot_delete", "Only a profile made here can be deleted.")
		}
		p.profiles = slices.Delete(p.profiles, i, i+1)
	}
	return nil
}

// checkSettings refuses what the plugin's validate_settings refuses: a
// top-level key it does not know, a helper task other than its four, and a
// rule_extractor_routes entry that is not an existing route.
func (p *pluginSettings) checkSettings(v any) error {
	if v == nil {
		return nil
	}
	set, ok := v.(map[string]any)
	if !ok {
		return badReq("bad_settings", "Settings are a JSON object.")
	}
	known := []string{"main", "reasoning_effort", "approvals", "auxiliary", "subagents", "subagent_routes", "route_auto",
		"route_descriptions", "max_spawn_depth", "max_concurrent_children", "rule_extractor_routes"}
	for k, item := range set {
		if !slices.Contains(known, k) {
			return badReq("bad_settings", "`"+k+"` is not a profile setting.")
		}
		switch k {
		case "auxiliary":
			aux, _ := item.(map[string]any)
			for task := range aux {
				if !slices.Contains([]string{"title_generation", "compression", "goal_judge", "approval"}, task) {
					return badReq("bad_settings", "`auxiliary."+task+"` is not a helper task.")
				}
			}
		case "subagent_routes", "rule_extractor_routes":
			list, ok := item.([]any)
			if !ok {
				return badReq("bad_settings", "`"+k+"` lists route names.")
			}
			for _, n := range list {
				if name, _ := n.(string); p.findRoute(name) < 0 {
					return badReq("bad_settings", "`"+k+"` lists route names.")
				}
			}
		}
	}
	return nil
}

// settingsHermes gives each backend its own plugin state.
type settingsHermes struct {
	mu   sync.Mutex
	by   map[string]*pluginSettings
	user map[string]string // backend -> the only user of it
}

func newSettingsHermes(users map[string]string) *settingsHermes {
	return &settingsHermes{by: map[string]*pluginSettings{}, user: users}
}

func (s *settingsHermes) of(backend string) *pluginSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.by[backend] == nil {
		s.by[backend] = newPluginSettings()
	}
	return s.by[backend]
}

func (s *settingsHermes) ModelSettings(_ context.Context, user, backendID, method, path string, body []byte) (json.RawMessage, error) {
	if s.user[backendID] != user {
		return nil, hub.ErrForbidden
	}
	return s.of(backendID).call(method, path, body)
}
