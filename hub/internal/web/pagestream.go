package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// The page stream is the one connection an open page keeps to the hub. Every
// piece of state the page shows reaches it as a push on this stream: the
// release (hello), the chat list with its places, the scheduled jobs, the
// leftovers, the memory notes, the computers and devices, the Claude accounts,
// and, for the chat in view, its activity, its place and the account its next
// turn runs on. The page asks for each once at load and when the user opens a
// panel, and never on a timer. A page that moves to another chat opens the
// stream again with the new view, so nothing about the view is kept in a
// replica's memory.
//
// The stream is also the page's presence: while it is open with a chat in
// view, the hub marks the user present in that chat, and clears it when the
// stream ends. Nothing is posted for presence or for a page hidden and shown.

// Kinds of the page stream.
const (
	kindHello       = "hello"
	kindClaudeAccts = "claude.accounts"
	kindClaudePool  = "claude.pool"
	kindPlace       = "place"
)

// feedSafety is how often a feed is read again with no word of a change: a
// server-side safety net for a change nobody announced. presenceEvery is how
// often the hub marks a page's chat present while its stream is open.
var (
	feedSafety    = 10 * time.Minute
	feedRunning   = 5 * time.Second
	presenceEvery = 45 * time.Second
)

// feedSettle gathers the changes of a burst into one read.
const feedSettle = 150 * time.Millisecond

// feed is one list the stream pushes: kind is the event kind, get reads it as
// the page's GET of it would answer, and busy says the data is changing, so it
// is read again sooner.
type feed struct {
	kind string
	get  func(s *Server, ctx context.Context, user string) ([]byte, bool)
	busy func(data []byte) bool
}

// feeds are the lists a page can ask for by name (?feeds=a,b).
var feeds = map[string]feed{
	"scheduled": {kind: "scheduled", get: getFeed(func(s *Server) http.HandlerFunc { return s.handleJobs }, "/api/scheduled"),
		busy: func(d []byte) bool { return bytes.Contains(d, []byte(`"state":"run"`)) }},
	"scheduled.chats": {kind: "scheduled.chats", get: getFeed(func(s *Server) http.HandlerFunc { return s.handleRunChats }, "/api/scheduled/chats")},
	"leftovers":       {kind: "leftovers", get: getFeed(func(s *Server) http.HandlerFunc { return s.handleAllLeftovers }, "/api/leftovers")},
	"memory":          {kind: "memory", get: getFeed(func(s *Server) http.HandlerFunc { return s.handleMemoryBackends }, "/api/memory")},
	"computers":       {kind: "computers", get: getFeed(func(s *Server) http.HandlerFunc { return s.handleComputers }, "/api/computers")},
	"devices":         {kind: "devices", get: getFeed(func(s *Server) http.HandlerFunc { return s.handleDevices }, "/api/devices")},
	"claude":          {kind: kindClaudeAccts, get: (*Server).claudeAccountsFeed},
}

func getFeed(h func(s *Server) http.HandlerFunc, target string) func(*Server, context.Context, string) ([]byte, bool) {
	return func(s *Server, ctx context.Context, user string) ([]byte, bool) {
		return s.internalGet(ctx, user, h(s), target, nil)
	}
}

// bufWriter is the response of a read the hub makes for itself.
type bufWriter struct {
	h    http.Header
	code int
	buf  bytes.Buffer
}

func (b *bufWriter) Header() http.Header         { return b.h }
func (b *bufWriter) Write(p []byte) (int, error) { return b.buf.Write(p) }
func (b *bufWriter) WriteHeader(c int)           { b.code = c }

// internalGet is what GET target answers user, without the request: the body
// when it was a 200.
func (s *Server) internalGet(ctx context.Context, user string, h http.HandlerFunc, target string, path map[string]string) ([]byte, bool) {
	req, err := http.NewRequestWithContext(context.WithValue(ctx, userKey{}, user), http.MethodGet, target, nil)
	if err != nil {
		return nil, false
	}
	for k, v := range path {
		req.SetPathValue(k, v)
	}
	w := &bufWriter{h: http.Header{}, code: http.StatusOK}
	h(w, req)
	if w.code != http.StatusOK {
		return nil, false
	}
	return bytes.TrimSpace(w.buf.Bytes()), true
}

