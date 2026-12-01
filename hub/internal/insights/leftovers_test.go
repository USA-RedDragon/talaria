package insights_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/insights"
)

const (
	pathBig     = "/w/big"
	backendHome = "home"
)

const leftoversJSON = `{"items":[` +
	`{"chat":"root1","session_id":"tip1","chat_title":"Build","path":"/w/big","dir":true,"size":900,"time":1700000000,"by":"sa-1-ab","by_name":"Build file tracking","tool":"terminal","command":"git worktree add big","decision":{"action":"keep","reason":"patches"},"user":null,"machine":"desk"},` +
	`{"chat":"root1","session_id":"tip1","chat_title":"Build","path":"/w/small","dir":false,"size":10,"time":1700000100,"by":"root1","by_name":"","tool":"write_file","command":"","decision":null,"user":"keep","machine":"desk"}` +
	`],"total_size":910}`

func leftoverPlugin(t *testing.T, calls *[]string) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		*calls = append(*calls, r.Method+" "+r.URL.RequestURI()+" "+mustJSON(body))
		switch r.URL.Path {
		case "/api/plugins/device/leftovers":
			_, _ = w.Write([]byte(leftoversJSON))
		case "/api/plugins/device/leftovers/delete":
			switch body["path"] {
			case pathBig:
				_, _ = w.Write([]byte(`{"deleted":true}`))
			case "/w/off":
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"device_offline","message":"offline"}`))
			case "/w/home":
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"error":"delete_refused","message":"/w/home holds the chat's own folder"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"unknown_path","message":"no"}`))
			}
		case "/api/plugins/device/leftovers/keep":
			_, _ = w.Write([]byte(`{"kept":["/w/big"]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"detail":"Not Found"}`))
		}
	})
}

func mustJSON(v map[string]any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

func TestLeftovers(t *testing.T) {
	t.Parallel()
	var calls []string
	old := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"detail":"Not Found"}`))
	})
	s := insights.New(insights.Options{Access: access{}, Requesters: map[string]device.Requester{
		"pc": requester{leftoverPlugin(t, &calls)}, backendHome: requester{old}}})
	ctx := context.Background()

	all, err := s.AllLeftovers(ctx, alice)
	if err != nil || len(all.Items) != 2 || all.TotalSize != 910 || all.Errors != nil {
		t.Fatalf("all = %+v, %v", all, err)
	}
	big, small := all.Items[0], all.Items[1]
	if big.Path != pathBig || big.BackendID != "pc" || big.SessionID != "tip1" || big.Chat != "root1" || big.ByName != "Build file tracking" ||
		big.Decision == nil || big.Decision.Action != "keep" || big.User != "" || small.User != "keep" || small.Decision != nil ||
		big.Kept != hub.KeptByAgent || small.Kept != hub.KeptByUser {
		t.Fatalf("items = %+v / %+v", big, small)
	}
	if all, err := s.AllLeftovers(ctx, bob); err != nil || len(all.Items) != 0 {
		t.Fatalf("bob = %+v, %v", all, err)
	}

	one, err := s.ChatLeftovers(ctx, alice, "pc", "tip1")
	if err != nil || len(one.Items) != 2 || !slices.Contains(calls, "GET /api/plugins/device/leftovers?session=tip1 null") {
		t.Fatalf("chat = %+v, %v, calls %q", one, err, calls)
	}
	if _, err := s.ChatLeftovers(ctx, alice, backendHome, "tip1"); !errors.Is(err, hub.ErrFilesTooOld) {
		t.Fatalf("a plugin without the route = %v", err)
	}
	if _, err := s.ChatLeftovers(ctx, bob, "pc", "tip1"); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("bob on pc = %v", err)
	}
}

func TestLeftoverChanges(t *testing.T) {
	t.Parallel()
	var calls []string
	s := insights.New(insights.Options{Access: access{}, Requesters: map[string]device.Requester{"pc": requester{leftoverPlugin(t, &calls)}}})
	ctx := context.Background()
	if err := s.DeleteLeftover(ctx, alice, "pc", "root1", pathBig); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(calls, `POST /api/plugins/device/leftovers/delete {"chat":"root1","path":"/w/big"}`) {
		t.Fatalf("calls = %q", calls)
	}
	for path, want := range map[string]error{"/w/off": hub.ErrMediaOffline, "/w/gone": hub.ErrLeftoverUnknown, "/w/home": hub.ErrLeftoverRefused} {
		if err := s.DeleteLeftover(ctx, alice, "pc", "root1", path); !errors.Is(err, want) {
			t.Fatalf("delete %s = %v", path, err)
		}
	}
	if err := s.DeleteLeftover(ctx, alice, "pc", "root1", "/w/home"); !strings.HasSuffix(err.Error(), "holds the chat's own folder") {
		t.Fatalf("refusal = %v", err)
	}
	if err := s.DeleteLeftover(ctx, bob, "pc", "root1", pathBig); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("bob delete = %v", err)
	}

	kept, err := s.KeepLeftovers(ctx, alice, "pc", "root1", []string{pathBig})
	if err != nil || !slices.Equal(kept, []string{pathBig}) ||
		!slices.Contains(calls, `POST /api/plugins/device/leftovers/keep {"chat":"root1","paths":["/w/big"]}`) {
		t.Fatalf("keep = %v, %v, calls %q", kept, err, calls)
	}
	if _, err := s.KeepLeftovers(ctx, alice, "pc", "root1", nil); !errors.Is(err, hub.ErrLeftoverRefused) {
		t.Fatalf("keep nothing = %v", err)
	}
}
