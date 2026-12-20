package fstrack

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const dockerSocket = "/var/run/docker.sock"

func (s *Server) procs(cg string) []Proc {
	if s.o.Procs != nil {
		return s.o.Procs(cg)
	}
	return cgroupProcs(filepath.Join(s.o.CgroupRoot, cg))
}

// cgroupProcs lists the processes of the cgroup directory dir and of the
// cgroups below it.
func cgroupProcs(dir string) []Proc {
	var out []Proc
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil //nolint:nilerr // a cgroup that went away has no processes
		}
		b, err := os.ReadFile(filepath.Join(p, "cgroup.procs"))
		if err != nil {
			return nil //nolint:nilerr // see above
		}
		for f := range strings.FieldsSeq(string(b)) {
			pid, err := strconv.Atoi(f)
			if err != nil {
				continue
			}
			out = append(out, readProc(pid))
		}
		return nil
	})
	return out
}

func readProc(pid int) Proc {
	p := Proc{PID: pid}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); err == nil {
		p.Comm = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
		p.Argv = strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
	}
	return p
}

func (s *Server) linked(a, b int) bool {
	if s.o.Linked != nil {
		return s.o.Linked(a, b)
	}
	return stdioLinked(a, b)
}

// stdioLinked reports whether process b has a pipe in its standard
// streams that process a also holds, or a pty slave whose master a holds.
func stdioLinked(a, b int) bool {
	mine := map[string]bool{}
	ptys := map[string]bool{}
	ents, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", a))
	if err != nil {
		return false
	}
	// A command's output often goes to a file: the unit then writes to the
	// same file as the systemd-run that started it.
	for fd := 0; fd <= 2; fd++ {
		if l, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", a, fd)); err == nil && strings.HasPrefix(l, "/") && !strings.HasPrefix(l, "/dev/") {
			mine[l] = true
		}
	}
	for _, e := range ents {
		l, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%s", a, e.Name()))
		if err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(l, "pipe:["):
			mine[l] = true
		case l == "/dev/ptmx":
			info, err := os.ReadFile(fmt.Sprintf("/proc/%d/fdinfo/%s", a, e.Name()))
			if err != nil {
				continue
			}
			for line := range strings.SplitSeq(string(info), "\n") {
				if v, ok := strings.CutPrefix(line, "tty-index:"); ok {
					ptys["/dev/pts/"+strings.TrimSpace(v)] = true
				}
			}
		}
	}
	for fd := 0; fd <= 2; fd++ {
		l, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%d", b, fd))
		if err != nil {
			continue
		}
		if mine[l] || ptys[l] {
			return true
		}
	}
	return false
}

func (s *Server) docker(ctx context.Context, id string) (DockerInfo, error) {
	if s.o.Docker != nil {
		return s.o.Docker(id)
	}
	return dockerInspect(ctx, dockerSocket, id)
}

