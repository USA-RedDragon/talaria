package web_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// profSubs is a fake subagent-routes plugin with model profiles, as the
// plugin's session API answers (GET/PUT /sessions/{sid}). With one profile
// it has only Default, as a backend that ships no others.
type profSubs struct {
	mu       sync.Mutex
	one      bool
	chats    map[string]*profChat
	puts     []string
	backends []string
}

type profChat struct {
	profile string
	choice  string
	auto    map[string]bool
	desc    map[string]string
	aux     map[string]hub.ModelRef
}

type profRoute struct {
	name, title, model, provider, desc string
	auto, helper                       bool
}

var profRoutes = []profRoute{
	{"haiku", "Haiku 5.5", "small", "local", "Claude Haiku 5.5. Fast and the cheapest Claude route.", true, false},
	{"flash", "DeepSeek V4.1 Flash", "remote", "cloud", "DeepSeek V4.1 Flash on DeepInfra, pay per token and very cheap.", false, false},
	{"kimi", "Kimi K3", "big", "local", "Kimi K3 on DeepInfra, pay per token.", false, false},
	{"sonnet", "Sonnet 5.5", "big", "local", "Claude Sonnet 5.5. Normal coding and analysis.", true, false},
	{"opus", "Opus 5.5", "big", "local", "Claude Opus 5.5. Hard judgment only.", true, true},
}

// profSecurity is the second profile: three routes, its own model,
// thinking, helpers and the wording of one route.
var profSecurity = struct {
	routes []string
	auto   map[string]bool
	desc   map[string]string
}{[]string{"haiku", "flash", "kimi"}, map[string]bool{}, map[string]string{"haiku": "Claude Haiku 5.5. Fast route for volume work; keep reasoning on Kimi K3."}}

var helperTasks = []string{"title_generation", "compression", "goal_judge", "approval"}

func newProfSubs() *profSubs { return &profSubs{chats: map[string]*profChat{}} }

func (f *profSubs) chat(s string) *profChat {
	c := f.chats[s]
	if c == nil {
		c = &profChat{profile: "default", auto: map[string]bool{}, desc: map[string]string{}, aux: map[string]hub.ModelRef{}}
		if !f.one {
			c.profile = "p_sec"
		}
		f.chats[s] = c
	}
	return c
}

func (f *profSubs) answer(s string) hub.Subagents {
	c := f.chat(s)
	sec := c.profile == "p_sec"
	in := func(n string) bool { return !sec || slices.Contains(profSecurity.routes, n) }
	var inP, out []profRoute
	for _, r := range profRoutes {
		if in(r.name) {
			inP = append(inP, r)
		} else {
			out = append(out, r)
		}
	}
	profAuto := func(r profRoute) bool {
		if v, ok := profSecurity.auto[r.name]; ok && sec {
			return v
		}
		return r.auto
	}
	chatAuto := func(r profRoute) bool {
		if v, ok := c.auto[r.name]; ok {
			return v
		}
		return profAuto(r)
	}
	var picks []string
	for _, r := range append(append([]profRoute{}, inP...), out...) {
		if chatAuto(r) {
			picks = append(picks, r.title)
		}
	}
	list := strings.Join(picks, ", ")
	if len(picks) > 1 {
		list = strings.Join(picks[:len(picks)-1], ", ") + " or " + picks[len(picks)-1]
	}
	choices := []hub.SubagentChoice{{ID: hub.SubagentsAuto, Label: "Auto (model chooses)", Line: "The model picks a route for each subagent: " + list + "."}}
	for _, r := range inP {
		choices = append(choices, hub.SubagentChoice{ID: r.name, Label: r.title, Group: "Every subagent on",
			Line: "Every subagent runs on " + r.title + ", through the connection of its route.", Em: r.title})
	}
	for _, r := range inP {
		if r.helper {
			w := strings.Fields(r.title)[0]
			choices = append(choices, hub.SubagentChoice{ID: "help-" + r.name, Label: w + " when stuck", Group: "Ask for help",
				Line: "Subagents run on the chat's own model; when stuck, it may ask " + r.title + " for help, at most one at a time.", Em: r.title})
		}
	}
	choices = append(choices, hub.SubagentChoice{ID: hub.SubagentsNone, Label: "No subagents", Line: "This chat does not start subagents."})
	for i, r := range out {
		choices = append(choices, hub.SubagentChoice{ID: r.name, Label: r.title, Group: "Other routes, every subagent on",
			Line: "Every subagent runs on " + r.title + ", through the connection of its route.", Em: r.title, Sep: i == 0})
	}
	profChoice := hub.SubagentsAuto
	settings := map[string]any{}
	name := "Default"
	if sec {
		profChoice, name = "kimi", "Security work"
		aux := map[string]any{}
		for _, t := range helperTasks {
			aux[t] = map[string]string{"provider": "local", "model": "small"}
		}
		settings = map[string]any{"main": map[string]string{"provider": "local", "model": "big"}, "reasoning_effort": "high",
			"auxiliary": aux, "subagents": "kimi"}
	}
	choice := c.choice
	if choice == "" {
		choice = profChoice
	}
	routes := []map[string]any{}
	for _, r := range profRoutes {
		dp := ""
		if sec {
			dp = profSecurity.desc[r.name]
		}
		routes = append(routes, map[string]any{"name": r.name, "title": r.title, "model": r.model, "provider": r.provider,
			"in_profile": in(r.name), "auto_profile": profAuto(r), "auto": r.auto,
			"description_profile": dp, "description": r.desc})
	}
	aux := map[string]any{}
	for k, v := range c.aux {
		aux[k] = v
	}
	ov := map[string]any{"route_auto": c.auto, "route_descriptions": c.desc, "auxiliary": aux}
	profiles := []hub.ProfileRef{{ID: "default", Name: "Default"}}
	if !f.one {
		profiles = []hub.ProfileRef{{ID: "p_sec", Name: "Security work"}, {ID: "default", Name: "Default"}}
	}
	return hub.Subagents{Choice: choice, Choices: choices, ChoiceProfile: profChoice,
		Profile: &hub.ProfileRef{ID: c.profile, Name: name}, Profiles: profiles,
		ProfileSettings: rawJSON(settings), Routes: rawJSON(routes), Overrides: rawJSON(ov)}
}

func rawJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func (f *profSubs) ChatSubagents(_ context.Context, _, backendID, session string) (hub.Subagents, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if backendID != "pc" {
		return hub.Subagents{}, hub.ErrNoSubagentRoutes
	}
	return f.answer(session), nil
}

func (f *profSubs) SetChatSubagents(ctx context.Context, user, backendID, session, choice string) (hub.Subagents, error) {
	return f.ChangeChatSubagents(ctx, user, backendID, session, hub.SubagentsChange{Choice: choice})
}

func (f *profSubs) ChangeChatSubagents(_ context.Context, _, _, session string, ch hub.SubagentsChange) (hub.Subagents, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := json.Marshal(ch)
	f.puts = append(f.puts, session+" "+string(b))
	c := f.chat(session)
	switch {
	case ch.Choice != "":
		c.choice = ch.Choice
	case ch.Profile != "":
		if ch.Profile != "default" && ch.Profile != "p_sec" {
			return hub.Subagents{}, hub.ErrBadValue
		}
		*c = profChat{profile: ch.Profile, auto: map[string]bool{}, desc: map[string]string{}, aux: map[string]hub.ModelRef{}}
	}
	for k, v := range ch.RouteAuto {
		if v == nil {
			delete(c.auto, k)
		} else {
			c.auto[k] = *v
		}
	}
	for k, v := range ch.RouteDescriptions {
		if v == nil {
			delete(c.desc, k)
		} else {
			c.desc[k] = *v
		}
	}
	for k, v := range ch.Auxiliary {
		if v == nil {
			delete(c.aux, k)
		} else {
			c.aux[k] = *v
		}
	}
	return f.answer(session), nil
}

func (f *profSubs) allPuts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.puts)
}

// document is the backend's model settings as GET
// /api/backends/{b}/model-settings answers them (the Settings lane's
// route): its profiles with their settings.
func (f *profSubs) document() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	def := map[string]any{"id": "default", "name": "Default", "source": "default", "settings": map[string]any{}}
	if f.one {
		return map[string]any{"routes": []any{}, "profiles": []any{def}}
	}
	sec := f.answer("__profile_p_sec")
	delete(f.chats, "__profile_p_sec")
	return map[string]any{"routes": []any{}, "profiles": []any{
		map[string]any{"id": "p_sec", "name": "Security work", "source": "hub", "settings": sec.ProfileSettings}, def}}
}

func (f *profSubs) lastPut() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.puts) == 0 {
		return ""
	}
	return f.puts[len(f.puts)-1]
}
