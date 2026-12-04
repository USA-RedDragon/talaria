package web

import (
	"net/http"
	"sync"
)

// builds counts a user's requests by the hub build the page that made them
// runs (the X-Hub-Build header every page sends) and by route, so which code
// each open page runs, and what it asks for, shows in the hub's own numbers.
type builds struct {
	mu sync.Mutex
	by map[string]map[string]map[string]int64 // user, build, route
}

const (
	maxBuilds = 32
	maxRoutes = 64
)

func (b *builds) note(user, build, route string) {
	if len(build) > 64 {
		build = build[:64]
	}
	if build == "" {
		build = "none"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.by == nil {
		b.by = map[string]map[string]map[string]int64{}
	}
	u := b.by[user]
	if u == nil {
		u = map[string]map[string]int64{}
		b.by[user] = u
	}
	r := u[build]
	if r == nil {
		if len(u) >= maxBuilds {
			return
		}
		r = map[string]int64{}
		u[build] = r
	}
	if _, ok := r[route]; ok || len(r) < maxRoutes {
		r[route]++
	}
}

// snapshot is user's counts: requests by build, and by build and route.
func (b *builds) snapshot(user string) (map[string]int64, map[string]map[string]int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	total := map[string]int64{}
	routes := map[string]map[string]int64{}
	for build, rs := range b.by[user] {
		routes[build] = map[string]int64{}
		for route, n := range rs {
			total[build] += n
			routes[build][route] = n
		}
	}
	return total, routes
}

// handleBuilds answers the user's own request counts by build.
func (s *Server) handleBuilds(w http.ResponseWriter, r *http.Request) {
	total, routes := s.builds.snapshot(userFrom(r))
	writeJSON(w, http.StatusOK, map[string]any{"builds": total, "routes": routes, "current": s.version})
}
