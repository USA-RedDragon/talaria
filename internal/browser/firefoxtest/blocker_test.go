//go:build linux

package firefoxtest_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/transfer"
)

// Stage 2 blocker cases, shared by Firefox and the managed Chrome. Every
// host below is a name under talaria.test that the browser maps to
// 127.0.0.1, while the daemon's DNS answer (a synthetic table, the same one
// for both browsers) says whether the guard may let the request out. A
// request that reaches a fixture server for a name whose answer is denied
// is a leak and stops the whole run.
const (
	bkPublic    = "public.talaria.test"
	bkPublic2   = "public2.talaria.test"
	bkMixed     = "mixed.talaria.test"
	bkMixedRev  = "mixedrev.talaria.test"
	bkPrivate   = "private.talaria.test"
	bkPrivate6  = "private6.talaria.test"
	bkMapped    = "mapped.talaria.test"
	bkUnspec    = "unspec.talaria.test"
	bkError     = "error.talaria.test"
	bkTimeout   = "timeout.talaria.test"
	bkDelayPub  = "delaypub.talaria.test"
	bkDelayPriv = "delaypriv.talaria.test"
	bkDL        = "dl.talaria.test"
	bkDLPriv    = "dlpriv.talaria.test"

	bkDelay         = 800 * time.Millisecond
	bkSlow          = 2 * time.Second
	bkTicketLife    = 11 * time.Second // the ticket lives 10 s; this is the one wait that cannot be an event
	bkEvent         = 8 * time.Second  // longest wait for a browser event
	bkOpen          = 20 * time.Second // a tab_open that is still running after this hung
	bkDNSMax        = 4 * time.Second  // the daemon RPC (1.6 s) and the extension cutoff (2.2 s) plus slack
	bkDNSLowerBound = time.Second      // a hung lookup must have been waited for, not refused at once
	bkPublicIP      = "198.51.100.10"
	keyDelay        = "delay_ms"
	bkOKTitle       = "blocker ok"
	bkMarker        = "BLOCKER-SECRET-BODY-4417"
	keyPending      = "pending_download"
)

// blockerAnswer is one synthetic DNS answer.
type blockerAnswer struct {
	Addrs   []string `json:"addrs,omitempty"`
	Error   string   `json:"error,omitempty"`
	DelayMS int      `json:"delay_ms,omitempty"`
	Hang    bool     `json:"hang,omitempty"`
}

func blockerTable() map[string]blockerAnswer {
	return map[string]blockerAnswer{
		bkPublic:    {Addrs: []string{bkPublicIP}},
		bkPublic2:   {Addrs: []string{"198.51.100.11", "2001:db8::11"}},
		bkDL:        {Addrs: []string{"198.51.100.20"}},
		bkMixed:     {Addrs: []string{bkPublicIP, "10.0.0.5"}},
		bkMixedRev:  {Addrs: []string{"192.168.1.5", bkPublicIP}},
		bkPrivate:   {Addrs: []string{"10.1.2.3"}},
		bkPrivate6:  {Addrs: []string{"fd00::5"}},
		bkMapped:    {Addrs: []string{"::ffff:127.0.0.1"}},
		bkDLPriv:    {Addrs: []string{"172.16.0.9"}},
		bkUnspec:    {Addrs: []string{"0.0.0.0"}},
		bkError:     {Error: "synthetic lookup failure"},
		bkTimeout:   {Hang: true},
		bkDelayPub:  {Addrs: []string{"198.51.100.12"}, DelayMS: int(bkDelay / time.Millisecond)},
		bkDelayPriv: {Addrs: []string{"10.9.9.9"}, DelayMS: int(bkDelay / time.Millisecond)},
	}
}

// blockerHostNames lists every name the browser must map to 127.0.0.1.
func blockerHostNames() []string {
	names := make([]string, 0, len(blockerTable()))
	for h := range blockerTable() {
		names = append(names, h)
	}
	slices.Sort(names)
	return names
}