// claudeAccountsFeed is every backend's Claude accounts with their usage, by
// backend ID (null for a backend with no plugin).
func (s *Server) claudeAccountsFeed(ctx context.Context, user string) ([]byte, bool) {
	if s.claude == nil {
		return nil, false
	}
	bs, err := s.svc.Backends(ctx, user)
	if err != nil {
		return nil, false
	}
	out := map[string]json.RawMessage{}
	for _, b := range bs {
		body, ok := s.internalGet(ctx, user, s.handleClaudeAccounts, "/api/claude/"+url.PathEscape(b.ID)+"/accounts?usage=1", map[string]string{"backend": b.ID})
		if ok {
			out[b.ID] = body
		} else {
			out[b.ID] = json.RawMessage("null")
		}
	}
	data, err := json.Marshal(out)
	return data, err == nil
}

// feedProducer pushes a feed each time it changed: at once, after a word from
// the user's own changes (a poke), and every feedSafety, or sooner while busy.
func (s *Server) feedProducer(user string, kind string, get func(context.Context) ([]byte, bool), busy func([]byte) bool, wrap func([]byte) []byte) func(ctx context.Context, pub func(pushMsg)) {
	return func(ctx context.Context, pub func(pushMsg)) {
		poked, unpoke := s.feedPokes.add(user)
		defer unpoke()
		var last [32]byte
		for {
			every := feedSafety
			if data, ok := get(ctx); ok {
				if sum := sha256.Sum256(data); sum != last {
					last = sum
					if wrap != nil {
						data = wrap(data)
					}
					pub(pushMsg{Kind: kind, Data: data})
				}
				if busy != nil && busy(data) {
					every = feedRunning
				}
			}
			t := time.NewTimer(every)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-poked:
			case <-t.C:
			}
			t.Stop()
			select {
			case <-ctx.Done():
				return
			case <-time.After(feedSettle):
			}
		}
	}
}

// pageView is the chat a page shows, as the page stream's URL names it.
type pageView struct{ backend, session, model string }

// handlePageStream serves the page stream (see the top of this file).
func (s *Server) handlePageStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	user, q := userFrom(r), r.URL.Query()
	var view pageView
	if b, sid, ok := strings.Cut(q.Get("view"), "/"); ok && b != "" && sid != "" && len(sid) <= 200 {
		if a, ok := s.svc.(interface {
			Allowed(ctx context.Context, user, backendID string) error
		}); !ok || a.Allowed(r.Context(), user, b) == nil {
			view = pageView{backend: b, session: sid, model: q.Get("model")}
		}
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	h.Add("Vary", "Accept-Encoding")
	out := newStreamWriter(w, flusher, r.Header.Get("Accept-Encoding"))
	defer out.Close()
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(out, "retry: 2000\n\n")
	hello, _ := json.Marshal(map[string]string{"version": s.version, "instance": s.instance})
	_ = writePush(out, pushMsg{Kind: kindHello, Data: hello})
	out.Flush()

	sub := newPushSub()
	//nolint:contextcheck // the producers are shared by the user's streams and outlive this one
	for _, leave := range s.joinPageTopics(user, q.Get("feeds"), view, sub) {
		defer leave()
	}
	present := s.markPresent(r.Context(), user, view)
	defer present.stop()
	tick := time.NewTicker(s.keepAlive)
	defer tick.Stop()
	beat := time.NewTicker(presenceEvery)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-sub.ready:
			for _, m := range sub.take() {
				if writePush(out, m) != nil {
					return
				}
			}
			out.Flush()
		case <-s.draining:
			_, _ = fmt.Fprintf(out, "retry: %d\ndata: {\"kind\":%q}\n\n", reconnectRetry.Milliseconds(), kindReconnect)
			out.Flush()
			return
		case <-beat.C:
			present.beat()
		case <-tick.C:
			if _, err := fmt.Fprint(out, ": keepalive\n\n"); err != nil {
				return
			}
			out.Flush()
		}
	}
}