func dockerInspect(ctx context.Context, socket, id string) (DockerInfo, error) {
	cl := &http.Client{Timeout: 700 * time.Millisecond, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/containers/"+id+"/json", nil)
	if err != nil {
		return DockerInfo{}, err
	}
	resp, err := cl.Do(req)
	if err != nil {
		return DockerInfo{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return DockerInfo{}, fmt.Errorf("docker answered %s", resp.Status)
	}
	var v struct {
		Name       string
		HostConfig struct {
			Binds  []string
			Mounts []struct{ Source string }
		}
		Mounts []struct{ Source string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return DockerInfo{}, err
	}
	info := DockerInfo{Name: v.Name}
	for _, b := range v.HostConfig.Binds {
		if i := strings.IndexByte(b, ':'); i > 0 {
			info.Sources = append(info.Sources, b[:i])
		}
	}
	for _, m := range v.HostConfig.Mounts {
		info.Sources = append(info.Sources, m.Source)
	}
	for _, m := range v.Mounts {
		info.Sources = append(info.Sources, m.Source)
	}
	return info, nil
}

func within(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

// cgroupMade decides what a new cgroup is. s.mu is held.
func (s *Server) cgroupMade(ctx context.Context, e Event) {
	if s.byCg[e.Cgroup] != nil {
		return // already registered directly; never unwatch it as an adoption
	}
	p := path.Clean("/" + e.Path)
	a := &adoption{id: e.Cgroup, path: p, uid: -1}
	for _, w := range s.watches {
		if within(p, w.cgroup) {
			a.w = w
		}
	}
	for _, b := range s.adopt {
		if b.w != nil && within(p, b.path) {
			a.w = b.w
		}
	}
	keep := a.w != nil
	base := path.Base(p)
	service, scope := strings.HasSuffix(base, ".service"), strings.HasSuffix(base, ".scope")
	if m := userUnitPrefix.FindStringSubmatch(p); !keep && m != nil && (service || scope) {
		uid, _ := strconv.Atoi(m[1])
		a.uid = int64(uid)
		var named []*watch
		for _, w := range s.watches {
			if int64(w.uid) != a.uid {
				continue
			}
			for _, pr := range s.procs(w.cgroup) {
				if !isSystemdRun(pr) {
					continue
				}
				unit, asScope := systemdRunUnit(pr.Argv), systemdRunScope(pr.Argv)
				if sameUnit(unit, base, asScope) {
					named = append(named, w)
					break
				}
				if scope && asScope && unit == "" {
					if a.cands == nil {
						a.cands = map[int]*watch{}
					}
					a.cands[pr.PID] = w
				}
			}
		}
		switch {
		case len(named) == 1:
			a.w = named[0]
			keep = true
		case len(named) == 0 && service && strings.HasPrefix(base, "run-"):
			keep = true // proven by the stdio of its first process
			go s.proveRunUnit(a.id, p)
		case len(named) == 0 && len(a.cands) > 0:
			keep = true // proven by the systemd-run process found in it
			go s.proveRunUnit(a.id, p)
		}
	}
	if g := dockerScope.FindStringSubmatch(base); !keep && g != nil {
		keep = s.dockerOwner(ctx, a, g[1])
	}
	if !keep {
		_, _ = s.src.Unwatch(a.id)
		return
	}
	s.adopt[a.id] = a
}

// dockerOwner ties a container to the one watch whose docker command names
// it. It notes on the watches that run a docker command when it cannot.
func (s *Server) dockerOwner(ctx context.Context, a *adoption, id string) bool {
	type cand struct {
		w *watch
		p Proc
	}
	var cands []cand
	for _, w := range s.watches {
		for _, pr := range s.procs(w.cgroup) {
			if isDockerCLI(pr) {
				cands = append(cands, cand{w, pr})
			}
		}
	}
	if len(cands) == 0 {
		return false
	}
	var owners []*watch
	info, err := s.docker(ctx, id)
	if err == nil {
		for _, c := range cands {
			if dockerLinks(c.p, info) && !containsWatch(owners, c.w) {
				owners = append(owners, c.w)
			}
		}
	}
	if len(owners) == 1 {
		a.w = owners[0]
		a.docker = id
		return true
	}
	note := fmt.Sprintf("container %s started while this command ran but is not tied to it by its --name or a bind mount, so its files are not attributed", id[:12])
	for _, c := range cands {
		if !slicesContains(c.w.notes, note) {
			c.w.notes = append(c.w.notes, note)
		}
	}
	return false
}

func containsWatch(l []*watch, w *watch) bool {
	for _, x := range l {
		if x == w {
			return true
		}
	}
	return false
}

func slicesContains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// route gives a confirmed change to the watch it belongs to. s.mu is held.
func (s *Server) route(c Change) {
	if s.pseudo(c) {
		return
	}
	if w := s.byCg[c.Cgroup]; w != nil {
		w.tree.Apply(c)
		return
	}
	a := s.adopt[c.Cgroup]
	if a == nil {
		return
	}
	if a.w == nil {
		s.link(a, int(c.PID))
	}
	if a.w != nil {
		for _, old := range a.changes {
			a.w.tree.Apply(old)
		}
		a.changes = nil
		a.w.tree.Apply(c)
		return
	}
	if len(a.changes) >= maxPending {
		a.over = true
		return
	}
	a.changes = append(a.changes, c)
}

// link tries to prove, from a process of the new cgroup, which watched
// systemd-run started it: the systemd-run --scope process itself, or for a
// run-*.service exactly one systemd-run that holds the process's pipe or pty.
func (s *Server) link(a *adoption, pid int) {
	if w := a.cands[pid]; w != nil && s.watches[w.id] == w {
		a.w = w
		return
	}
	base := path.Base(a.path)
	if a.uid < 0 || !strings.HasPrefix(base, "run-") || !strings.HasSuffix(base, ".service") {
		return
	}
	var owners []*watch
	for _, w := range s.watches {
		if int64(w.uid) != a.uid {
			continue
		}
		for _, pr := range s.procs(w.cgroup) {
			if isSystemdRun(pr) && systemdRunUnit(pr.Argv) == "" && s.linked(pr.PID, pid) {
				owners = append(owners, w)
				break
			}
		}
	}
	if len(owners) == 1 {
		a.w = owners[0]
	}
}

// cgroupGone forgets a removed cgroup.
func (s *Server) cgroupGone(id uint64) {
	if s.byCg[id] != nil {
		return
	}
	a := s.adopt[id]
	delete(s.adopt, id)
	lost, _ := s.src.Unwatch(id)
	if a != nil && a.w != nil {
		a.w.adoptedLost += lost
		if a.over {
			a.w.tree.overflow = true // some changes were dropped while waiting for proof
		}
	}
}

// dropAdopted forgets the cgroups of w, and every one still waiting for
// proof once no watch is left. s.mu is held.
func (s *Server) dropAdopted(w *watch) {
	for id, a := range s.adopt {
		if a.w == w || len(s.watches) == 0 && a.w == nil {
			s.cgroupGone(id)
		}
	}
}

// proveRunUnit watches a new run-*.service cgroup for its processes, which
// can end before the events of its files are read, and links the unit to
// the one watched systemd-run that shares a pipe or pty with one of them.
// The unit's first process is the manager's helper: until it has set up
// its stdio and exec'd, its descriptors are unreadable or not yet the
// pipe, so every process is looked at again until one links, the unit has
// ended, or the time is up.
func (s *Server) proveRunUnit(id uint64, cg string) {
	deadline := time.Now().Add(3 * time.Second)
	seen := false
	for time.Now().Before(deadline) {
		ps := s.procs(cg)
		if len(ps) == 0 && seen {
			return
		}
		seen = seen || len(ps) > 0
		s.mu.Lock()
		a := s.adopt[id]
		if a == nil || a.w != nil {
			s.mu.Unlock()
			return
		}
		for _, p := range ps {
			s.link(a, p.PID)
			if a.w != nil {
				break
			}
		}
		if a.w != nil {
			for _, old := range a.changes {
				a.w.tree.Apply(old)
			}
			a.changes = nil
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		time.Sleep(500 * time.Microsecond)
	}
}

// pseudo is true for a change on a kernel file system: the programs report
// paths from the changing process's own root, so a sandbox that mounts its
// own /proc names a path that no command of the user made on a disk.
func (s *Server) pseudo(c Change) bool {
	magic := s.o.FSMagic
	if magic == nil {
		magic = fsMagic
	}
	for _, p := range []string{c.Path, c.Path2} {
		if p == "" {
			continue
		}
		if m, ok := magic(c.PID, p); ok && IsPseudoMagic(m) {
			return true
		}
	}
	return false
}