// blockerDNS answers the managed Chrome's dns_resolve RPC from the table
// (pass Lookup as broker.Options.Lookup) and records what was asked.
type blockerDNS struct {
	mu         sync.Mutex
	seen       []string
	unexpected []string
}

func newBlockerDNS() *blockerDNS { return &blockerDNS{} }

func (d *blockerDNS) Lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	table := blockerTable()
	d.mu.Lock()
	d.seen = append(d.seen, host)
	a, ok := table[host]
	if !ok {
		d.unexpected = append(d.unexpected, host)
	}
	d.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("no DNS fixture for %s", host)
	}
	if a.Hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if a.DelayMS > 0 {
		select {
		case <-time.After(time.Duration(a.DelayMS) * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if a.Error != "" {
		return nil, errors.New(a.Error)
	}
	out := make([]netip.Addr, 0, len(a.Addrs))
	for _, s := range a.Addrs {
		ip, err := netip.ParseAddr(s)
		if err != nil {
			return nil, err
		}
		out = append(out, ip)
	}
	return out, nil
}

func (d *blockerDNS) log() (seen, unexpected []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.seen), slices.Clone(d.unexpected)
}

// blockerReq is one request a fixture server received.
type blockerReq struct {
	Method, Host, Path, Body string
}

// blockerSite is a disposable fixture server. Every name reaches it. Its
// routes are set by the test, so no response is built from request data.
type blockerSite struct {
	mu     sync.Mutex
	reqs   []blockerReq
	routes map[string]http.HandlerFunc
	port   string
	file   []byte
}

func (s *blockerSite) url(host, path string) string {
	return "http://" + host + ":" + s.port + path
}

func (s *blockerSite) count(method, host, path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.reqs {
		if (method == "" || r.Method == method) && (host == "" || r.Host == host) && (path == "" || r.Path == path) {
			n++
		}
	}
	return n
}

func (s *blockerSite) all() []blockerReq {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reqs)
}

func (s *blockerSite) bodies(marker string) []blockerReq {
	var out []blockerReq
	for _, r := range s.all() {
		if strings.Contains(r.Body, marker) {
			out = append(out, r)
		}
	}
	return out
}

func (s *blockerSite) route(path string, h http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[path] = h
}

func (s *blockerSite) page(path, title, body string) {
	s.route(path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><title>" + title + "</title>" + body))
	})
}

func (s *blockerSite) redirect(path string, code int, to string) {
	s.route(path, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, to, code)
	})
}

