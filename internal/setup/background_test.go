package setup_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/setup"
)

const backgroundLine = "talaria is running in the background; you can close this window"

var errNoDaemon = errors.New("talaria run is not running")

// connectAfter answers DaemonStatus like a state file: none before the
// service starts, then a daemon that is not connected for n calls, then
// one that is.
func connectAfter(n int) func(context.Context) (*setup.DaemonStatus, error) {
	var mu sync.Mutex
	calls := 0
	return func(context.Context) (*setup.DaemonStatus, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		switch {
		case calls == 1:
			return nil, errNoDaemon
		case calls <= n+1:
			return &setup.DaemonStatus{PID: 8}, nil
		}
		return &setup.DaemonStatus{PID: 8, Connected: true}, nil
	}
}

// A state file that a killed daemon left behind says connected; setup
// waits for the new daemon, which has another pid.
func TestSetupIgnoresTheStateOfAnOldDaemon(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.opts.NoShell, f.opts.NoBrowser = true, true
	var mu sync.Mutex
	started := false
	calls := 0
	f.opts.DaemonStatus = func(context.Context) (*setup.DaemonStatus, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls <= 2 {
			return &setup.DaemonStatus{PID: 7, Connected: true}, nil
		}
		started = true
		return &setup.DaemonStatus{PID: 9, Connected: true}, nil
	}
	f.opts.DaemonWait = 5 * time.Second
	rep, err := f.sys.Setup(t.Context(), f.opts)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !started || !strings.Contains(strings.Join(rep.Done, "\n"), "connected to "+testHub) {
		t.Errorf("started %t, done %q", started, rep.Done)
	}
}

func output(f *fixture) string {
	out, _ := f.sys.Out.(*bytes.Buffer)
	return out.String()
}

func TestSetupWaitsForTheDaemonAndSaysItRunsInTheBackground(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.opts.NoShell, f.opts.NoBrowser = true, true
	f.opts.DaemonStatus, f.opts.DaemonWait = connectAfter(3), 5*time.Second
	rep, err := f.sys.Setup(t.Context(), f.opts)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if !strings.Contains(strings.Join(rep.Done, "\n"), "connected to "+testHub) {
		t.Errorf("done %q", rep.Done)
	}
	if !rep.Background {
		t.Error("Report.Background is false although the service runs")
	}
	if !strings.Contains(output(f), backgroundLine) {
		t.Errorf("output lacks %q:\n%s", backgroundLine, output(f))
	}
}

func TestSetupSaysWhenTheDaemonDoesNotConnect(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.opts.NoShell, f.opts.NoBrowser = true, true
	f.opts.DaemonStatus = func(context.Context) (*setup.DaemonStatus, error) { return &setup.DaemonStatus{PID: 7}, nil }
	f.opts.DaemonWait = 50 * time.Millisecond
	rep, err := f.sys.Setup(t.Context(), f.opts)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	todo := strings.Join(rep.Todo, "\n")
	if !strings.Contains(todo, "has not connected to "+testHub) || !strings.Contains(todo, "journalctl --user -u "+setup.UnitName) {
		t.Errorf("todo %q", rep.Todo)
	}
}

func TestSetupDoesNotClaimBackgroundWhenStartFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.opts.NoShell, f.opts.NoBrowser = true, true
	respond := f.run.respond
	f.run.respond = func(name string, args []string) ([]byte, error) {
		if name == systemctl && len(args) > 1 && args[1] == "start" {
			return []byte("Failed to connect to bus: No medium found"), errors.New("exit status 1")
		}
		return respond(name, args)
	}
	rep, err := f.sys.Setup(t.Context(), f.opts)
	if err == nil {
		t.Fatal("Setup succeeded although the service did not start")
	}
	for _, want := range []string{"talaria is not running", "could not start", "Failed to connect to bus"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if rep.Background || strings.Contains(output(f), backgroundLine) {
		t.Error("setup said talaria runs in the background")
	}
	if len(f.run.started) != 0 {
		t.Errorf("setup started %q instead of failing", f.run.started)
	}
}

func TestSetupWithoutServiceManagerSaysTalariaIsNotRunning(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.opts.NoShell, f.opts.NoBrowser = true, true
	f.sys.LookPath = func(string) (string, error) { return "", errNotFound }
	rep, err := f.sys.Setup(t.Context(), f.opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rep.Todo, "\n"), "talaria is NOT running") || rep.Background {
		t.Errorf("todo %q, background %t", rep.Todo, rep.Background)
	}
}

func TestSystemdStatus(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	svc, err := f.sys.NewService()
	if err != nil {
		t.Fatal(err)
	}
	if st := svc.Status(t.Context()); st.Installed || st.Running {
		t.Errorf("before setup: %+v", st)
	}
	f.opts.NoShell, f.opts.NoBrowser = true, true
	if _, err := f.sys.Setup(t.Context(), f.opts); err != nil {
		t.Fatal(err)
	}
	if st := svc.Status(t.Context()); !st.Installed || !st.Running || st.State != "active" {
		t.Errorf("after setup: %+v", st)
	}
	f.sd.active = false
	if st := svc.Status(t.Context()); !st.Installed || st.Running || st.State != "inactive" {
		t.Errorf("stopped: %+v", st)
	}
}

