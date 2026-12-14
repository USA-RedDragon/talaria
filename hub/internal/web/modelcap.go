package web

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"
)

// A backend backs the Profiles and Subagent routes screens only when its
// subagent-routes plugin says so: its settings answer holds a profiles array
// (or lists "profiles" in capabilities). An older plugin answers with routes
// alone or not at all, and the hub then shows neither screen for it.
const (
	modelCapTTL     = 5 * time.Minute  // how long a yes is kept
	modelCapRetry   = 20 * time.Second // how long a no, or a plugin that did not answer, is kept
	modelCapTimeout = 2 * time.Second
)

type modelCap struct {
	ok bool
	at time.Time
}

// modelCaps keeps, per backend, whether its plugin backs model profiles. It is
// a fact about the backend, never about a user, so one answer serves everyone
// who may use the backend.
type modelCaps struct {
	mu sync.Mutex
	by map[string]modelCap
}

// declaresProfiles reports whether a plugin's settings answer declares model
// profiles.
func declaresProfiles(doc json.RawMessage) bool {
	var d struct {
		Profiles     *json.RawMessage `json:"profiles"`
		Capabilities []string         `json:"capabilities"`
	}
	if json.Unmarshal(doc, &d) != nil {
		return false
	}
	if d.Profiles != nil {
		var list []json.RawMessage
		if json.Unmarshal(*d.Profiles, &list) == nil {
			return true
		}
	}
	return slices.Contains(d.Capabilities, "profiles")
}

// modelSettingsBackends is the backends among ids whose plugin backs model
// profiles, asking each plugin at most once per modelCapTTL (modelCapRetry
// after a no). user is any user of every backend in ids.
func (s *Server) modelSettingsBackends(ctx context.Context, user string, ids []string) []string {
	out := []string{}
	if s.modelSet == nil {
		return out
	}
	yes := make([]bool, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			yes[i] = s.modelCaps.supported(ctx, id, func(ctx context.Context) (json.RawMessage, error) {
				return s.modelSet.ModelSettings(ctx, user, id, "GET", "", nil)
			})
		})
	}
	wg.Wait()
	for i, id := range ids {
		if yes[i] {
			out = append(out, id)
		}
	}
	return out
}

func (c *modelCaps) supported(ctx context.Context, id string, ask func(context.Context) (json.RawMessage, error)) bool {
	c.mu.Lock()
	got, ok := c.by[id]
	c.mu.Unlock()
	if ok {
		ttl := modelCapRetry
		if got.ok {
			ttl = modelCapTTL
		}
		if time.Since(got.at) < ttl {
			return got.ok
		}
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), modelCapTimeout)
	defer cancel()
	doc, err := ask(cctx)
	yes := err == nil && declaresProfiles(doc)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by == nil {
		c.by = map[string]modelCap{}
	}
	c.by[id] = modelCap{ok: yes, at: time.Now()}
	return yes
}

// profileBackends is the backends the user may use whose plugin backs the
// Profiles and Subagent routes screens.
func (s *Server) profileBackends(ctx context.Context, user string) []string {
	if s.modelSet == nil {
		return []string{}
	}
	bs, err := s.svc.Backends(ctx, user)
	if err != nil {
		return []string{}
	}
	ids := make([]string, 0, len(bs))
	for _, b := range bs {
		ids = append(ids, b.ID)
	}
	return s.modelSettingsBackends(ctx, user, ids)
}
