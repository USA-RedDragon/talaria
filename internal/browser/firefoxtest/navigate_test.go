//go:build unix

package firefoxtest_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
)

func TestFirefoxNavigation(t *testing.T) { //nolint:paralleltest // one Firefox at a time
	if os.Getenv("HERMES_BROWSER_E2E") != "1" {
		t.Skip("set HERMES_BROWSER_E2E=1 to drive a throwaway headless Firefox")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	const app, idp = "navapp.test", "navidp.test"
	const loginPath, callbackPath, dashboardPath = "/login", "/login/generic_oauth", "/dashboard"
	b, bc, _ := startFirefoxWithFixture(ctx, t, func(profile, _ string, _ *broker.Options) {
		writeFile(t, filepath.Join(profile, "user.js"), []byte(userJS+
			`user_pref("network.dns.localDomains", "`+app+`,`+idp+`");`+"\n"))
	})
	ca, cert := testCA(t, app, idp, loopback)
	seedLogins(ctx, t, bc, ca, [][3]string{})
	h := &hits{n: map[string]int{}}
	srv := httptest.NewUnstartedServer(nil)
	t.Cleanup(srv.Close)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	appURL, idpURL := "https://"+net.JoinHostPort(app, port), "https://"+net.JoinHostPort(idp, port)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.add(r.URL.Path)
		w.Header().Set("Cache-Control", "no-store")
		switch r.URL.Path {
		case "/":
			http.Redirect(w, r, loginPath, http.StatusFound)
		case loginPath:
			http.Redirect(w, r, callbackPath, http.StatusTemporaryRedirect)
		case callbackPath:
			if r.URL.Query().Get("code") == "fixture" {
				http.Redirect(w, r, dashboardPath, http.StatusFound)
			} else {
				http.Redirect(w, r, idpURL+"/authorize", http.StatusFound)
			}
		case "/session":
			http.SetCookie(w, &http.Cookie{
				Name: "fixture_session", Value: "signed-in", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
			})
			_, _ = io.WriteString(w, "signed in to identity provider")
		case "/authorize":
			if c, err := r.Cookie("fixture_session"); err != nil || c.Value != "signed-in" {
				http.Error(w, "not signed in to identity provider", http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, appURL+callbackPath+"?code=fixture", http.StatusFound)
		case dashboardPath:
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<title>Signed in</title>")
		case "/no-content":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
	srv.StartTLS()
	newContext(ctx, t, bc, idpURL+"/session")
	t.Setenv("HERMES_BROWSER_E2E_NAV_REDIRECT", "1")
	pluginLayer(ctx, t, b, appURL, srv.URL, nil, "test_private_redirect", "test_reused_tab_no_document_is_error")
	if n := h.get("/authorize"); n != 1 {
		t.Fatalf("identity provider got %d authorize requests; only the approved navigation may reach it", n)
	}
	if n := h.get("/no-content"); n != 1 {
		t.Fatalf("reused tab sent %d requests to the no-content endpoint, want 1", n)
	}
}
