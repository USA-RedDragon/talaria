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
	mu    sync.Mutex
	one   bool
	chats map[string]*profChat
	puts  []string
	// The Security work profile: its routes, Auto switches and wording.
	secRoutes []string
	secAuto   map[string]bool
	secDesc   map[string]string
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

func profRoutes() []profRoute {
	return []profRoute{
		{routeHaiku, "Haiku 5.5", modelSmall, provLocal, "Claude Haiku 5.5. Fast and the cheapest Claude route.", true, false},
		{"flash", "DeepSeek V4.1 Flash", "remote", "cloud", "DeepSeek V4.1 Flash on DeepInfra, pay per token and very cheap.", false, false},
		{routeKimi, "Kimi K3", modelBig, provLocal, "Kimi K3 on DeepInfra, pay per token.", false, false},
		{"sonnet", "Sonnet 5.5", modelBig, provLocal, "Claude Sonnet 5.5. Normal coding and analysis.", true, false},
		{"opus", "Opus 5.5", modelBig, provLocal, "Claude Opus 5.5. Hard judgment only.", true, true},
	}
}

// helperTasks are the helper models a profile sets.
func helperTasks() []string {
	return []string{"title_generation", "compression", "goal_judge", "approval"}
}

const (
	routeHaiku  = "haiku"
	profDefault = "default"
	profSec     = "p_sec"
	nameDefault = "Default"
	nameSec     = "Security work"
	effHigh     = "high"
	modelSmall  = "small"
	routeKimi   = "kimi"
	provLocal   = "local"
)

func newProfSubs() *profSubs {
	return &profSubs{chats: map[string]*profChat{}, secRoutes: []string{routeHaiku, "flash", routeKimi}, secAuto: map[string]bool{},
		secDesc: map[string]string{routeHaiku: "Claude Haiku 5.5. Fast route for volume work; keep reasoning on Kimi K3."}}
}

func (f *profSubs) chat(s string) *profChat {
	c := f.chats[s]
	if c == nil {
		c = &profChat{profile: profDefault, auto: map[string]bool{}, desc: map[string]string{}, aux: map[string]hub.ModelRef{}}
		if !f.one {
			c.profile = profSec
		}
		f.chats[s] = c
	}
	return c
}

func (f *profSubs) answer(s string) hub.Subagents {
	c := f.chat(s)
	sec := c.profile == profSec
	in := func(n string) bool { return !sec || slices.Contains(f.secRoutes, n) }
	var inP, out []profRoute
	for _, r := range profRoutes() {
		if in(r.name) {
			inP = append(inP, r)
		} else {
			out = append(out, r)
		}
	}
	profAuto := func(r profRoute) bool {
		if v, ok := f.secAuto[r.name]; ok && sec {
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
	name := nameDefault
	if sec {
		profChoice, name = routeKimi, nameSec
		aux := map[string]any{}
		for _, t := range helperTasks() {
			aux[t] = map[string]string{fieldProv: provLocal, keyModel: modelSmall}
		}
		settings = map[string]any{"main": map[string]string{fieldProv: provLocal, keyModel: modelBig}, "reasoning_effort": effHigh,
			"auxiliary": aux, "subagents": routeKimi}
	}
	choice := c.choice
	if choice == "" {
		choice = profChoice
	}
	routes := make([]map[string]any, 0, len(profRoutes()))
	for _, r := range profRoutes() {
		dp := ""
		if sec {
			dp = f.secDesc[r.name]
		}
		routes = append(routes, map[string]any{fieldName: r.name, kTitle: r.title, keyModel: r.model, fieldProv: r.provider,
			"in_profile": in(r.name), "auto_profile": profAuto(r), "auto": r.auto,
			"description_profile": dp, keyDesc: r.desc})
	}
	aux := map[string]any{}
	for k, v := range c.aux {
		aux[k] = v
	}
	ov := map[string]any{"route_auto": c.auto, "route_descriptions": c.desc, "auxiliary": aux}
	profiles := []hub.ProfileRef{{ID: profDefault, Name: nameDefault}}
	if !f.one {
		profiles = []hub.ProfileRef{{ID: profSec, Name: nameSec}, {ID: profDefault, Name: nameDefault}}
	}
	return hub.Subagents{Choice: choice, Choices: choices, ChoiceProfile: profChoice,
		Profile: &hub.ProfileRef{ID: c.profile, Name: name}, Profiles: profiles,
		ProfileSettings: rawJSON(settings), Routes: rawJSON(routes), Overrides: rawJSON(ov)}
}

func rawJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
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
	f.puts = append(f.puts, session+" "+string(rawJSON(ch)))
	c := f.chat(session)
	switch {
	case ch.Choice != "":
		c.choice = ch.Choice
	case ch.Profile != "":
		if ch.Profile != profDefault && ch.Profile != profSec {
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
	def := map[string]any{"id": profDefault, fieldName: nameDefault, "source": profDefault, "settings": map[string]any{}}
	if f.one {
		return map[string]any{"routes": []any{}, "profiles": []any{def}}
	}
	sec := f.answer("__profile_p_sec")
	delete(f.chats, "__profile_p_sec")
	return map[string]any{"routes": []any{}, "profiles": []any{
		map[string]any{"id": profSec, fieldName: nameSec, "source": modeHub, "settings": sec.ProfileSettings}, def}}
}

func (f *profSubs) lastPut() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.puts) == 0 {
		return ""
	}
	return f.puts[len(f.puts)-1]
}