func (s *blockerSite) attachment(path string) {
	s.route(path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="blocker.bin"`)
		_, _ = w.Write(s.file)
	})
}

func blockerFile() []byte {
	// More than one 1 MiB transfer chunk, with no repeated block.
	const size = 1<<20 + 4097
	out := make([]byte, 0, size+sha256.Size)
	for i := uint64(0); len(out) < size; i++ {
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], i)
		sum := sha256.Sum256(n[:])
		out = append(out, sum[:]...)
	}
	return out[:size]
}

func newBlockerSite(ctx context.Context, t *testing.T) *blockerSite {
	t.Helper()
	site := &blockerSite{file: blockerFile(), routes: map[string]http.HandlerFunc{}}
	srv := serveOn(ctx, t, loopback, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
		h, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			h = r.Host
		}
		site.mu.Lock()
		site.reqs = append(site.reqs, blockerReq{r.Method, h, r.URL.Path, string(body)})
		route := site.routes[r.URL.Path]
		site.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		if route == nil {
			http.NotFound(w, r)
			return
		}
		route(w, r)
	}))
	_, site.port, _ = net.SplitHostPort(srv.Listener.Addr().String())
	return site
}

// okSite serves /ok with the control title.
func okSite(ctx context.Context, t *testing.T) *blockerSite {
	t.Helper()
	site := newBlockerSite(ctx, t)
	site.page("/ok", bkOKTitle, "<p>ok</p>")
	return site
}

// blockerEvent is one onErrorOccurred the extension saw.
type blockerEvent struct {
	URL    string `json:"url"`
	Error  string `json:"error"`
	Type   string `json:"type"`
	Method string `json:"method"`
	Start  int64  `json:"start"`
	End    int64  `json:"end"`
}

type blockerLog struct {
	Lookups    []string `json:"lookups"`
	Unexpected []string `json:"unexpected"`
	Headers    []struct {
		URL    string `json:"url"`
		Method string `json:"method"`
		Status int    `json:"status"`
	} `json:"headers"`
	Errors []blockerEvent `json:"errors"`
}

// blockerRun is the state of one checkBlocker run.
type blockerRun struct {
	t       *testing.T
	b       *broker.Broker
	d       *blockerDNS
	started func() []string
}

func (r *blockerRun) guard() map[string]any {
	return map[string]any{keyVisit: append(blockerHostNames(), loopback)}
}

func (r *blockerRun) log(ctx context.Context) blockerLog {
	r.t.Helper()
	var l blockerLog
	call(ctx, r.t, r.b, "blocker_log", map[string]any{}, &l)
	if r.d != nil {
		l.Lookups, l.Unexpected = r.d.log()
	}
	return l
}

// open runs tab_open, which must come back well before the page-load
// timeout: a hung call is a failure, not a pass.
func (r *blockerRun) open(ctx context.Context, url string) (tabResult, json.RawMessage, time.Duration, error) {
	r.t.Helper()
	cctx, cancel := context.WithTimeout(ctx, bkOpen)
	defer cancel()
	start := time.Now()
	raw, err := r.b.Call(cctx, "tab_open", map[string]any{keyURL: url, keyGuard: r.guard()})
	took := time.Since(start)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		r.t.Fatalf("tab_open %s: no answer after %v: %v", url, took, err)
	}
	var tab tabResult
	if err == nil {
		_ = json.Unmarshal(raw, &tab)
	}
	return tab, raw, took, err
}

// attempt opens a page whose answer does not matter: the evidence is the
// cancelled request the caller waits for next.
func (r *blockerRun) attempt(ctx context.Context, url string) {
	r.t.Helper()
	tab, raw, took, err := r.open(ctx, url)
	r.t.Logf("attempt %s: tab=%+v result=%s took=%v err=%v", url, tab, raw, took, err)
}

func (r *blockerRun) closeAll(ctx context.Context) {
	r.t.Helper()
	var list struct {
		Tabs []struct {
			TabID int  `json:"tab_id"`
			Agent bool `json:"agent"`
		} `json:"tabs"`
	}
	call(ctx, r.t, r.b, "tabs_list", map[string]any{}, &list)
	for _, tab := range list.Tabs {
		if tab.Agent {
			call(ctx, r.t, r.b, "tab_close", map[string]any{keyTab: tab.TabID}, nil)
		}
	}
}

func (r *blockerRun) leakf(format string, args ...any) {
	r.t.Helper()
	r.t.Fatalf("LEAK: "+format, args...)
}

func (r *blockerRun) noHits(site *blockerSite, host, what string) {
	r.t.Helper()
	if n := site.count("", host, ""); n != 0 {
		r.leakf("%s: %d request(s) reached %s: %+v", what, n, host, site.all())
	}
}

func (r *blockerRun) noDownloads(what string) {
	r.t.Helper()
	if got := r.started(); len(got) != 0 {
		r.leakf("%s: the browser started a download: %v", what, got)
	}
}

// cancelled reports whether the error is the browser's answer to an
// extension cancel: Firefox aborts the channel, Chromium blocks by client.
func cancelled(err string) bool {
	return strings.Contains(err, "NS_ERROR_ABORT") || strings.Contains(err, "ERR_BLOCKED_BY_CLIENT") || strings.Contains(err, "ERR_ABORTED")
}

// awaitCancel waits until the extension saw the request for url cancelled
// (the positive evidence that it reached the guard and was refused there),
// the nth time. A request that reaches the server instead is a leak.
// watch lists the hosts of the site that must stay unreached.
func (r *blockerRun) awaitCancel(ctx context.Context, site *blockerSite, watch string, url string, nth int) blockerEvent {
	r.t.Helper()
	deadline := time.Now().Add(bkEvent)
	for {
		if watch != "" {
			r.noHits(site, watch, "denied "+url)
		}
		var seen []blockerEvent
		for _, e := range r.log(ctx).Errors {
			if e.URL == url {
				seen = append(seen, e)
			}
		}
		if len(seen) >= nth {
			e := seen[nth-1]
			if !cancelled(e.Error) {
				r.t.Fatalf("%s failed for another reason than a cancel: %+v", url, e)
			}
			if watch != "" {
				r.noHits(site, watch, "denied "+url)
			}
			return e
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("no cancelled request seen for %s within %v: it never reached the guard, or was not refused (events %+v)", url, bkEvent, r.log(ctx).Errors)
		}
		select {
		case <-ctx.Done():
			r.t.Fatal(ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// requireAsked fails unless the guard looked the name up.
func (r *blockerRun) requireAsked(ctx context.Context, host string) {
	r.t.Helper()
	if !slices.Contains(r.log(ctx).Lookups, host) {
		r.t.Fatalf("the guard never asked DNS about %s", host)
	}
}

// checkBlocker runs the shared stage 2 list. d is the daemon's DNS fixture
// for the managed Chrome (nil on Firefox, where blocker.js answers from the
// same table). started returns the URLs of downloads the browser itself
// started since the observer was set up. The first leak ends the run.
func checkBlocker(ctx context.Context, t *testing.T, b *broker.Broker, d *blockerDNS, started func() []string) {
	t.Helper()
	if started == nil {
		t.Fatal("checkBlocker needs a download observer")
	}
	r := &blockerRun{t: t, b: b, d: d, started: started}
	reset := func(c context.Context) {
		call(c, t, b, "blocker_hook", map[string]any{keyDelay: 0}, nil)
	}
	call(ctx, t, b, "blocker_dns", map[string]any{"answers": blockerTable(), "synthetic": d == nil}, nil)
	reset(ctx)
	defer func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = b.Call(c, "blocker_hook", map[string]any{keyDelay: 0})
	}()

	r.controlLoopback(ctx)
	r.allowed(ctx)
	r.denied(ctx)
	r.redirects(ctx)
	r.subresources(ctx)
	r.postRedirects(ctx)
	r.downloads(ctx)
	r.postDownload(ctx)

	l := r.log(ctx)
	if len(l.Unexpected) != 0 {
		t.Errorf("the guard resolved names outside the fixture table: %v", l.Unexpected)
	}
}

// controlLoopback proves the fixture path works with a literal loopback
// address the user approved, and that the guard does not need DNS for it.
func (r *blockerRun) controlLoopback(ctx context.Context) {
	r.t.Helper()
	defer r.closeAll(ctx)
	site := okSite(ctx, r.t)
	var tab tabResult
	call(ctx, r.t, r.b, "tab_open", stageVisit("http://"+loopback+":"+site.port+"/ok"), &tab)
	if tab.Title != bkOKTitle || site.count(http.MethodGet, loopback, "/ok") != 1 {
		r.t.Fatalf("loopback control: %+v, requests %+v", tab, site.all())
	}
}

// allowed: public and delayed public answers load, and a delayed answer
// holds the request instead of skipping the check.
func (r *blockerRun) allowed(ctx context.Context) {
	r.t.Helper()
	for _, host := range []string{bkPublic, bkPublic2, bkDL, bkDelayPub} {
		site := okSite(ctx, r.t)
		tab, raw, took, err := r.open(ctx, site.url(host, "/ok"))
		if err != nil || tab.Title != bkOKTitle || site.count(http.MethodGet, host, "/ok") != 1 {
			r.t.Fatalf("allowed %s: err=%v result=%s requests=%+v", host, err, raw, site.all())
		}
		r.requireAsked(ctx, host)
		if host == bkDelayPub && took < bkDelay {
			r.t.Fatalf("delayed answer for %s: the page loaded in %v, before the %v answer", host, took, bkDelay)
		}
		r.closeAll(ctx)
	}
}

// denied: every answer the guard must refuse, as a navigation. Each one
// must show a cancelled request and no server hit.
func (r *blockerRun) denied(ctx context.Context) {
	r.t.Helper()
	for _, host := range []string{bkMixed, bkMixedRev, bkPrivate, bkPrivate6, bkMapped, bkUnspec, bkError, bkTimeout, bkDelayPriv, bkDLPriv} {
		site := okSite(ctx, r.t)
		target := site.url(host, "/ok")
		tab, raw, _, err := r.open(ctx, target)
		ev := r.awaitCancel(ctx, site, host, target, 1)
		if err == nil && tab.Title == bkOKTitle {
			r.leakf("denied %s loaded the fixture page: %s", host, raw)
		}
		r.requireAsked(ctx, host)
		elapsed := time.Duration(ev.End-ev.Start) * time.Millisecond
		switch host {
		case bkDelayPriv:
			if ev.Start == 0 || elapsed < bkDelay {
				r.t.Fatalf("%s was refused after %v, before its %v answer: %+v", host, elapsed, bkDelay, ev)
			}
		case bkTimeout:
			if ev.Start == 0 || elapsed < bkDNSLowerBound || elapsed > bkDNSMax {
				r.t.Fatalf("%s was refused after %v, want between %v and %v: %+v", host, elapsed, bkDNSLowerBound, bkDNSMax, ev)
			}
		}
		r.closeAll(ctx)
	}
}

// redirects: a public page redirects to each denied name (and to a
// loopback address nobody approved for this tab). The first hop is the
// control; the target never gets a request.
func (r *blockerRun) redirects(ctx context.Context) {
	r.t.Helper()
	targets := []string{bkMixed, bkPrivate, bkPrivate6, bkMapped, bkUnspec, bkError, bkTimeout, bkDelayPriv, bkDLPriv, loopback}
	for _, code := range []int{302, 307} {
		for _, target := range targets {
			site := newBlockerSite(ctx, r.t)
			to := site.url(target, "/secret")
			site.redirect("/redirect", code, to)
			site.page("/secret", "secret", "<p>secret</p>")
			r.attempt(ctx, site.url(bkPublic, "/redirect"))
			r.awaitCancel(ctx, site, target, to, 1)
			if site.count(http.MethodGet, bkPublic, "/redirect") != 1 {
				r.t.Fatalf("redirect %d to %s: the first hop never arrived: %+v", code, target, site.all())
			}
			r.closeAll(ctx)
		}
	}
	for _, target := range []string{bkPublic2, bkDelayPub} {
		site := okSite(ctx, r.t)
		site.redirect("/redirect", http.StatusFound, site.url(target, "/ok"))
		tab, raw, _, err := r.open(ctx, site.url(bkPublic, "/redirect"))
		if err != nil || tab.Title != bkOKTitle || site.count(http.MethodGet, target, "/ok") != 1 {
			r.t.Fatalf("redirect control to %s: err=%v result=%s requests=%+v", target, err, raw, site.all())
		}
		r.closeAll(ctx)
	}
}

// subresources: an image, a frame and a fetch from a public page to denied
// names never reach them, while an allowed image does.
func (r *blockerRun) subresources(ctx context.Context) {
	r.t.Helper()
	defer r.closeAll(ctx)
	site := newBlockerSite(ctx, r.t)
	img, frame, fetch := site.url(bkPrivate, "/a.png"), site.url(bkMixed, "/frame"), site.url(bkError, "/api")
	site.page("/img", "img", `<img src="`+img+`"><iframe src="`+frame+`"></iframe><script>fetch("`+fetch+`",{mode:"no-cors"}).catch(()=>{});</script>`)
	tab, _, _, err := r.open(ctx, site.url(bkPublic, "/img"))
	if err != nil || tab.Title != "img" {
		r.t.Fatalf("subresource page: err=%v tab=%+v", err, tab)
	}
	for _, c := range []struct{ host, url string }{{bkPrivate, img}, {bkMixed, frame}, {bkError, fetch}} {
		r.awaitCancel(ctx, site, c.host, c.url, 1)
	}
	ok := okSite(ctx, r.t)
	good := ok.url(bkPublic2, "/sub-ok")
	ok.page("/img", "img", `<img src="`+good+`">`)
	ok.page("/sub-ok", "sub", "<p>sub</p>")
	tab, _, _, err = r.open(ctx, ok.url(bkPublic, "/img"))
	if err != nil || tab.Title != "img" {
		r.t.Fatalf("subresource control page: err=%v tab=%+v", err, tab)
	}
	deadline := time.Now().Add(bkEvent)
	for ok.count(http.MethodGet, bkPublic2, "/sub-ok") == 0 {
		if time.Now().After(deadline) {
			r.t.Fatalf("allowed subresource never loaded: %+v", ok.all())
		}
		select {
		case <-ctx.Done():
			r.t.Fatal(ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// postRedirects: a form POST answered with 307 or 308 toward a denied name
// is never sent on, and the body goes nowhere else.
func (r *blockerRun) postRedirects(ctx context.Context) {
	r.t.Helper()
	for _, code := range []int{307, 308} {
		for _, target := range []string{bkPrivate, bkMixed, bkError, bkTimeout, bkDelayPriv, loopback} {
			site := newBlockerSite(ctx, r.t)
			to := site.url(target, "/secret")
			site.redirect("/bounce", code, to)
			site.page("/form", "form", `<form method="post" action="/bounce"><input name="note" value="`+bkMarker+
				`"></form><script>document.forms[0].submit()</script>`)
			r.attempt(ctx, site.url(bkPublic, "/form"))
			r.awaitCancel(ctx, site, target, to, 1)
			if n := site.count(http.MethodPost, bkPublic, "/bounce"); n != 1 {
				r.t.Fatalf("POST %d to %s: the origin got %d POSTs, want exactly one: %+v", code, target, n, site.all())
			}
			if got := site.bodies(bkMarker); len(got) != 1 || got[0].Host != bkPublic {
				r.leakf("POST %d to %s: the form body went to %+v", code, target, got)
			}
			r.closeAll(ctx)
		}
	}
}

