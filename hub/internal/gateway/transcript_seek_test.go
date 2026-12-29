package gateway_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

func TestTranscriptSeekWire(t *testing.T) {
	t.Parallel()
	zero := 0
	timestamp := int64(0)
	key := gateway.TranscriptKey{RowID: 3, Hash: "abcdef"}
	for _, tc := range []struct {
		name string
		sub  string
		seek gateway.TranscriptSeek
		want string
	}{
		{"keys", "", gateway.TranscriptSeek{Keys: []gateway.TranscriptKey{key, {RowID: 1, Hash: "fedcba"}}},
			`{"session_id":"session","order":"latest","seek":{"keys":[{"row_id":3,"hash":"abcdef"},{"row_id":1,"hash":"fedcba"}]}}`},
		{"since", "", gateway.TranscriptSeek{SinceMS: &timestamp},
			`{"session_id":"session","order":"latest","seek":{"since_ms":0}}`},
		{"anchor", "child", gateway.TranscriptSeek{Anchor: &key, Before: &zero, After: &zero},
			`{"session_id":"session","subagent_id":"child","order":"latest","seek":{"anchor":{"row_id":3,"hash":"abcdef"},"before":0,"after":0}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := gateway.TranscriptParams{SessionID: "session", SubagentID: tc.sub, Order: gateway.OrderLatest, Seek: &tc.seek}
			b, err := json.Marshal(p)
			if err != nil || string(b) != tc.want {
				t.Fatalf("wire: %s (%v)", b, err)
			}
		})
	}
}

func TestTranscriptSeekAgainstSource(t *testing.T) {
	t.Parallel()
	src := gatewaytest.HermesSource(t, filepath.Join("gateway", "session_contract.py"))
	controls := seekSource(t, src, "gateway/session_controls.py")
	stored := seekSource(t, src, "gateway/session_stored_reads.py")
	const fields = "TRANSCRIPT_FIELDS |= {'seek'}"
	capability := "'" + gateway.CapTranscriptSeek + "'"
	seek, err := os.ReadFile(filepath.Join(src, "gateway", "session_transcript_seek.py"))
	if errors.Is(err, os.ErrNotExist) && !strings.Contains(controls, capability) && !strings.Contains(stored, fields) {
		t.Log("pinned Hermes predates transcript seek")
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(controls, capability) || !strings.Contains(stored, fields) || !strings.Contains(stored, "from gateway.session_transcript_seek import read_seek") ||
		!strings.Contains(string(seek), "def read_seek(") {
		t.Fatal("transcript seek must be accepted, advertised, and routed to read_seek")
	}
	canonical := seekSource(t, src, "tui_gateway/contracts/canonical_stored_reads.py")
	for _, field := range []string{"keys: list[TranscriptReadKey]", "since_ms: int", "anchor: TranscriptReadKey", "before: int", "after: int",
		"seek: TranscriptSeek", "revision: str", "matched: int", "next: TranscriptReadKey", "has_before: bool", "has_after: bool"} {
		if !strings.Contains(canonical, field+" | None = None") {
			t.Errorf("canonical transcript schema does not declare %q", field)
		}
	}
}

func seekSource(t *testing.T, src, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(src, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
