package web_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// uploadFiles acts like the device plugin: it never overwrites a file, so
// every upload of image.png lands under a new name (image-2.png...). The
// hub that saves a retried send's image again gives Hermes other text under
// the same id, which Hermes refuses (admission_conflict).
type uploadFiles struct {
	mu     sync.Mutex
	writes int
}

func (u *uploadFiles) PutFile(_ context.Context, _, _, _, name string, _ []byte) (string, bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.writes++
	if u.writes == 1 {
		return "/home/alice/src/.hermes/attachments/" + name, true, nil
	}
	stem, ext, _ := strings.Cut(name, ".")
	return fmt.Sprintf("/home/alice/src/.hermes/attachments/%s-%d.%s", stem, u.writes, ext), true, nil
}

// DeviceMedia serves the image the page sent, as the device would.
func (u *uploadFiles) DeviceMedia(_ context.Context, _, _, _, p string) (*hub.MediaFile, bool, error) {
	return &hub.MediaFile{Name: path.Base(p), Size: int64(len(shotPNG)), NoStore: true, Body: io.NopCloser(strings.NewReader(shotPNG))}, true, nil
}

var _ hub.SessionFiles = (*uploadFiles)(nil)

// One press of send with an image, whose answers are lost on the way back
// three times (the page's connection to the hub drops), shows one bubble
// with its image and no error, and the hub saves the image once and makes
// one message of it. Jacob lost a message this way on 2026-12-01: the hub
// saved the image again on every retry, Hermes refused the retries, and
// the page took the message back. testdata/lostanswer/run.js drives the
// real page through a proxy that drops the answers.
func TestLostAnswerOfAnImageSendChrome(t *testing.T) {
	t.Parallel()
	lostAnswer(t, chromePath(t))
}

func TestLostAnswerOfAnImageSendFirefox(t *testing.T) {
	t.Parallel()
	lostAnswer(t, firefoxPath(t))
}

func lostAnswer(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	files := &uploadFiles{}
	e.svc.SetFiles(files)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "lostanswer", "run.js"), bin, e.url, t.TempDir(), "3")
	if shots := os.Getenv("LOSTANSWER_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "LOSTANSWER_SHOTS="+shots)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)
	if files.writes != 1 {
		t.Fatalf("the image was saved %d times, want once", files.writes)
	}
	s, _ := e.gw.Session("s1")
	n := 0
	for _, m := range s.Messages {
		if txt, _ := m[kText].(string); m[kRole] == roleUser && strings.HasPrefix(txt, "well that's an issue") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d messages reached Hermes, want 1", n)
	}
}