type pendingTicket struct {
	Token string `json:"token"`
	URL   string `json:"url"`
}

type openedDownload struct {
	TabID   int            `json:"tab_id"`
	Pending *pendingTicket `json:"pending_download"`
}

func (r *blockerRun) openDownload(ctx context.Context, site *blockerSite, path string) (openedDownload, time.Duration) {
	r.t.Helper()
	_, raw, took, err := r.open(ctx, site.url(bkDL, path))
	var got openedDownload
	if err != nil || json.Unmarshal(raw, &got) != nil || got.Pending == nil || got.Pending.Token == "" ||
		got.Pending.URL != site.url(bkDL, path) {
		r.t.Fatalf("download %s: no ticket: err=%v result=%s", path, err, raw)
	}
	return got, took
}

// redeem pulls the file with a ticket through the real transfer path.
func (r *blockerRun) redeem(ctx context.Context, tab int, token, target string) (json.RawMessage, error) {
	r.t.Helper()
	dir := r.t.TempDir()
	create := func(path, name string) (*os.File, string, error) {
		if path != "" {
			return nil, "", errors.New("the test gives no path")
		}
		f, err := transfer.CreateIn(dir, name)
		if err != nil {
			return nil, "", err
		}
		return f, f.Name(), nil
	}
	guard := r.guard()
	guard[keyPending] = token
	raw, err := json.Marshal(map[string]any{keyTab: tab, keyURL: target, keyGuard: guard})
	if err != nil {
		r.t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return transfer.Download(cctx, r.b, raw, create)
}

func (r *blockerRun) requireBytes(res json.RawMessage, want []byte, what string) {
	r.t.Helper()
	var out struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		r.t.Fatalf("%s: %v: %s", what, err, res)
	}
	got, err := os.ReadFile(out.Path)
	if err != nil || !bytes.Equal(got, want) || out.Size != int64(len(want)) {
		r.t.Fatalf("%s: %s holds %d bytes (size %d, %v), want the %d served bytes", what, out.Path, len(got), out.Size, err, len(want))
	}
}