// joinPageTopics puts a page's stream on the topics it asked for and returns
// the funcs that leave them.
func (s *Server) joinPageTopics(user, names string, view pageView, sub *pushSub) []func() {
	leaves := []func(){s.push.join(listTopic(user), sub, s.listProducer(user))}
	for _, name := range strings.Split(names, ",") {
		f, ok := feeds[strings.TrimSpace(name)]
		if !ok {
			continue
		}
		get := func(ctx context.Context) ([]byte, bool) { return f.get(s, ctx, user) }
		leaves = append(leaves, s.push.join("feed\x00"+user+"\x00"+f.kind, sub, s.feedProducer(user, f.kind, get, f.busy, nil)))
	}
	if view.backend == "" {
		return leaves
	}
	vb, vs := view.backend, view.session
	if a, ok := s.svc.(hub.Activity); ok {
		if w, ok := s.svc.(activityWatcher); ok {
			key := "act\x00" + user + "\x00" + vb + "\x00" + vs
			leaves = append(leaves, s.push.join(key, sub, s.activityProducer(a, w, user, vb, vs)))
		}
	}
	if s.computers != nil {
		get := func(ctx context.Context) ([]byte, bool) {
			return s.internalGet(ctx, user, s.handlePlace, "/api/sessions/"+url.PathEscape(vb)+"/"+url.PathEscape(vs)+"/place", map[string]string{"backend": vb, "session": vs})
		}
		wrap := func(d []byte) []byte { return viewEnvelope(vb, vs, "", "place", d) }
		leaves = append(leaves, s.push.join("place\x00"+user+"\x00"+vb+"\x00"+vs, sub, s.feedProducer(user, kindPlace, get, nil, wrap)))
	}
	if s.claude != nil && view.model != "" {
		get := func(ctx context.Context) ([]byte, bool) {
			return s.internalGet(ctx, user, s.handleClaudePool, "/api/claude/"+url.PathEscape(vb)+"/pool?session="+url.QueryEscape(vs)+"&model="+url.QueryEscape(view.model),
				map[string]string{"backend": vb})
		}
		m := view.model
		wrap := func(d []byte) []byte { return viewEnvelope(vb, vs, m, "pool", d) }
		leaves = append(leaves, s.push.join("pool\x00"+user+"\x00"+vb+"\x00"+vs+"\x00"+m, sub, s.feedProducer(user, kindClaudePool, get, nil, wrap)))
	}
	return leaves
}

// viewEnvelope names the chat a per-chat push is about, so a page that has
// moved on drops it.
func viewEnvelope(backend, session, model, field string, data []byte) []byte {
	b, _ := json.Marshal(map[string]any{"backend": backend, "session": session, "model": model, field: json.RawMessage(data)})
	return b
}

// presence marks the user present in the chat a page's stream shows.
type presence struct {
	s    *Server
	ctx  context.Context //nolint:containedctx // the stream's own context
	user string
	view pageView
	once sync.Once
}

func (s *Server) markPresent(ctx context.Context, user string, view pageView) *presence {
	p := &presence{s: s, ctx: ctx, user: user, view: view}
	p.beat()
	return p
}

func (p *presence) beat() {
	if p.view.backend == "" || p.s.notices == nil {
		return
	}
	if err := p.s.notices.SetPresence(p.ctx, p.user, p.view.backend, p.view.session, true); err != nil {
		p.s.log.Debug("presence", "err", err)
	}
}

func (p *presence) stop() {
	if p.view.backend == "" || p.s.notices == nil {
		return
	}
	p.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), 5*time.Second)
		defer cancel()
		_ = p.s.notices.SetPresence(ctx, p.user, p.view.backend, p.view.session, false)
	})
}
