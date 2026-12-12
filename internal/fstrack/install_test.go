//go:build unix

package fstrack_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

type fakeSystemctl struct{ calls []string }

func (f *fakeSystemctl) run(args ...string) error {
	f.calls = append(f.calls, strings.Join(args, " "))
	return nil
}

func installer(t *testing.T) (*fstrack.Installer, *fakeSystemctl, string) {
	t.Helper()
	root := t.TempDir()
	exe := filepath.Join(t.TempDir(), "talaria")
	if err := os.WriteFile(exe, []byte("binary v1"), 0o755); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	sc := &fakeSystemctl{}
	return &fstrack.Installer{Root: root, Exe: exe, Systemctl: sc.run, Mode: "auto", RingSizeMiB: 64}, sc, root
}

func TestPlanNamesEveryStep(t *testing.T) {
	t.Parallel()
	in, _, _ := installer(t)
	var b bytes.Buffer
	in.Explain(&b)
	for _, want := range []string{fstrack.BinaryPath, fstrack.UnitPath, "systemctl enable --now talaria-fstrack.service",
		"root", "paths", "never"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the explanation does not mention %q:\n%s", want, b.String())
		}
	}
}

func TestInstallWritesTheBinaryAndUnitAndStartsIt(t *testing.T) {
	t.Parallel()
	in, sc, root := installer(t)
	changed, err := in.Install()
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Error("a first install reports no change")
	}
	bin, err := os.ReadFile(filepath.Join(root, fstrack.BinaryPath))
	if err != nil || string(bin) != "binary v1" {
		t.Fatalf("binary %q %v", bin, err)
	}
	fi, _ := os.Stat(filepath.Join(root, fstrack.BinaryPath))
	if fi.Mode().Perm() != 0o755 {
		t.Errorf("binary mode %v", fi.Mode())
	}
	unit, err := os.ReadFile(filepath.Join(root, fstrack.UnitPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ExecStart=" + fstrack.BinaryPath + " fstrack serve", "RuntimeDirectory=talaria-fstrack",
		"--fstrack.mode=auto", "--fstrack.ring-size-mib=64", "WantedBy=multi-user.target"} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("unit lacks %q:\n%s", want, unit)
		}
	}
	want := []string{"daemon-reload", "enable --now talaria-fstrack.service", "restart talaria-fstrack.service"}
	if !slices.Equal(sc.calls, want) {
		t.Errorf("systemctl %q, want %q", sc.calls, want)
	}
}

func TestInstallIsIdempotent(t *testing.T) {
	t.Parallel()
	in, sc, _ := installer(t)
	if _, err := in.Install(); err != nil {
		t.Fatal(err)
	}
	sc.calls = nil
	changed, err := in.Install()
	if err != nil {
		t.Fatal(err)
	}
	if changed || !slices.Equal(sc.calls, []string{"enable --now talaria-fstrack.service"}) {
		t.Errorf("second install changed %v, systemctl %q", changed, sc.calls)
	}
}

func TestInstallOfANewBinaryRestartsTheService(t *testing.T) {
	t.Parallel()
	in, sc, root := installer(t)
	if _, err := in.Install(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in.Exe, []byte("binary v2"), 0o755); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	sc.calls = nil
	if changed, err := in.Install(); err != nil || !changed {
		t.Fatalf("changed %v err %v", changed, err)
	}
	if bin, _ := os.ReadFile(filepath.Join(root, fstrack.BinaryPath)); string(bin) != "binary v2" {
		t.Errorf("binary %q", bin)
	}
	if !slices.Contains(sc.calls, "restart talaria-fstrack.service") {
		t.Errorf("systemctl %q", sc.calls)
	}
}

func TestInstalledAndUninstall(t *testing.T) {
	t.Parallel()
	in, sc, root := installer(t)
	if in.Installed() {
		t.Error("installed before install")
	}
	if _, err := in.Install(); err != nil {
		t.Fatal(err)
	}
	if !in.Installed() {
		t.Error("not installed after install")
	}
	sc.calls = nil
	if err := in.Uninstall(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{fstrack.BinaryPath, fstrack.UnitPath} {
		if _, err := os.Stat(filepath.Join(root, p)); !os.IsNotExist(err) {
			t.Errorf("%s is still there", p)
		}
	}
	want := []string{"disable --now talaria-fstrack.service", "daemon-reload"}
	if !slices.Equal(sc.calls, want) {
		t.Errorf("systemctl %q, want %q", sc.calls, want)
	}
	if in.Installed() {
		t.Error("installed after uninstall")
	}
	if err := in.Uninstall(); err != nil {
		t.Errorf("a second uninstall: %v", err)
	}
}

// The service reads /proc/<pid>/fd of other users' processes to prove which
// systemd-run started a unit: without these capabilities every read is
// refused and no piped unit is ever attributed.
func TestUnitKeepsTheCapabilitiesToReadOthersProcFds(t *testing.T) {
	t.Parallel()
	in, _, _ := installer(t)
	var caps string
	for l := range strings.SplitSeq(in.Unit(), "\n") {
		if v, ok := strings.CutPrefix(l, "CapabilityBoundingSet="); ok {
			caps = v
		}
	}
	for _, want := range []string{"CAP_SYS_PTRACE", "CAP_DAC_READ_SEARCH"} {
		if !slices.Contains(strings.Fields(caps), want) {
			t.Errorf("CapabilityBoundingSet=%q lacks %s", caps, want)
		}
	}
}