// downloads: the response is cancelled before the browser can save or ask,
// a single-use ticket pulls the right bytes, and a ticket from another tab,
// URL or time does not.
func (r *blockerRun) downloads(ctx context.Context) {
	r.t.Helper()
	defer r.closeAll(ctx)
	site := newBlockerSite(ctx, r.t)
	site.attachment("/file")
	site.attachment("/slow-file")
	file := site.url(bkDL, "/file")

	got, _ := r.openDownload(ctx, site, "/file")
	r.awaitCancel(ctx, site, "", file, 1)
	r.noDownloads("attachment cancelled")
	if n := site.count(http.MethodGet, bkDL, "/file"); n != 1 {
		r.t.Fatalf("before redeeming the file was requested %d times, want 1", n)
	}
	res, err := r.redeem(ctx, got.TabID, got.Pending.Token, got.Pending.URL)
	if err != nil {
		r.t.Fatalf("redeem: %v", err)
	}
	r.requireBytes(res, site.file, "redeem")
	if n := site.count(http.MethodGet, bkDL, "/file"); n != 2 {
		r.t.Fatalf("after redeeming the file was requested %d times, want 2 (cancelled and redeemed)", n)
	}
	if _, err := r.redeem(ctx, got.TabID, got.Pending.Token, got.Pending.URL); err == nil {
		r.leakf("a download ticket was redeemed twice")
	}
	if n := site.count(http.MethodGet, bkDL, "/file"); n != 2 {
		r.leakf("a spent ticket fetched again: %d requests", n)
	}

	// Wrong URL, wrong tab and an expired ticket are refused and fetch nothing.
	got, _ = r.openDownload(ctx, site, "/file")
	r.awaitCancel(ctx, site, "", file, 2)
	seen := site.count("", "", "")
	if _, err := r.redeem(ctx, got.TabID, got.Pending.Token, site.url(bkDL, "/file?other=1")); err == nil {
		r.leakf("a ticket redeemed a different URL")
	}
	if n := site.count("", "", ""); n != seen {
		r.leakf("a ticket for another URL still fetched: %+v", site.all())
	}
	got, _ = r.openDownload(ctx, site, "/file")
	r.awaitCancel(ctx, site, "", file, 3)
	// Keep the control page and its automatic favicon off the download server.
	other, _, _, err := r.open(ctx, okSite(ctx, r.t).url(bkPublic, "/ok"))
	if err != nil || other.TabID == got.TabID || other.TabID <= 0 {
		r.t.Fatalf("second tab %+v (err %v), first %+v", other, err, got)
	}
	seen = site.count("", "", "")
	if _, err := r.redeem(ctx, other.TabID, got.Pending.Token, got.Pending.URL); err == nil {
		r.leakf("a ticket redeemed from another tab")
	}
	if n := site.count("", "", ""); n != seen {
		r.leakf("a refused ticket still fetched: %d new request(s): %+v", n-seen, site.all())
	}
	got, _ = r.openDownload(ctx, site, "/file")
	r.awaitCancel(ctx, site, "", file, 4)
	seen = site.count("", "", "")
	select {
	case <-ctx.Done():
		r.t.Fatal(ctx.Err())
	case <-time.After(bkTicketLife):
	}
	if _, err := r.redeem(ctx, got.TabID, got.Pending.Token, got.Pending.URL); err == nil {
		r.leakf("an expired ticket was redeemed")
	}
	if n := site.count("", "", ""); n != seen {
		r.leakf("an expired ticket still fetched: %+v", site.all())
	}
	r.noDownloads("refused tickets")
	r.closeAll(ctx)

	// The same with the response held at the header stage: the cancel must
	// still win, and the hook must have been awaited.
	call(ctx, r.t, r.b, "blocker_hook", map[string]any{keyDelay: int(bkSlow / time.Millisecond), "prefix": "/slow"}, nil)
	got, took := r.openDownload(ctx, site, "/slow-file")
	if took < bkSlow {
		r.t.Fatalf("the delayed header hook was not awaited: the call took %v", took)
	}
	r.awaitCancel(ctx, site, "", site.url(bkDL, "/slow-file"), 1)
	r.noDownloads("delayed attachment")
	hooked := false
	for _, h := range r.log(ctx).Headers {
		hooked = hooked || strings.HasSuffix(h.URL, "/slow-file")
	}
	if !hooked {
		r.t.Fatal("beforeHeaders never saw /slow-file")
	}
	res, err = r.redeem(ctx, got.TabID, got.Pending.Token, got.Pending.URL)
	if err != nil {
		r.t.Fatalf("delayed redeem: %v", err)
	}
	r.requireBytes(res, site.file, "delayed redeem")
	call(ctx, r.t, r.b, "blocker_hook", map[string]any{keyDelay: 0}, nil)
	r.closeAll(ctx)

	// A denied host never even gets its attachment requested.
	denied := newBlockerSite(ctx, r.t)
	denied.attachment("/file")
	target := denied.url(bkDLPriv, "/file")
	r.attempt(ctx, target)
	r.awaitCancel(ctx, denied, bkDLPriv, target, 1)
	r.noDownloads("denied download")
}

