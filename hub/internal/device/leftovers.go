package device

import (
	"context"
	"net/http"
	"net/url"
)

// LeftoverDecision is what the agent decided for a path it left.
type LeftoverDecision struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
}

// Leftover is a file or folder an agent of a chat created that still
// exists (the plugin's GET /leftovers).
type Leftover struct {
	Chat      string            `json:"chat"`
	SessionID string            `json:"session_id"`
	ChatTitle string            `json:"chat_title"`
	Path      string            `json:"path"`
	Dir       bool              `json:"dir"`
	Size      int64             `json:"size"`
	Time      float64           `json:"time"`
	By        string            `json:"by"`
	ByName    string            `json:"by_name"`
	Tool      string            `json:"tool"`
	Command   string            `json:"command"`
	Decision  *LeftoverDecision `json:"decision"`
	User      *string           `json:"user"`
	Machine   string            `json:"machine"`
}

// Leftovers is the plugin's list of leftovers, biggest first.
type Leftovers struct {
	Items     []Leftover `json:"items"`
	TotalSize int64      `json:"total_size"`
}

// Leftovers lists the leftovers of every chat, or of the chat of
// sessionID when it is not "".
func (p *Plugin) Leftovers(ctx context.Context, sessionID string) (Leftovers, error) {
	var out Leftovers
	q := ""
	if sessionID != "" {
		q = "?session=" + url.QueryEscape(sessionID)
	}
	return out, p.callWith(ctx, p.slow(), http.MethodGet, "/leftovers"+q, nil, &out)
}

// DeleteLeftover deletes one leftover of a chat from where it is.
func (p *Plugin) DeleteLeftover(ctx context.Context, chat, path string) error {
	var out struct {
		Deleted bool `json:"deleted"`
	}
	body := struct {
		Chat string `json:"chat"`
		Path string `json:"path"`
	}{chat, path}
	return p.callWith(ctx, p.slow(), http.MethodPost, "/leftovers/delete", body, &out)
}

// KeepLeftovers marks leftovers of a chat as kept by the user and returns
// the paths it marked.
func (p *Plugin) KeepLeftovers(ctx context.Context, chat string, paths []string) ([]string, error) {
	var out struct {
		Kept []string `json:"kept"`
	}
	body := struct {
		Chat  string   `json:"chat"`
		Paths []string `json:"paths"`
	}{chat, paths}
	err := p.call(ctx, http.MethodPost, "/leftovers/keep", body, &out)
	return out.Kept, err
}

// Tidy is the plugin's POST /leftovers/tidy answer: the text of the review
// turn and the injected kind to submit it as.
type Tidy struct {
	Chat      string `json:"chat"`
	SessionID string `json:"session_id"`
	Kind      string `json:"kind"`
	Text      string `json:"text"`
}

// TidyLeftovers asks for the Tidy up review of a chat. It deletes nothing.
func (p *Plugin) TidyLeftovers(ctx context.Context, chat string) (Tidy, error) {
	var out Tidy
	body := struct {
		Chat string `json:"chat"`
	}{chat}
	return out, p.callWith(ctx, p.slow(), http.MethodPost, "/leftovers/tidy", body, &out)
}
