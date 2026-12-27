package alertauth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/alertauth"
)

const (
	reviewPath      = "/apis/authentication.k8s.io/v1/tokenreviews"
	reviewVersion   = "authentication.k8s.io/v1"
	reviewKind      = "TokenReview"
	reviewAudience  = "talaria-hub"
	fixtureIdentity = "system:serviceaccount:fixture:sender"
	fixtureToken    = "submitted-token"
	fixtureAPIToken = "review-api-token"
	validReview     = `{"status":{"authenticated":true,"audiences":["talaria-hub"],"user":{"username":"system:serviceaccount:fixture:sender"}}}`
)

func TestReviewAcceptsAllowedIdentity(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != reviewPath || r.Header.Get("Authorization") != "Bearer "+fixtureAPIToken || r.Header.Get("Content-Type") != "application/json" {
			t.Error("incorrect TokenReview request metadata")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Spec       struct {
				Token     string   `json:"token"`
				Audiences []string `json:"audiences"`
			} `json:"spec"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.APIVersion != reviewVersion || body.Kind != reviewKind || body.Spec.Token != fixtureToken || len(body.Spec.Audiences) != 1 || body.Spec.Audiences[0] != reviewAudience {
			t.Error("incorrect TokenReview request body")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeBody(t, w, validReview)
	}))
	defer server.Close()
	reviewer := fakeReviewer(t, server)
	assertCheck(t, reviewer, "Bearer "+fixtureToken, 0)
}

func TestMalformedCredentialsNeverReachReview(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeBody(t, w, validReview)
	}))
	defer server.Close()
	reviewer := fakeReviewer(t, server)
	for _, headers := range [][]string{
		nil,
		{"Basic " + fixtureToken},
		{"Bearer"},
		{"Bearer "},
		{"Bearer first second"},
		{"Bearer first, Bearer second"},
		{"Bearer invalid=padding"},
		{"Bearer " + strings.Repeat("x", 16*1024+1)},
		{"Bearer " + fixtureToken, "Bearer other"},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alerts", http.NoBody)
		for _, header := range headers {
			r.Header.Add("Authorization", header)
		}
		if got := reviewer.Check(r); got != http.StatusUnauthorized {
			t.Errorf("malformed credential returned %d, want 401", got)
		}
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("malformed credentials made %d TokenReviews, want 0", got)
	}
	assertCheck(t, reviewer, "bEaReR  valid~format+/==", 0)
}

func TestReviewResponses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   int
	}{
		{"rejected token", http.StatusCreated, `{"status":{}}`, http.StatusUnauthorized},
		{"no audience", http.StatusOK, `{"status":{"authenticated":true,"user":{"username":"system:serviceaccount:fixture:sender"}}}`, http.StatusUnauthorized},
		{"wrong audience", http.StatusOK, `{"status":{"authenticated":true,"audiences":["other"],"user":{"username":"system:serviceaccount:fixture:sender"}}}`, http.StatusUnauthorized},
		{"one matching audience", http.StatusOK, strings.Replace(validReview, `"talaria-hub"`, `"other","talaria-hub"`, 1), 0},
		{"forbidden username", http.StatusCreated, strings.Replace(validReview, fixtureIdentity, fixtureIdentity+"-other", 1), http.StatusForbidden},
		{"no username", http.StatusCreated, strings.Replace(validReview, fixtureIdentity, "", 1), http.StatusForbidden},
		{"uncertain review", http.StatusCreated, `{"status":{"error":"review unavailable"}}`, http.StatusServiceUnavailable},
		{"API credential denied", http.StatusUnauthorized, "", http.StatusServiceUnavailable},
		{"review API forbidden", http.StatusForbidden, "", http.StatusServiceUnavailable},
		{"API overloaded", http.StatusTooManyRequests, "", http.StatusServiceUnavailable},
		{"API failed", http.StatusInternalServerError, "", http.StatusServiceUnavailable},
		{"malformed JSON", http.StatusOK, "{", http.StatusServiceUnavailable},
		{"duplicate status", http.StatusOK, strings.Replace(validReview, `"status":`, `"status":{},"status":`, 1), http.StatusServiceUnavailable},
		{"wrong status field", http.StatusOK, strings.Replace(validReview, `"status":`, `"Status":`, 1), http.StatusServiceUnavailable},
		{"unexpected JSON suffix", http.StatusOK, validReview + "{}", http.StatusServiceUnavailable},
		{"oversized body", http.StatusOK, validReview + strings.Repeat(" ", 64*1024), http.StatusServiceUnavailable},
		{"missing status", http.StatusOK, `{"kind":"TokenReview"}`, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				writeBody(t, w, tc.body)
			}))
			defer server.Close()
			assertCheck(t, fakeReviewer(t, server), "Bearer "+fixtureToken, tc.want)
		})
	}
}

func fakeReviewer(t *testing.T, server *httptest.Server) *alertauth.Reviewer {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, tokenFile), []byte(fixtureAPIToken+"\n"))
	return alertauth.NewTestReviewer([]string{fixtureIdentity}, server.Client(), server.URL+reviewPath, dir)
}

func writeBody(t *testing.T, w http.ResponseWriter, body string) {
	t.Helper()
	if _, err := w.Write([]byte(body)); err != nil {
		t.Errorf("write fake response: %v", err)
	}
}

func writeFile(t *testing.T, name string, body []byte) {
	t.Helper()
	if err := os.WriteFile(name, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertCheck(t *testing.T, reviewer *alertauth.Reviewer, authorization string, want int) {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alerts", http.NoBody)
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}
	if got := reviewer.Check(r); got != want {
		t.Fatalf("Check = %d, want %d", got, want)
	}
}
