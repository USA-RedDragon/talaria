package gateway_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// idLookupSince is the first talaria-agent build (v0.23.5-t<N>) whose session.list takes session_ids. A
// checkout of it or a later one must have the lookup; an earlier one must still be served by the deep read.
const idLookupSince = 7

func readSource(t *testing.T, src, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(src, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// builtAtOrAfter reports whether the checkout under test is talaria-agent build n of its release or later.
func builtAtOrAfter(n int) bool {
	m := regexp.MustCompile(`-t([0-9]+)$`).FindStringSubmatch(os.Getenv("HERMES_AGENT_VERSION"))
	if m == nil {
		return false
	}
	have, _ := strconv.Atoi(m[1])
	return have >= n
}

// The sidebar lists the pinned chats past the newest page by two reads of session.list: a lookup of those
// ids, and, on a Hermes without it, a deep read of the whole history. Both must be what the source accepts.
func TestListLookupAgainstSource(t *testing.T) {
	t.Parallel()
	src := gatewaytest.HermesSource(t, filepath.Join("gateway", "session_controls.py"))
	controls := readSource(t, src, "gateway/session_controls.py")

	// The deep read asks for gateway.MaxListLimit rows; a Hermes that caps lower (200, before patch 0216)
	// refuses it and the hub falls back to the newest page.
	m := regexp.MustCompile(`(?m)^MAX_LIST_LIMIT = ([0-9]+)$`).FindStringSubmatch(controls)
	if m == nil {
		t.Fatal("gateway/session_controls.py has no MAX_LIST_LIMIT")
	}
	if got, _ := strconv.Atoi(m[1]); got != gateway.MaxListLimit && got != 200 {
		t.Errorf("MAX_LIST_LIMIT = %d, the hub's deep read asks for %d", got, gateway.MaxListLimit)
	}
	if !strings.Contains(controls, "if params.get('scope') == 'stored':") {
		t.Error("session.list's stored scope moved: the hub reads every chat from it")
	}

	hasLookup := strings.Contains(controls, "'session_ids'")
	if builtAtOrAfter(idLookupSince) && !hasLookup {
		t.Fatalf("this build must serve session.list session_ids (the hub's pin lookup)")
	}
	if !hasLookup {
		t.Log("no session_ids lookup in this Hermes: the hub falls back to the deep read")
		return
	}
	if !regexp.MustCompile(`\bsession_ids=params\.get\('session_ids'\)[,)]`).MatchString(controls) {
		t.Error("session.list no longer forwards session_ids")
	}
	for file, lines := range map[string][]string{
		"gateway/session_listing.py": {
			"MAX_SESSION_IDS = " + strconv.Itoa(gateway.MaxSessionIDs),
			"candidates = _asked_candidates(authority, actor, store, session_ids, rule, own_profile=own_profile)",
			"def _asked_candidates(authority, actor, store, session_ids, rule=None, *, own_profile=None):",
			"if (params.get('scope') != 'stored' or not isinstance(ids, list) or not 1 <= len(ids) <= MAX_SESSION_IDS",
			"if any(key in params for key in ('cursor', 'query', 'workspace', 'title')):",
		},
		"tui_gateway/contracts/canonical_sessions.py": {"    session_ids: list[str] | None = None"},
	} {
		b := readSource(t, src, file)
		for _, line := range lines {
			if !strings.Contains(b, line) {
				t.Errorf("%s no longer contains %q", file, line)
			}
		}
	}
	// What the hub sends is among the keys the handler accepts.
	set := regexp.MustCompile(`set\(params\) - \{([^}]*)\}`).FindStringSubmatch(controls)
	if set == nil {
		t.Fatal("session.list's accepted keys moved")
	}
	for _, k := range jsonKeys(t, gateway.ListParams{Scope: gateway.ScopeStored, Limit: 1, Picker: true, IncludeHidden: true, SessionIDs: []string{"a"}}) {
		if !strings.Contains(set[1], "'"+k+"'") {
			t.Errorf("the hub sends session.list %q, which the gateway refuses", k)
		}
	}
}
