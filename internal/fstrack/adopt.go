//go:build linux

package fstrack

import (
	"path"
	"regexp"
	"strings"
)

// A command can start work outside its own cgroup: systemd-run --user has
// the user manager fork the unit into a new cgroup, and docker has its
// daemon do the same for the container. The programs report every cgroup
// made while a watch is active (and already collect its events). The
// service keeps such a cgroup only when it can prove that a watched
// command made it start, and otherwise drops it:
//
//   - a user unit (service or scope) named by the --unit (-u) the watched
//     systemd-run passed;
//   - a run-*.service of the user manager whose process shares a pipe or a
//     pty with the watched systemd-run (--pipe, --pty);
//   - a user scope whose process is the watched systemd-run --scope itself,
//     which systemd-run moves into the scope before it execs the command;
//   - a docker-<id>.scope whose container (asked from the docker daemon)
//     carries the --name or a bind mount source the watched docker command
//     named.
//
// Nothing else is kept, and an ambiguous link is no link: a desktop
// app's app-*.scope, a unit of another command or another user's
// container is never attributed to a watch.

// Proc is a process of a watched cgroup.
type Proc struct {
	PID  int
	Comm string
	Argv []string
}

// DockerInfo is what the docker daemon says about a container.
type DockerInfo struct {
	Name string
	// Sources are the host paths the container mounts.
	Sources []string
}

type adoption struct {
	id   uint64
	path string
	// w is the watch the cgroup was proven to belong to, nil while it
	// waits for proof.
	w *watch
	// uid is the user of the user manager the cgroup is under, -1 else.
	uid    int64
	docker string // the container id of a docker scope
	// cands are the watched systemd-run --scope processes without a unit
	// name when the scope appeared: systemd-run moves its own process into
	// the scope it asks for, so the one of them found in it proves it.
	cands   map[int]*watch
	changes []Change
	over    bool
}

const maxPending = 8192

var dockerScope = regexp.MustCompile(`^docker-([0-9a-f]{64})\.scope$`)

var userUnitPrefix = regexp.MustCompile(`^/user\.slice/user-([0-9]+)\.slice/user@[0-9]+\.service/`)

// systemdRunValueOpts are the systemd-run options whose value is the next
// argument.
var systemdRunValueOpts = map[string]bool{
	"-u": true, "--unit": true, "-p": true, "--property": true, "-E": true, "--setenv": true,
	"--description": true, "--slice": true, "--slice-inherit": false, "--uid": true, "--gid": true,
	"-M": true, "--machine": true, "-H": true, "--host": true, "--working-directory": true,
	"--service-type": true, "--nice": true, "--on-active": true, "--on-boot": true,
	"--on-startup": true, "--on-unit-active": true, "--on-unit-inactive": true, "--on-calendar": true,
	"--timer-property": true, "--json": false, "-t": false, "--same-dir": false, "-d": false,
	"--collect": false, "-G": false, "-r": false, "--expand-environment": false,
	"--description=": false, "--job-mode": true, "--exec-user": true, "--unit-type": true,
	"-C": true, "--root": true, "--background": true, "--on-clock-change": false, "--on-timezone-change": false,
	"--wait": false, "--pipe": false, "--pty": false, "--scope": false, "--no-block": false,
	"-P": false, "-q": false, "--quiet": false, "--user": false, "--system": false,
}

// systemdRunUnit returns the unit the systemd-run command line names, ""
// when it names none, and whether argv is a systemd-run at all.
func systemdRunUnit(argv []string) string {
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		switch {
		case a == "--":
			return ""
		case strings.HasPrefix(a, "--unit="):
			return strings.TrimPrefix(a, "--unit=")
		case a == "--unit" || a == "-u":
			if i+1 < len(argv) {
				return argv[i+1]
			}
			return ""
		case strings.HasPrefix(a, "-u") && !strings.HasPrefix(a, "--") && len(a) > 2:
			return a[2:]
		case strings.HasPrefix(a, "-"):
			if !strings.Contains(a, "=") && systemdRunValueOpts[a] {
				i++
			}
		default:
			return ""
		}
	}
	return ""
}

// systemdRunScope reports whether the systemd-run command line asks for a
// scope (--scope) rather than a service.
func systemdRunScope(argv []string) bool {
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		switch {
		case a == "--":
			return false
		case a == "--scope":
			return true
		case strings.HasPrefix(a, "-"):
			if !strings.Contains(a, "=") && systemdRunValueOpts[a] {
				i++
			}
		default:
			return false
		}
	}
	return false
}

func isSystemdRun(p Proc) bool { return p.Comm == "systemd-run" }

func isDockerCLI(p Proc) bool {
	return p.Comm == "docker" || p.Comm == "podman"
}

// sameUnit reports whether the unit name given to systemd-run names the
// cgroup base: unit.service, or unit.scope for systemd-run --scope.
func sameUnit(given, base string, scope bool) bool {
	if given == "" {
		return false
	}
	if !strings.HasSuffix(given, ".service") && !strings.HasSuffix(given, ".scope") {
		if scope {
			given += ".scope"
		} else {
			given += ".service"
		}
	}
	return given == base
}

// dockerArgs are the names, bind mount sources and mount sources the docker
// command line passes.
func dockerArgs(argv []string) (names, sources []string) {
	add := func(spec string) {
		if i := strings.IndexByte(spec, ':'); i > 0 && strings.HasPrefix(spec, "/") {
			sources = append(sources, path.Clean(spec[:i]))
		} else if strings.HasPrefix(spec, "/") {
			sources = append(sources, path.Clean(spec))
		}
	}
	mount := func(spec string) {
		for f := range strings.SplitSeq(spec, ",") {
			k, v, ok := strings.Cut(f, "=")
			if ok && (k == "src" || k == "source") && strings.HasPrefix(v, "/") {
				sources = append(sources, path.Clean(v))
			}
		}
	}
	for i := 1; i < len(argv); i++ {
		a := argv[i]
		val := func() string {
			if _, v, ok := strings.Cut(a, "="); ok && strings.HasPrefix(a, "--") {
				return v
			}
			if i+1 < len(argv) {
				i++
				return argv[i]
			}
			return ""
		}
		switch {
		case a == "--name" || strings.HasPrefix(a, "--name="):
			names = append(names, val())
		case a == "-v" || a == "--volume" || strings.HasPrefix(a, "--volume="):
			add(val())
		case strings.HasPrefix(a, "-v") && len(a) > 2 && !strings.HasPrefix(a, "--"):
			add(a[2:])
		case a == "--mount" || strings.HasPrefix(a, "--mount="):
			mount(val())
		}
	}
	return names, sources
}

// dockerLinks reports whether the watched docker command's own words name
// the container: its --name, or a bind mount source of both.
func dockerLinks(p Proc, info DockerInfo) bool {
	names, sources := dockerArgs(p.Argv)
	n := strings.TrimPrefix(info.Name, "/")
	for _, x := range names {
		if n != "" && x == n {
			return true
		}
	}
	for _, s := range sources {
		for _, t := range info.Sources {
			if s != "" && s == path.Clean(t) {
				return true
			}
		}
	}
	return false
}
