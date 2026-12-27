package alertauth_test

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/alertauth"
)

func TestPositiveCacheExpires(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		validFor  time.Duration
		advanceBy time.Duration
	}{
		{"token expiration", 2 * time.Second, 2 * time.Second},
		{"short cache lifetime", time.Hour, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					writeBody(t, w, validReview)
					return
				}
				writeBody(t, w, `{"status":{"authenticated":false}}`)
			}))
			defer server.Close()
			now := time.Now().Truncate(time.Second)
			reviewer := fakeReviewer(t, server)
			alertauth.SetTestClock(reviewer, func() time.Time { return now })
			auth := "Bearer " + fixtureJWT(fmt.Sprintf(`{"exp":%d}`, now.Add(tc.validFor).Unix()))
			assertCheck(t, reviewer, auth, 0)
			now = now.Add(time.Second)
			assertCheck(t, reviewer, auth, 0)
			now = now.Add(tc.advanceBy - time.Second)
			assertCheck(t, reviewer, auth, http.StatusUnauthorized)
			if got := calls.Load(); got != 2 {
				t.Errorf("TokenReviews = %d, want 2", got)
			}
		})
	}
}

func TestOnlyAllowedSuccessWithFutureExpirationIsCached(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeBody(t, w, validReview)
	}))
	t.Cleanup(server.Close)
	reviewer := fakeReviewer(t, server)
	now := time.Now()
	alertauth.SetTestClock(reviewer, func() time.Time { return now })
	tokens := []string{
		fixtureToken,
		fixtureJWT(`{}`),
		fixtureJWT(`{"exp":"4102444800"}`),
		fixtureJWT(`{"EXP":4102444800}`),
		fixtureJWT(`{"exp":1,"exp":4102444800}`),
		fixtureJWT(fmt.Sprintf(`{"exp":%d}`, now.Add(-time.Minute).Unix())),
	}
	for _, token := range tokens {
		assertCheck(t, reviewer, "Bearer "+token, 0)
	}
	server.Close()
	for _, token := range tokens {
		assertCheck(t, reviewer, "Bearer "+token, http.StatusServiceUnavailable)
	}
}

func TestReviewFailuresAreNotCached(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"invalid", `{"status":{"authenticated":false}}`, http.StatusUnauthorized},
		{"forbidden", `{"status":{"authenticated":true,"audiences":["talaria-hub"],"user":{"username":"other"}}}`, http.StatusForbidden},
		{"unavailable", `{"status":{"error":"temporarily unavailable"}}`, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					writeBody(t, w, tc.body)
					return
				}
				writeBody(t, w, validReview)
			}))
			defer server.Close()
			reviewer := fakeReviewer(t, server)
			auth := "Bearer " + fixtureJWT(fmt.Sprintf(`{"exp":%d}`, time.Now().Add(time.Hour).Unix()))
			assertCheck(t, reviewer, auth, tc.want)
			assertCheck(t, reviewer, auth, 0)
		})
	}
}

func TestPositiveCacheHasBoundedCapacity(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeBody(t, w, validReview)
	}))
	t.Cleanup(server.Close)
	reviewer := fakeReviewer(t, server)
	now := time.Now()
	alertauth.SetTestClock(reviewer, func() time.Time { return now })
	const count = 300
	tokens := make([]string, 0, count)
	for i := range count {
		auth := "Bearer " + fixtureJWT(fmt.Sprintf(`{"exp":%d,"id":%d}`, now.Add(time.Hour).Unix(), i))
		tokens = append(tokens, auth)
		assertCheck(t, reviewer, auth, 0)
	}
	server.Close()
	hits := 0
	for _, auth := range tokens {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/alerts", http.NoBody)
		r.Header.Set("Authorization", auth)
		switch got := reviewer.Check(r); got {
		case 0:
			hits++
		case http.StatusServiceUnavailable:
		default:
			t.Errorf("Check = %d, want success or 503", got)
		}
	}
	if hits == 0 || hits == count {
		t.Errorf("cache hits = %d, want some but not all cached after capacity exceeded", hits)
	}
}

func fixtureJWT(claims string) string {
	return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".c2ln"
}
