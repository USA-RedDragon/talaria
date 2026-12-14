//go:build unix

package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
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
			if o, ok := sp.unitOwner(cgroupPath(string(data))); ok {
				out[pid] = o
			}
			continue
		}
		var owner Owner
		_ = readJSONFile(filepath.Join(sp.ownersPath(), unit+".json"), &owner)
		out[pid] = PidOwner{Unit: unit, Owner: owner}
	}
	return out
}

// A command can start work outside its scope: systemd-run --user has the
// user manager start a unit in a cgroup of its own. The file tracking
// service proves which watched command made such a cgroup (fstrack.Unit);
// its owner is kept in <state>/owners/units/<hash of the cgroup>.json with
// the cgroup's id (its directory's inode). A unit of the same name started
// later is a new cgroup with another id, so the record does not carry over.
const unitsDir = "units"

type unitRecord struct {
	Cgroup string `json:"cgroup"`
	ID     uint64 `json:"id"`
	Owner
}

func (sp *Spool) unitsPath() string { return filepath.Join(sp.ownersPath(), unitsDir) }

func (sp *Spool) cgroupRoot() string {
	if sp.CgroupRoot != "" {
		return sp.CgroupRoot
	}
	return "/sys/fs/cgroup"
}

func unitFile(cg string) string {
	h := sha256.Sum256([]byte(cg))
	return hex.EncodeToString(h[:16]) + ".json"
}

// cgroupID is the id of the cgroup directory dir, 0 when it is gone.
func cgroupID(dir string) uint64 {
	fi, err := os.Stat(dir)
	if err != nil {
		return 0
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.IsDir() {
		return 0
	}
	return st.Ino
}

// RecordUnitOwner keeps owner as the owner of the unit cgroup u, which the
// file tracking service proved one of owner's commands started.
func (sp *Spool) RecordUnitOwner(u fstrack.Unit, owner Owner) error {
	if u.ID == 0 || !strings.HasPrefix(u.Cgroup, "/") || path.Clean(u.Cgroup) != u.Cgroup || u.Cgroup == "/" || owner == (Owner{}) {
		return os.ErrInvalid
	}
	if err := os.MkdirAll(sp.unitsPath(), 0o700); err != nil {
		return err
	}
	return writeJSONFile(filepath.Join(sp.unitsPath(), unitFile(u.Cgroup)), unitRecord{Cgroup: u.Cgroup, ID: u.ID, Owner: owner})
}

// cgroupPath is the cgroup v2 path in a cgroup file's contents, or "".
func cgroupPath(cgroup string) string {
	for line := range strings.SplitSeq(cgroup, "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok && strings.HasPrefix(p, "/") {
			return path.Clean(p)
		}
	}
	return ""
}

// unitOwner is the recorded owner of the unit cgroup cg is, or is in, when
// that cgroup is still the one the record was made for.
func (sp *Spool) unitOwner(cg string) (PidOwner, bool) {
	for p := cg; p != "" && p != "/" && p != "."; p = path.Dir(p) {
		var rec unitRecord
		if readJSONFile(filepath.Join(sp.unitsPath(), unitFile(p)), &rec) != nil || rec.Cgroup != p {
			continue
		}
		if rec.ID == 0 || cgroupID(filepath.Join(sp.cgroupRoot(), p)) != rec.ID {
			continue
		}
		return PidOwner{Unit: path.Base(p), Owner: rec.Owner}, true
	}
	return PidOwner{}, false
}

// ForgetUnitOwners removes the unit records older than minAge whose cgroup
// is gone or is another cgroup now.
func (sp *Spool) ForgetUnitOwners(minAge time.Duration) {
	entries, err := os.ReadDir(sp.unitsPath())
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < minAge {
			continue
		}
		file := filepath.Join(sp.unitsPath(), e.Name())
		var rec unitRecord
		if readJSONFile(file, &rec) != nil || rec.ID == 0 || cgroupID(filepath.Join(sp.cgroupRoot(), rec.Cgroup)) != rec.ID {
			_ = os.Remove(file)
		}
	}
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
	go sp.ForgetUnitOwners(ownersMinAge)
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