func TestTaskStatus(t *testing.T) {
	t.Parallel()
	status := ""
	r := &fakeRunner{respond: func(name string, args []string) ([]byte, error) {
		if name == schtasks && args[0] == queryArg {
			if status == "" {
				return []byte("ERROR: The system cannot find the file specified.\r\n"), errors.New("exit status 1")
			}
			return []byte(`"\talaria","N/A","` + status + `"` + "\r\n"), nil
		}
		return nil, nil
	}}
	sys := newSystem(t, windows, r, map[string]string{schtasks: schtasksPath}, nil)
	svc, err := sys.NewService()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status             string
		installed, running bool
	}{{"", false, false}, {statusReady, true, false}, {statusRunning, true, true}, {"Disabled", true, false}} {
		status = tc.status
		st := svc.Status(t.Context())
		if st.Installed != tc.installed || st.Running != tc.running || st.State != tc.status {
			t.Errorf("status %q: %+v", tc.status, st)
		}
	}
}

// windowsTask fakes Task Scheduler: /Create makes a task that is Ready and
// /Run makes it Running.
type windowsTask struct {
	mu                sync.Mutex
	status            string
	createErr, runErr string
}

func (w *windowsTask) respond(userPath *string) func(string, []string) ([]byte, error) {
	pathRunner := userPathRunner(userPath)
	return func(name string, args []string) ([]byte, error) {
		if name != schtasks {
			return pathRunner.respond(name, args)
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		switch args[0] {
		case "/Create":
			if w.createErr != "" {
				return []byte(w.createErr), errors.New("exit status 1")
			}
			w.status = statusReady
		case "/Run":
			if w.runErr != "" {
				return []byte(w.runErr), errors.New("exit status 1")
			}
			w.status = statusRunning
		case "/Query":
			if w.status == "" {
				return []byte("ERROR: The system cannot find the file specified.\r\n"), errors.New("exit status 1")
			}
			return []byte(`"\talaria","N/A","` + w.status + `"` + "\r\n"), nil
		case "/End", "/Delete":
			w.status = ""
		}
		return nil, nil
	}
}

func windowsTaskSetup(t *testing.T, task *windowsTask) (*setup.System, *setup.Options, *fakeRunner) {
	t.Helper()
	path := ""
	r := &fakeRunner{respond: task.respond(&path)}
	sys := newSystem(t, windows, r, map[string]string{schtasks: schtasksPath}, map[string]string{"USERNAME": "alice", "COMPUTERNAME": "PC"})
	sys.Out = &bytes.Buffer{}
	o := windowsOptions(t, sys)
	o.NoService, o.NoShell = false, true
	o.DaemonStatus, o.DaemonWait = connectAfter(1), 5*time.Second
	return sys, o, r
}

func indexOf(calls []string, prefix string) int {
	for i, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

// A fresh Windows install registers the task and starts it at once, so
// talaria runs in the background before the setup window is closed.
func TestWindowsSetupCreatesAndStartsTheTask(t *testing.T) {
	t.Parallel()
	task := &windowsTask{}
	sys, o, r := windowsTaskSetup(t, task)
	rep, err := sys.Setup(t.Context(), o)
	if err != nil {
		t.Fatalf("Setup: %v\n%+v", err, rep)
	}
	create, run := indexOf(r.Calls(), "schtasks.exe /Create"), indexOf(r.Calls(), "schtasks.exe /Run /TN talaria")
	if create < 0 || run < create {
		t.Errorf("want /Create then /Run, got %q", r.Calls())
	}
	if task.status != statusRunning || !rep.Background {
		t.Errorf("task %q, background %t", task.status, rep.Background)
	}
	out, _ := sys.Out.(*bytes.Buffer)
	if !strings.Contains(out.String(), backgroundLine) {
		t.Errorf("output lacks %q:\n%s", backgroundLine, out)
	}
	if !strings.Contains(strings.Join(rep.Done, "\n"), "connected to https://hub.example.com") {
		t.Errorf("done %q", rep.Done)
	}
	if !strings.Contains(out.String(), "Get-Content -Wait -Tail 50") {
		t.Errorf("output does not say where the log is:\n%s", out)
	}
}

func TestWindowsSetupSaysWhyTheTaskCannotBeCreatedOrStarted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		task *windowsTask
		want string
	}{
		{"create", &windowsTask{createErr: "ERROR: Access is denied."}, "could not create the scheduled task talaria"},
		{"run", &windowsTask{runErr: "ERROR: The task has been disabled by policy."}, "could not start the scheduled task talaria"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sys, o, r := windowsTaskSetup(t, tc.task)
			rep, err := sys.Setup(t.Context(), o)
			if err == nil {
				t.Fatal("Setup succeeded")
			}
			msg := err.Error()
			for _, want := range []string{"talaria is not running", tc.want, "ERROR: "} {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q lacks %q", msg, want)
				}
			}
			if rep.Background || len(r.started) != 0 {
				t.Errorf("background %t, started %q", rep.Background, r.started)
			}
			out, _ := sys.Out.(*bytes.Buffer)
			if strings.Contains(out.String(), backgroundLine) {
				t.Errorf("setup claims talaria runs:\n%s", out)
			}
		})
	}
}

// Setup run again, with the task already running, starts nothing.
func TestWindowsSetupSecondRunStartsNothing(t *testing.T) {
	t.Parallel()
	task := &windowsTask{}
	sys, o, r := windowsTaskSetup(t, task)
	if _, err := sys.Setup(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	r.Reset()
	rep, err := sys.Setup(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r.has("schtasks.exe /Run") || r.has("schtasks.exe /Create") || !rep.Background {
		t.Errorf("second run: %q, background %t", r.Calls(), rep.Background)
	}
}
