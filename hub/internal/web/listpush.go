package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// kindSessionsChanged told a page of an earlier hub that the chat list changed; a page
// still asks for the list on it. kindSessionsList carries the list itself (listPushJSON):
// the page draws it with no request. Neither carries an id, so a reconnect still resumes
// from the last chat event.
const (
	kindSessionsChanged = "sessions.changed"
	kindSessionsList    = "sessions.list"
)

// listSafetyEvery is how often a user's open streams look at the chat list with no word
// of a change: a safety net for a change nobody announced (a computer that went
// offline). The service reads Hermes again only when its own list is old. While one of
// the user's backends does not push its changes, they look every listPollEvery.
const (
	listSafetyEvery = 60 * time.Second
	listPollEvery   = 4 * time.Second
)

// listSettle gathers the changes of a burst into one push.
const listSettle = 150 * time.Millisecond

// listListener is the optional part of a service that says when a chat list may have
// changed.
type listListener interface {
	WatchList(ctx context.Context) <-chan struct{}
	ListPushed(backendID string) bool
}

// listPushJSON is a sessions.list push: what GET /api/backends, GET /api/sessions (with
// its headers) and POST /api/places give a page.
type listPushJSON struct {
	Backends    []backendJSON `json:"backends"`
	Sessions    []sessionJSON `json:"sessions"`
	Places      []placeJSON   `json:"places"`
	Unreachable string        `json:"unreachable,omitempty"`
	Refreshing  string        `json:"refreshing,omitempty"`
	Down        string        `json:"down,omitempty"`
}

// listPokes wakes each user's list producer when the user changed something.
type listPokes struct {
	mu sync.Mutex
	by map[string]map[chan struct{}]bool
}

func (p *listPokes) add(user string) (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.by == nil {
		p.by = map[string]map[chan struct{}]bool{}
	}
	if p.by[user] == nil {
		p.by[user] = map[chan struct{}]bool{}
	}
	p.by[user][ch] = true
	return ch, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.by[user], ch)
		if len(p.by[user]) == 0 {
			delete(p.by, user)
		}
	}
}

func (p *listPokes) poke(user string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for ch := range p.by[user] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// listTopic is the bus topic of user's chat list.
func listTopic(user string) string { return "list\x00" + user }

// listProducer pushes user's chat list each time it changed: after a word from the
// service, a change of the user's own, and every listSafetyEvery.
func (s *Server) listProducer(user string) func(ctx context.Context, pub func(pushMsg)) {
	return func(ctx context.Context, pub func(pushMsg)) {
		var changed <-chan struct{}
		l, pushes := s.svc.(listListener)
		if pushes {
			changed = l.WatchList(ctx)
		}
		poked, unpoke := s.listPokes.add(user)
		defer unpoke()
		// every is how long to the next look with no word of a change.
		every := func() time.Duration {
			bs, err := s.svc.Backends(ctx, user)
			if !pushes || err != nil {
				return listPollEvery
			}
			for _, b := range bs {
				if !l.ListPushed(b.ID) {
					return listPollEvery
				}
			}
			return listSafetyEvery
		}
		var last [32]byte
		// A turn that starts or ends changes which account a chat runs on and
		// the usage of the accounts: the page stream's Claude feeds read again.
		var running string
		// The first look is pushed too: a stream that opens again after a drop
		// gets the list it missed (a later stream gets the topic's last push).
		for {
			if data, ok := s.listPush(ctx, user); ok {
				if sum := sha256.Sum256(data); sum != last {
					last = sum
					pub(pushMsg{Kind: kindSessionsList, Data: data})
					if sig := runningSig(data); sig != running {
						if running != "" || sig != "" {
							s.feedPokes.poke(user)
						}
						running = sig
					}
				}
			}
			safety := time.NewTimer(every())
			select {
			case <-ctx.Done():
				safety.Stop()
				return
			case <-changed:
			case <-poked:
			case <-safety.C:
			}
			safety.Stop()
			// The rest of a burst comes with this push.
			select {
			case <-ctx.Done():
				return
			case <-time.After(listSettle):
			}
		}
	}
}

// listPush is user's chat list as a page draws it, or false when it cannot be read now.
func (s *Server) listPush(ctx context.Context, user string) ([]byte, bool) {
	bs, err := s.svc.Backends(ctx, user)
	if err != nil {
		return nil, false
	}
	status := map[string]string{}
	if sr, ok := s.svc.(StatusReporter); ok {
		status, _ = sr.BackendStatus(ctx, user)
	}
	out := listPushJSON{Backends: make([]backendJSON, 0, len(bs)), Places: []placeJSON{}}
	for _, b := range bs {
		out.Backends = append(out.Backends, backendJSON{ID: b.ID, Name: b.Name, Error: status[b.ID]})
	}
	ss, err := s.svc.Sessions(s.listCtx(ctx, user), user)
	ue := hub.Unreachable(err)
	if err != nil && ue == nil {
		return nil, false
	}
	if ue != nil {
		out.Unreachable, out.Refreshing, out.Down = idList(ue.Backends), idList(ue.Pending), idList(ue.Down)
		if len(ss) == 0 && s.sidebars.get(user) == nil {
			return nil, false
		}
	}
	out.Sessions = s.sidebar(ctx, user, ss, ue)
	if s.computers != nil {
		var refs []hub.SessionRef
		for _, x := range out.Sessions {
			if x.Running || x.MessageCount > 0 || x.Archived || x.Pinned {
				refs = append(refs, hub.SessionRef{BackendID: x.BackendID, SessionID: x.ID})
			}
		}
		if len(refs) > maxPlaces {
			refs = refs[:maxPlaces]
		}
		for k, p := range s.computers.Places(ctx, user, refs) {
			out.Places = append(out.Places, placeJSON{SessionRef: k, Place: p})
		}
		slices.SortFunc(out.Places, func(a, b placeJSON) int {
			if a.BackendID != b.BackendID {
				return compareStr(a.BackendID, b.BackendID)
			}
			return compareStr(a.SessionID, b.SessionID)
		})
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, false
	}
	return data, true
}

func compareStr(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// writePush writes a bus message as a stream event with no id.
func writePush(w io.Writer, m pushMsg) error {
	data, err := json.Marshal(sseEvent{Kind: m.Kind, Data: m.Data})
	if err != nil {
		return nil //nolint:nilerr // a message that cannot be written is skipped, the stream goes on
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", data)
	return err
}

// runningSig names the chats of a list push that have a turn running.
func runningSig(data []byte) string {
	var l struct {
		Sessions []struct {
			ID      string `json:"id"`
			Backend string `json:"backend_id"`
			Running bool   `json:"running"`
		} `json:"sessions"`
	}
	if json.Unmarshal(data, &l) != nil {
		return ""
	}
	var b strings.Builder
	for _, x := range l.Sessions {
		if x.Running {
			b.WriteString(x.Backend + "/" + x.ID + ";")
		}
	}
	return b.String()
}
