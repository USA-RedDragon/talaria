package alertauth_test

import (
	"context"
	"encoding/pem"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/alertauth"
)

const (
	caFile    = "ca.crt"
	tokenFile = "token"
)

func TestNewWithoutInClusterCredentials(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	reviewer := alertauth.New([]string{fixtureIdentity})
	assertCheck(t, reviewer, "", http.StatusUnauthorized)
	assertCheck(t, reviewer, "Bearer "+fixtureToken, http.StatusServiceUnavailable)
}

func TestInClusterReviewerRereadsProjectedToken(t *testing.T) {
	t.Parallel()
	const rotated = "rotated-api-token"
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := fixtureAPIToken
		if calls.Add(1) > 1 {
			want = rotated
		}
		if r.Header.Get("Authorization") != "Bearer "+want {
			t.Error("request did not use current projected credential")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeBody(t, w, validReview)
	}))
	defer server.Close()
	dir, host, port := projectedCredentials(t, server)
	reviewer := alertauth.NewTestInClusterReviewer([]string{fixtureIdentity}, host, port, dir)
	assertCheck(t, reviewer, "Bearer "+fixtureToken, 0)
	replacement := filepath.Join(dir, "replacement")
	writeFile(t, replacement, []byte(rotated+"\n"))
	if err := os.Rename(replacement, filepath.Join(dir, tokenFile)); err != nil {
		t.Fatal(err)
	}
	assertCheck(t, reviewer, "Bearer "+fixtureToken, 0)
	writeFile(t, filepath.Join(dir, tokenFile), []byte("\n"))
	assertCheck(t, reviewer, "Bearer "+fixtureToken, http.StatusServiceUnavailable)
	if err := os.Remove(filepath.Join(dir, tokenFile)); err != nil {
		t.Fatal(err)
	}
	assertCheck(t, reviewer, "Bearer "+fixtureToken, http.StatusServiceUnavailable)
	if got := calls.Load(); got != 2 {
		t.Errorf("TokenReviews = %d, want 2", got)
	}
}

func TestInClusterReviewerRejectsUntrustedEndpoint(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeBody(t, w, validReview)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	dir, host, port := projectedCredentials(t, server)
	if err := server.Certificate().VerifyHostname("localhost"); err == nil {
		t.Fatal("fake server certificate unexpectedly covers localhost")
	}
	reviewer := alertauth.NewTestInClusterReviewer([]string{fixtureIdentity}, "localhost", port, dir)
	assertCheck(t, reviewer, "Bearer "+fixtureToken, http.StatusServiceUnavailable)
	writeFile(t, filepath.Join(dir, caFile), []byte("invalid CA bundle"))
	reviewer = alertauth.NewTestInClusterReviewer([]string{fixtureIdentity}, host, port, dir)
	assertCheck(t, reviewer, "Bearer "+fixtureToken, http.StatusServiceUnavailable)
	if got := calls.Load(); got != 0 {
		t.Errorf("untrusted endpoint received %d TokenReviews", got)
	}
}

func TestInClusterReviewerNeverFollowsRedirect(t *testing.T) {
	t.Parallel()
	var origin, target atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == reviewPath {
			origin.Add(1)
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
			return
		}
		target.Add(1)
		writeBody(t, w, validReview)
	}))
	defer server.Close()
	dir, host, port := projectedCredentials(t, server)
	reviewer := alertauth.NewTestInClusterReviewer([]string{fixtureIdentity}, host, port, dir)
	assertCheck(t, reviewer, "Bearer "+fixtureToken, http.StatusServiceUnavailable)
	if origin.Load() != 1 || target.Load() != 0 {
		t.Error("expected exactly one review request and no redirect follow-up")
	}
}

func TestInClusterReviewUsesRequestCancellation(t *testing.T) {
	t.Parallel()
	arrived := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("read fake request: %v", err)
			return
		}
		close(arrived)
		select {
		case <-r.Context().Done():
		case <-release:
		}
		writeBody(t, w, validReview)
	}))
	defer server.Close()
	defer close(release)
	dir, host, port := projectedCredentials(t, server)
	reviewer := alertauth.NewTestInClusterReviewer([]string{fixtureIdentity}, host, port, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/alerts", http.NoBody)
	r.Header.Set("Authorization", "Bearer "+fixtureToken)
	result := make(chan int, 1)
	go func() { result <- reviewer.Check(r) }()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("TokenReview never reached the fake server")
	}
	cancel()
	select {
	case got := <-result:
		if got != http.StatusServiceUnavailable {
			t.Errorf("canceled check = %d, want 503", got)
		}
	case <-time.After(time.Second):
		t.Fatal("TokenReview did not honor request cancellation")
	}
}

func projectedCredentials(t *testing.T, server *httptest.Server) (string, string, string) {
	t.Helper()
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, tokenFile), []byte(fixtureAPIToken+"\n"))
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	writeFile(t, filepath.Join(dir, caFile), ca)
	return dir, host, port
}
