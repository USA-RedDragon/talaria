package hubapi_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/USA-RedDragon/talaria/internal/hubapi"
)

func TestPasskeyVaultGetPut(t *testing.T) {
	t.Parallel()
	version := int64(3)
	vault := "blob-1"
	var ifMatch, method, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/api/device/passkey-vault" {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"version": version, "vault": vault,
				"computers": []map[string]any{{"id": "d_1", "name": "Framework laptop", "synced_at": 1800000000, "this": false}}})
		case http.MethodPut:
			ifMatch = r.Header.Get("If-Match")
			var body struct {
				Vault string `json:"vault"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if ifMatch == "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"if_match_required"}`))
				return
			}
			want := `"` + itoa(version) + `"`
			if ifMatch != want {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"version_conflict","version":"` + itoa(version) + `"}`))
				return
			}
			vault = body.Vault
			version++
			_ = json.NewEncoder(w).Encode(map[string]any{"version": version,
				"computers": []map[string]any{{"id": "d_2", "name": "desktop", "synced_at": 1800000100, "this": true}}})
		}
	}))
	defer srv.Close()
	c := hubapi.New(srv.URL, "tok", "test")
	got, err := c.PasskeyVaultGet(t.Context())
	if err != nil || got.Version != 3 || got.Vault != "blob-1" {
		t.Fatalf("get = %+v %v", got, err)
	}
	if len(got.Computers) != 1 || got.Computers[0] != (hubapi.VaultComputer{ID: "d_1", Name: "Framework laptop", SyncedAt: 1800000000}) {
		t.Fatalf("get computers = %+v", got.Computers)
	}
	if method != http.MethodGet || path != "/api/device/passkey-vault" {
		t.Fatalf("get went %s %s", method, path)
	}
	put, err := c.PasskeyVaultPut(t.Context(), 3, "blob-2")
	if err != nil || put.Version != 4 {
		t.Fatalf("put = %+v %v", put, err)
	}
	if len(put.Computers) != 1 || !put.Computers[0].This || put.Computers[0].Name != "desktop" {
		t.Fatalf("put computers = %+v", put.Computers)
	}
	if ifMatch != `"3"` {
		t.Fatalf("If-Match = %q", ifMatch)
	}
	// A stale version surfaces as a conflict the caller can map.
	_, staleErr := c.PasskeyVaultPut(t.Context(), 2, "blob-3")
	var he *hubapi.Error
	if !errors.As(staleErr, &he) || he.Code != "version_conflict" {
		t.Fatalf("stale put err = %v", staleErr)
	}
	again, err := c.PasskeyVaultGet(t.Context())
	if err != nil || again.Vault != "blob-2" {
		t.Fatalf("get after put = %+v %v", again, err)
	}
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}
