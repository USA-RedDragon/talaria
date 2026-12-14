package web

import (
	"encoding/json"
	"testing"
)

func TestDeclaresProfiles(t *testing.T) {
	t.Parallel()
	for doc, want := range map[string]bool{
		`{"routes":[],"profiles":[]}`:                     true,
		`{"routes":[{"name":"x"}],"profiles":[{"id":1}]}`: true,
		`{"routes":[]}`:                 false,
		`{"routes":[],"profiles":null}`: false,
		`{"routes":[],"profiles":"x"}`:  false,
		`{"capabilities":["profiles"]}`: true,
		`{"capabilities":["routes"]}`:   false,
		`not json`:                      false,
		`[]`:                            false,
	} {
		if got := declaresProfiles(json.RawMessage(doc)); got != want {
			t.Errorf("declaresProfiles(%s) = %v, want %v", doc, got, want)
		}
	}
}
