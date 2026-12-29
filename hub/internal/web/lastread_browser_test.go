package web_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// The last-read flow in a real browser (testdata/lastread/run.js): chat s9 has
// 120 question/reply pairs (row ids 1..240, the open window holds the newest
// 40), s10 has no read history. One test per behavior, in Chrome and Firefox;
// each skips where node or its browser is missing.
func TestLastReadOpening(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"gatedOpen", "coldOpen", "cancelOpen", "typeOpen", "timeoutOpen", "layoutAbove", "olderAbove"} {
		for _, browser := range []string{"Chrome", "Firefox"} {
			t.Run(tc+browser, func(t *testing.T) {
				t.Parallel()
				if browser == "Chrome" {
					lastRead(t, chromePath(t), tc)
				} else {
					lastRead(t, firefoxPath(t), tc)
				}
			})
		}
	}
}

func TestLastReadOpensAtNewChrome(t *testing.T) {
	t.Parallel()
	lastRead(t, chromePath(t), "openAtNew")
}
func TestLastReadOpensAtNewFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "openAtNew")
}

func TestLastReadSeekChrome(t *testing.T) {
	t.Parallel()
	lastReadWithSeek(t, chromePath(t), "openAtNew", true)
}

func TestLastReadPagesAboveBelowChrome(t *testing.T) {
	t.Parallel()
	lastRead(t, chromePath(t), "pagesAboveBelow")
}
func TestLastReadPagesAboveBelowFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "pagesAboveBelow")
}
func TestLastReadOneSecondVisibleChrome(t *testing.T) {
	t.Parallel()
	lastRead(t, chromePath(t), "oneSecondVisible")
}
func TestLastReadOneSecondVisibleFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "oneSecondVisible")
}
func TestLastReadHiddenTabChrome(t *testing.T) { t.Parallel(); lastRead(t, chromePath(t), "hiddenTab") }
func TestLastReadHiddenTabFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "hiddenTab")
}
func TestLastReadUnfocusedChrome(t *testing.T) {
	t.Parallel()
	lastRead(t, chromePath(t), "unfocusedVisible")
}
func TestLastReadUnfocusedFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "unfocusedVisible")
}
func TestLastReadRemoteChangedChrome(t *testing.T) {
	t.Parallel()
	lastRead(t, chromePath(t), "remoteReadChanged")
}
func TestLastReadRemoteChangedFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "remoteReadChanged")
}
func TestLastReadJumpDoesNotAdvanceChrome(t *testing.T) {
	t.Parallel()
	lastRead(t, chromePath(t), "jumpDoesNotAdvance")
}
func TestLastReadJumpDoesNotAdvanceFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "jumpDoesNotAdvance")
}
func TestLastReadRewindCompactFallbackChrome(t *testing.T) {
	t.Parallel()
	lastRead(t, chromePath(t), "rewindCompactFallback")
}
func TestLastReadRewindCompactFallbackFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "rewindCompactFallback")
}
func TestLastReadCaughtUpReturnChrome(t *testing.T) {
	t.Parallel()
	lastRead(t, chromePath(t), "caughtUpReturn")
}
func TestLastReadCaughtUpReturnFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "caughtUpReturn")
}
func TestLastReadWatchedReplyChrome(t *testing.T) {
	t.Parallel()
	lastRead(t, chromePath(t), "watchedReply")
}
func TestLastReadWatchedReplyFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "watchedReply")
}
func TestLastReadWatchedTallReplyChrome(t *testing.T) {
	t.Parallel()
	lastRead(t, chromePath(t), "watchedTallReply")
}
func TestLastReadWatchedTallReplyFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "watchedTallReply")
}
func TestLastReadFirstOpenChrome(t *testing.T) { t.Parallel(); lastRead(t, chromePath(t), "firstOpen") }
func TestLastReadFirstOpenFirefox(t *testing.T) {
	t.Parallel()
	lastRead(t, firefoxPath(t), "firstOpen")
}

// LASTREAD_SHOTS=<dir> saves screenshots of the opened-at-New screen (Chrome).
func TestLastReadShots(t *testing.T) {
	t.Parallel()
	if os.Getenv("LASTREAD_SHOTS") == "" {
		t.Skip("LASTREAD_SHOTS is not set")
	}
	lastRead(t, chromePath(t), "shots")
}

func lastRead(t *testing.T, bin, name string) {
	t.Helper()
	lastReadWithSeek(t, bin, name, false)
}

func lastReadWithSeek(t *testing.T, bin, name string, seek bool) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	ins := &gwInsights{}
	e := setupWith(t, func(_ *config.Config, opts *web.Options, _ *store.Store) { opts.Insights = ins })
	if seek {
		e.gw.SetCapabilities(gateway.CapTranscriptSeek)
	}
	ins.gw = e.gw
	base := 1.7e9
	ms := make([]map[string]any, 0, 240)
	for i := range 120 {
		ms = append(ms,
			map[string]any{kRole: roleUser, kText: fmt.Sprintf("question %d", i), keyRowID: int64(2*i + 1), kTimestamp: base + float64(i*60)},
			map[string]any{kRole: roleAssistant, kText: strings.Repeat(fmt.Sprintf("Answer %d fills the log with words. ", i), 6), keyRowID: int64(2*i + 2), kTimestamp: base + float64(i*60+30)})
	}
	if name == "watchedReply" || name == "watchedTallReply" {
		ms = ms[:4:4]
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "s9", Title: "Last read", StartedAt: 900, Messages: ms, ResumeWindow: 40})
	e.gw.AddSession(&gatewaytest.Session{ID: "s10", Title: "No history", StartedAt: 901, Messages: ms[:4]})

	const start, finish = "/start", "/finish"
	type job struct {
		path string
		text string
		keep int
		done chan struct{}
	}
	do := make(chan job)
	go func() {
		for j := range do {
			switch j.path {
			case start:
				e.gw.StartElsewhere("s9", "watch", "Next question", false, true)
				e.gw.Publish("s9", "message.delta", map[string]any{kText: j.text})
			case finish:
				e.gw.FinishReply("s9", j.text)
			case "/compact":
				e.gw.Compact("s9", "Summary of the earlier chat", j.keep)
			default:
				e.gw.StoreReply("s9", j.text)
			}
			close(j.done)
		}
	}()
	t.Cleanup(func() { close(do) })
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/key" {
			id, _ := strconv.Atoi(r.URL.Query().Get("row"))
			if id < 1 || id > len(ms) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			m := ms[id-1]
			role, _ := m[kRole].(string)
			text, _ := m[kText].(string)
			_, _ = fmt.Fprintf(w, "%d.%s", id, readpos.Hash(role, text, int64(id)))
			return
		}
		j := job{path: r.URL.Path, text: r.URL.Query().Get("text"), done: make(chan struct{})}
		switch j.path {
		case "/compact":
			j.keep, _ = strconv.Atoi(r.URL.Query().Get("keep"))
		case "/reply", start, finish:
		default:
			w.WriteHeader(http.StatusNoContent)
			return
		}
		do <- j
		<-j.done
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)

	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "lastread", "run.js"), name, bin, e.url, t.TempDir(), poke.URL)
	if name == "shots" {
		cmd.Env = append(os.Environ(), "LR_SHOTS="+os.Getenv("LASTREAD_SHOTS"))
	}
	done := time.AfterFunc(2*time.Minute, func() { _ = killGroup(cmd) })
	defer done.Stop()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if seek {
		for _, call := range e.gw.Calls() {
			if call.Method == gateway.MethodTranscript && call.Params["seek"] != nil {
				return
			}
		}
		t.Error("opening did not seek the transcript")
	}
}
