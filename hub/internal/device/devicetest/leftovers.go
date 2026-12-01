package devicetest

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
)

const (
	keyChat      = "chat"
	keySessionID = "session_id"
)

// Leftover is one item of the fake plugin's leftovers routes.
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
	Sessions  []string          `json:"-"`
}

// LeftoverDecision is the agent's decision of a fake leftover.
type LeftoverDecision struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
}

type leftoverRoutes struct {
	mu      sync.Mutex
	items   []Leftover
	offline map[string]bool
	refuse  map[string]string
}

// mountLeftovers adds GET /leftovers, POST /leftovers/delete and POST
// /leftovers/keep, as the plugin answers them.
func (p *Plugin) mountLeftovers(base string) {
	p.lo = &leftoverRoutes{offline: map[string]bool{}, refuse: map[string]string{}}
	p.gw.Handle("GET "+base+"/leftovers", http.HandlerFunc(p.listLeftovers), true)
	p.gw.Handle("POST "+base+"/leftovers/delete", http.HandlerFunc(p.deleteLeftover), true)
	p.gw.Handle("POST "+base+"/leftovers/keep", http.HandlerFunc(p.keepLeftovers), true)
	p.gw.Handle("POST "+base+"/leftovers/tidy", http.HandlerFunc(p.tidyLeftovers), true)
}

// TidyText is the text of the fake plugin's Tidy up review.
const TidyText = "Review only these leftovers with the leftovers tool and report what you deleted and kept."

// tidyLeftovers answers POST /leftovers/tidy as the plugin does: the
// review's text and kind for a chat that has leftovers, else 404
// nothing_to_review.
func (p *Plugin) tidyLeftovers(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Chat string `json:"chat"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Chat == "" {
		leftoverError(w, http.StatusBadRequest, "bad_request", "chat is required")
		return
	}
	p.record(r, map[string]any{keyChat: body.Chat})
	p.lo.mu.Lock()
	defer p.lo.mu.Unlock()
	i := slices.IndexFunc(p.lo.items, func(it Leftover) bool { return it.Chat == body.Chat })
	if i < 0 {
		leftoverError(w, http.StatusNotFound, "nothing_to_review", "this chat has no leftovers")
		return
	}
	if p.lo.offline[body.Chat] {
		leftoverError(w, http.StatusConflict, "device_offline", "the computer is offline")
		return
	}
	answer(w, map[string]string{keyChat: body.Chat, keySessionID: p.lo.items[i].SessionID, keyKind: "leftovers_review", "text": TidyText})
}

// SetLeftovers sets the leftovers the routes list.
func (p *Plugin) SetLeftovers(items []Leftover) {
	p.lo.mu.Lock()
	defer p.lo.mu.Unlock()
	p.lo.items = slices.Clone(items)
}

// Leftovers returns the leftovers that are still listed.
func (p *Plugin) Leftovers() []Leftover {
	p.lo.mu.Lock()
	defer p.lo.mu.Unlock()
	return slices.Clone(p.lo.items)
}

// LeftoverOffline makes deletes of a chat's paths fail as with the
// computer offline.
func (p *Plugin) LeftoverOffline(chat string) {
	p.lo.mu.Lock()
	defer p.lo.mu.Unlock()
	p.lo.offline[chat] = true
}

// LeftoverOnline undoes LeftoverOffline.
func (p *Plugin) LeftoverOnline(chat string) {
	p.lo.mu.Lock()
	defer p.lo.mu.Unlock()
	delete(p.lo.offline, chat)
}

// RefuseLeftover makes deletes of path fail with delete_refused and msg.
func (p *Plugin) RefuseLeftover(path, msg string) {
	p.lo.mu.Lock()
	defer p.lo.mu.Unlock()
	p.lo.refuse[path] = msg
}

func (p *Plugin) listLeftovers(w http.ResponseWriter, r *http.Request) {
	sid := r.URL.Query().Get("session")
	p.record(r, map[string]any{"session": sid})
	p.lo.mu.Lock()
	out := []Leftover{}
	var total int64
	for _, it := range p.lo.items {
		if sid != "" && it.Chat != sid && it.SessionID != sid && !slices.Contains(it.Sessions, sid) {
			continue
		}
		out = append(out, it)
		total += it.Size
	}
	p.lo.mu.Unlock()
	slices.SortStableFunc(out, func(a, b Leftover) int { return cmp.Or(cmp.Compare(b.Size, a.Size), cmp.Compare(a.Path, b.Path)) })
	answer(w, map[string]any{"items": out, "total_size": total})
}

func leftoverError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	encode(w, map[string]string{keyError: code, keyMessage: msg})
}

func (p *Plugin) deleteLeftover(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Chat string `json:"chat"`
		Path string `json:"path"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Chat == "" || body.Path == "" {
		leftoverError(w, http.StatusBadRequest, "bad_request", "chat and path are required")
		return
	}
	p.record(r, map[string]any{keyChat: body.Chat, keyPath: body.Path})
	p.lo.mu.Lock()
	defer p.lo.mu.Unlock()
	i := slices.IndexFunc(p.lo.items, func(it Leftover) bool { return it.Chat == body.Chat && it.Path == body.Path })
	switch {
	case i < 0:
		leftoverError(w, http.StatusNotFound, "unknown_path", body.Path+" is not a path this chat's agents created")
	case p.lo.offline[body.Chat]:
		leftoverError(w, http.StatusConflict, "device_offline", "the computer is offline")
	case p.lo.refuse[body.Path] != "":
		leftoverError(w, http.StatusUnprocessableEntity, "delete_refused", p.lo.refuse[body.Path])
	default:
		p.lo.items = slices.Delete(p.lo.items, i, i+1)
		answer(w, map[string]bool{"deleted": true})
	}
}

func (p *Plugin) keepLeftovers(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Chat  string   `json:"chat"`
		Paths []string `json:"paths"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Chat == "" {
		leftoverError(w, http.StatusBadRequest, "bad_request", "chat and paths are required")
		return
	}
	p.record(r, map[string]any{keyChat: body.Chat, "paths": body.Paths})
	p.lo.mu.Lock()
	defer p.lo.mu.Unlock()
	kept := []string{}
	keep := "keep"
	for i := range p.lo.items {
		it := &p.lo.items[i]
		if it.Chat == body.Chat && slices.Contains(body.Paths, it.Path) {
			it.User = &keep
			kept = append(kept, it.Path)
		}
	}
	answer(w, map[string]any{"kept": kept})
}