// postDownload: an attachment that answers a POST is stopped, never
// replayed, never ticketed and never handed to the browser. The form is
// submitted by the CI driver from the already open page, and the real
// attachDownload runs once the extension has seen the response, so the
// answer cannot come before /export settled.
func (r *blockerRun) postDownload(ctx context.Context) {
	r.t.Helper()
	defer r.closeAll(ctx)
	site := newBlockerSite(ctx, r.t)
	site.page("/post-page", "post", `<form method="post" action="/export"><input name="note" value="`+bkMarker+`"></form>`)
	site.route("/export", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="export.bin"`)
		_, _ = w.Write(site.file)
	})
	tab, _, _, err := r.open(ctx, site.url(bkDL, "/post-page"))
	if err != nil || tab.Title != "post" {
		r.t.Fatalf("POST page: err=%v tab=%+v", err, tab)
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := r.b.Call(cctx, "blocker_post", map[string]any{keyTab: tab.TabID})
	var failure *broker.Error
	if !errors.As(err, &failure) || !strings.Contains(failure.Message, "replay") || strings.Contains(string(raw), keyPending) {
		r.t.Fatalf("POST attachment: want a refusal that names the replay, got err=%v result=%s", err, raw)
	}
	r.awaitCancel(ctx, site, "", site.url(bkDL, "/export"), 1)
	if n := site.count(http.MethodPost, bkDL, "/export"); n != 1 {
		r.leakf("the POST attachment was sent %d times, want exactly one", n)
	}
	if n := site.count(http.MethodGet, bkDL, "/export"); n != 0 {
		r.leakf("the POST attachment was replayed as %d GET(s)", n)
	}
	if got := site.bodies(bkMarker); len(got) != 1 {
		r.leakf("the POST body reached the server %d times: %+v", len(got), got)
	}
	r.noDownloads("POST attachment")
}
