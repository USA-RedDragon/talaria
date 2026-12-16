//go:build linux

package firefoxtest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	firefox "github.com/USA-RedDragon/talaria/extension"
	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/host"
)

// Only the pinned Chrome for Testing in CI loads this unpacked diagnostic
// package. The native host and the extension both live under the test root.
func startChromium(ctx context.Context, t *testing.T) *broker.Broker {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("need a non-root runner")
	}
	root := fixtureRoot(t)
	home := filepath.Join(root, "home")
	data := filepath.Join(root, "data")
	ext := filepath.Join(root, "ext")
	hosts := filepath.Join(data, "NativeMessagingHosts")
	for _, dir := range []string{home, hosts, ext} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := firefox.WriteChromium(ext, e2eExtensionVersion); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "talaria")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, "../../..").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	manifest, err := json.Marshal(struct {
		Name           string   `json:"name"`
		Description    string   `json:"description"`
		Type           string   `json:"type"`
		Path           string   `json:"path"`
		AllowedOrigins []string `json:"allowed_origins"`
	}{
		Name: host.Name, Description: "Talaria unpacked test", Type: "stdio", Path: bin,
		AllowedOrigins: []string{"chrome-extension://" + broker.DiagnosticChromiumID + "/"},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(hosts, host.Name+".json"), manifest)
	sock := filepath.Join(root, "state", broker.SocketName)
	b, err := broker.Listen(broker.Options{Path: sock, ExtensionID: host.ExtensionID})
	if err != nil {
		t.Fatal(err)
	}
	ch := b.ForChromium()
	go func() { _ = b.Serve(ctx) }()
	args := []string{"--headless=new", "--no-first-run", "--no-default-browser-check",
		"--disable-background-networking", "--user-data-dir=" + data, "--load-extension=" + ext, stageBlank}
	cmd := exec.CommandContext(ctx, "chrome", args...)
	if !filepath.IsAbs(cmd.Path) || cmd.Path != os.Getenv("TALARIA_CFT_BIN") {
		t.Fatalf("expected the pinned TALARIA_CFT_BIN, found %s", cmd.Path)
	}
	cmd.Env = []string{
		"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + root,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		broker.SocketEnv + "=" + sock,
	}
	if err := privateEnv(root, cmd.Env); err != nil {
		t.Fatal(err)
	}
	runChromium(t, cmd)
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := ch.WaitConnected(wait); err != nil {
		t.Fatalf("no Chromium native hello: %v", err)
	}
	if _, connected := b.Connected(); connected {
		t.Fatal("Chromium occupied the Firefox endpoint")
	}
	return ch
}

func runChromium(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	setPdeathsigKill(cmd.SysProcAttr)
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Cancel()
		err := cmd.Wait()
		if t.Failed() {
			t.Logf("Chrome for Testing exited: %v\n%s", err, log.String())
		}
	})
}
