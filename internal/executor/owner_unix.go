//go:build unix

package executor

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Who started a command is kept in <state>/owners/<scope unit>.json, next to
// the spool but not in it: the spool directory goes when the command ends,
// while a process the command left behind (nohup, setsid) keeps running in
// the scope. A record goes when its scope is gone (sweepOwners).
const (
	ownersDir      = "owners"
	ownersSweepGap = time.Hour
	ownersMinAge   = time.Minute
)

const unitActive = "active"

var unitName = regexp.MustCompile(`^talaria-cmd-[0-9a-f]+\.scope$`)

func (sp *Spool) ownersPath() string { return filepath.Join(filepath.Dir(sp.Dir), ownersDir) }

func (sp *Spool) procRoot() string {
	if sp.ProcRoot != "" {
		return sp.ProcRoot
	}
	return "/proc"
}

// RecordOwner keeps owner as the owner of the scope unit.
func (sp *Spool) RecordOwner(unit string, owner Owner) error {
	if !unitName.MatchString(unit) {
		return os.ErrInvalid
	}
	if err := os.MkdirAll(sp.ownersPath(), 0o700); err != nil {
		return err
	}
	return writeJSONFile(filepath.Join(sp.ownersPath(), unit+".json"), owner)
}

// scopeOf is the talaria command scope in a cgroup file's contents, or "".
func scopeOf(cgroup string) string {
	for line := range strings.SplitSeq(cgroup, "\n") {
		path, ok := strings.CutPrefix(line, "0::")
		if !ok {
			continue
		}
		parts := strings.Split(path, "/")
		for i := len(parts) - 1; i >= 0; i-- {
			if unitName.MatchString(parts[i]) {
				return parts[i]
			}
		}
	}
	return ""
}

// Owners reports, for each pid, the talaria command scope it runs in
// (/proc/<pid>/cgroup) and that scope's recorded owner. A pid that is in no
// talaria scope, or is gone, has the zero value.
func (sp *Spool) Owners(pids []int) map[int]PidOwner {
	out := make(map[int]PidOwner, len(pids))
	for _, pid := range pids {
		out[pid] = PidOwner{}
		if pid <= 0 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(sp.procRoot(), strconv.Itoa(pid), "cgroup"))
		if err != nil {
			continue
		}
		unit := scopeOf(string(data))
		if unit == "" {
			continue
		}
		var owner Owner
		_ = readJSONFile(filepath.Join(sp.ownersPath(), unit+".json"), &owner)
		out[pid] = PidOwner{Unit: unit, Owner: owner}
	}
	return out
}

// ForgetOwners removes the records of the scopes for which live says false.
// A record younger than a minute stays: its scope may not exist yet.
func (sp *Spool) ForgetOwners(live func(unit string) bool) {
	entries, err := os.ReadDir(sp.ownersPath())
	if err != nil {
		return
	}
	for _, e := range entries {
		unit, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !unitName.MatchString(unit) {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < ownersMinAge {
			continue
		}
		if !live(unit) {
			_ = os.Remove(filepath.Join(sp.ownersPath(), e.Name()))
		}
	}
}

// sweepOwners, at most once an hour, drops the records of scopes systemd no
// longer runs.
func (sp *Spool) sweepOwners() {
	now := time.Now().UnixNano()
	last := sp.ownersSwept.Load()
	if sp.Scope == nil || now-last < int64(ownersSweepGap) || !sp.ownersSwept.CompareAndSwap(last, now) {
		return
	}
	go sp.ForgetOwners(func(unit string) bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := sp.Scope.systemctl(ctx, "is-active", unit).Output()
		if err != nil && len(out) == 0 {
			return true // systemctl did not answer: keep the record
		}
		state := strings.TrimSpace(string(out))
		return state == unitActive || state == "activating" || state == "deactivating"
	})
}
