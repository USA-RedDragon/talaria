package hub

import (
	"context"
	"encoding/json"
	"errors"
)

// Subagents choices that every backend with the subagent-routes plugin
// offers. The others are route names and "help-" plus a route name.
const (
	SubagentsAuto = "auto"
	SubagentsNone = "none"
)

// SubagentChoice is one choice of a chat's Subagents picker. Line says
// what it means, and Em is the part of Line to show in bold.
type SubagentChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Group string `json:"group,omitempty"`
	Line  string `json:"line"`
	Em    string `json:"em,omitempty"`
	// Sep marks the first choice of the routes outside the chat's
	// profile; the picker draws a line before it.
	Sep bool `json:"sep,omitempty"`
}

// ProfileRef names a model profile of a backend.
type ProfileRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ModelRef is one model of a provider.
type ModelRef struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// Subagents is a chat's Subagents setting: which model routes its
// subagents may use, and the choices it can take. A plugin with model
// profiles also says which profile the chat follows and what it changed
// for itself; the hub passes those fields to the page as they are.
type Subagents struct {
	Choice  string           `json:"choice"`
	Choices []SubagentChoice `json:"choices"`

	ChoiceProfile   string          `json:"choice_profile,omitempty"`
	Profile         *ProfileRef     `json:"profile,omitempty"`
	Profiles        []ProfileRef    `json:"profiles,omitempty"`
	ProfileLocked   bool            `json:"profile_locked,omitempty"`
	ProfileSettings json.RawMessage `json:"profile_settings,omitempty"`
	Routes          json.RawMessage `json:"routes,omitempty"`
	Overrides       json.RawMessage `json:"overrides,omitempty"`
}

// SubagentsChange is one change to a chat's Subagents and profile
// settings: exactly one field is set. A nil map value means "use the
// profile's setting" again.
type SubagentsChange struct {
	Choice            string               `json:"choice,omitempty"`
	Profile           string               `json:"profile,omitempty"`
	RouteAuto         map[string]*bool     `json:"route_auto,omitempty"`
	RouteDescriptions map[string]*string   `json:"route_descriptions,omitempty"`
	Auxiliary         map[string]*ModelRef `json:"auxiliary,omitempty"`
}

// Kinds is how many fields of the change are set.
func (c SubagentsChange) Kinds() int {
	n := 0
	for _, set := range []bool{c.Choice != "", c.Profile != "", len(c.RouteAuto) > 0, len(c.RouteDescriptions) > 0, len(c.Auxiliary) > 0} {
		if set {
			n++
		}
	}
	return n
}

// Current is the choice the chat has, or false when it is not listed.
func (s Subagents) Current() (SubagentChoice, bool) {
	for _, c := range s.Choices {
		if c.ID == s.Choice {
			return c, true
		}
	}
	return SubagentChoice{}, false
}

// SubagentRoutes reads and sets the Subagents setting of chats on
// backends that run the subagent-routes plugin.
type SubagentRoutes interface {
	ChatSubagents(ctx context.Context, user, backendID, sessionID string) (Subagents, error)
	SetChatSubagents(ctx context.Context, user, backendID, sessionID, choice string) (Subagents, error)
	// ChangeChatSubagents makes one change: the choice, the profile, or
	// what the chat changed for itself.
	ChangeChatSubagents(ctx context.Context, user, backendID, sessionID string, c SubagentsChange) (Subagents, error)
}

// ErrNoSubagentRoutes is a backend whose Hermes has no subagent-routes
// plugin.
var ErrNoSubagentRoutes = errors.New("this agent server has no subagent-routes plugin")
