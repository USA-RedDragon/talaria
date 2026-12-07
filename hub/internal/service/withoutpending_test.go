package service

import (
	"encoding/json"
	"testing"
)

// A provisional snapshot never lists inputs as waiting: the fresh one
// replaces it, and a page that drew them keeps their bubbles.
func TestWithoutPendingEmptiesOnlyThePendingList(t *testing.T) {
	t.Parallel()
	in := json.RawMessage(`{"messages":[{"role":"user","text":"hi"}],"pending":[{"id":"a","status":"steering","text":"x"}],"running":false}`)
	var got struct {
		Messages []json.RawMessage `json:"messages"`
		Pending  []json.RawMessage `json:"pending"`
		Running  bool              `json:"running"`
	}
	if err := json.Unmarshal(withoutPending(in), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Pending) != 0 || len(got.Messages) != 1 {
		t.Fatalf("got %d pending, %d messages", len(got.Pending), len(got.Messages))
	}
	bad := json.RawMessage(`not json`)
	if string(withoutPending(bad)) != "not json" {
		t.Fatal("bad data changed")
	}
}
