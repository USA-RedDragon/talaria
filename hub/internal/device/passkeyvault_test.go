package device_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

// kv is the JSON key the vault's version travels under.
const kv = "version"

// kArch is the JSON key of a pairing's architecture.
const kArch = "arch"

// pairToken pairs one device under name and returns its token.
func pairToken(t *testing.T, e *env, name string) string {
	t.Helper()
	status, start := call(t, http.MethodPost, e.a.url+"/api/device/pair", "", map[string]string{keyName: name, keyHostname: hostName, "os": osLinux, kArch: archAMD64})
	if status != http.StatusOK {
		t.Fatalf("pair = %d %v", status, start)
	}
	code := str(t, start, keyUserCode)
	poll := func() (int, map[string]any) {
		return call(t, http.MethodPost, e.b.url+"/api/device/pair/token", "", map[string]string{keyDeviceCode: str(t, start, keyDeviceCode)})
	}
	if s, out := poll(); s != http.StatusBadRequest || out["error"] != hub.PairPending {
		t.Fatalf("first poll = %d %v", s, out)
	}
	st := e.st
	p, ok, err := st.PendingPairing(context.Background(), strings.ToLower(strings.ReplaceAll(code, "-", "")))
	if err != nil || !ok || p.Name != name || p.Hostname != hostName {
		t.Fatalf("pending = %+v %v %v", p, ok, err)
	}
	if _, err := st.ApprovePairing(context.Background(), code, userAlice, backendID, name); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	s, out := poll()
	tok := str(t, out, keyToken)
	if s != http.StatusOK || tok == "" {
		t.Fatalf("approved poll = %d %v", s, out)
	}
	return tok
}

func TestPasskeyVaultAPI(t *testing.T) {
	t.Parallel()
	stores(t, func(t *testing.T, st *store.Store) {
		e := setup(t, st)
		tok := pairToken(t, e, "desktop")
		get := func() (int, map[string]any) {
			return call(t, http.MethodGet, e.a.url+"/api/device/passkey-vault", tok, nil)
		}
		// No vault yet.
		if s, out := get(); s != http.StatusOK || out[kv] != float64(0) || out["vault"] != "" {
			t.Fatalf("get = %d %v", s, out)
		}
		// A put needs If-Match.
		if s, _ := call(t, http.MethodPut, e.a.url+"/api/device/passkey-vault", tok, map[string]string{"vault": "x"}); s != http.StatusBadRequest {
			t.Fatalf("put without If-Match = %d", s)
		}
		// The first put claims version 1; If-Match may carry quotes.
		if s, out := put(t, e, tok, "0", "blob-1"); s != http.StatusOK || out[kv] != float64(1) {
			t.Fatalf("put = %d %v", s, out)
		}
		if s, out := get(); s != http.StatusOK || out[kv] != float64(1) || out["vault"] != "blob-1" {
			t.Fatalf("get = %d %v", s, out)
		}
		// A stale version is refused with the current one.
		if s, out := put(t, e, tok, "0", "blob-2"); s != http.StatusConflict || out["error"] != "version_conflict" || out[kv] != float64(1) {
			t.Fatalf("stale put = %d %v", s, out)
		}
		// The right version goes through, and another device of the same
		// user sees the same vault.
		if s, out := put(t, e, tok, "1", "blob-3"); s != http.StatusOK || out[kv] != float64(2) {
			t.Fatalf("put = %d %v", s, out)
		}
		tok2 := pairToken(t, e, "laptop")
		if s, out := call(t, http.MethodGet, e.a.url+"/api/device/passkey-vault", tok2, nil); s != http.StatusOK ||
			out[kv] != float64(2) || out["vault"] != "blob-3" {
			t.Fatalf("second device get = %d %v", s, out)
		}
		// A refused token is refused.
		if s, _ := call(t, http.MethodGet, e.a.url+"/api/device/passkey-vault", tok+"x", nil); s != http.StatusUnauthorized {
			t.Fatalf("bad token = %d", s)
		}
	})
}

// put stores a vault with an If-Match header.
func put(t *testing.T, e *env, tok, ifMatch, vault string) (int, map[string]any) {
	t.Helper()
	return callHeader(t, http.MethodPut, e.a.url+"/api/device/passkey-vault", tok,
		map[string]string{"vault": vault}, map[string]string{"If-Match": `"` + ifMatch + `"`})
}

// callHeader is call with extra request headers.
func callHeader(t *testing.T, method, u, token string, body any, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, u, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	return resp.StatusCode, out
}

// computers reads the vault answer's list of computers as name -> this.
func computers(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	list, ok := out["computers"].([]any)
	if !ok {
		t.Fatalf("no computers in %v", out)
	}
	res := make([]map[string]any, 0, len(list))
	for _, c := range list {
		m, ok := c.(map[string]any)
		if !ok {
			t.Fatalf("computer %v", c)
		}
		res = append(res, m)
	}
	return res
}

func TestPasskeyVaultListsComputers(t *testing.T) {
	t.Parallel()
	stores(t, func(t *testing.T, st *store.Store) {
		e := setup(t, st)
		tok := pairToken(t, e, "desktop")
		tok2 := pairToken(t, e, "laptop")
		get := func(tok string) map[string]any {
			s, out := call(t, http.MethodGet, e.a.url+"/api/device/passkey-vault", tok, nil)
			if s != http.StatusOK {
				t.Fatalf("get = %d %v", s, out)
			}
			return out
		}
		// Pulling an empty vault is not having the passkey.
		if c := computers(t, get(tok)); len(c) != 0 {
			t.Fatalf("computers of an empty vault = %v", c)
		}
		// A push lists the pusher, as this computer, with a sync time.
		s, out := put(t, e, tok, "0", "blob-1")
		if s != http.StatusOK {
			t.Fatalf("put = %d %v", s, out)
		}
		c := computers(t, out)
		if len(c) != 1 || c[0]["name"] != "desktop" || c[0]["this"] != true || c[0]["synced_at"] == nil || c[0]["id"] == "" {
			t.Fatalf("computers after a put = %v", c)
		}
		// A pull on the second device lists both; only its own is "this".
		c = computers(t, get(tok2))
		if len(c) != 2 {
			t.Fatalf("computers after a pull = %v", c)
		}
		this := map[string]any{}
		for _, m := range c {
			name, _ := m["name"].(string)
			this[name] = m["this"]
		}
		if this["laptop"] != true || this["desktop"] != false {
			t.Fatalf("this flags = %v", this)
		}
		// The list carries no vault content.
		if raw, _ := json.Marshal(c); strings.Contains(string(raw), "blob-1") {
			t.Fatalf("computers leak the vault: %s", raw)
		}
		// A device removed from the hub drops off the list.
		devs, err := st.Devices(t.Context(), userAlice)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range devs {
			if d.Name == "desktop" {
				if ok, err := st.RevokeDevice(t.Context(), userAlice, d.ID); err != nil || !ok {
					t.Fatalf("revoke = %v %v", ok, err)
				}
			}
		}
		c = computers(t, get(tok2))
		if len(c) != 1 || c[0]["name"] != "laptop" {
			t.Fatalf("computers after a revoke = %v", c)
		}
	})
}
