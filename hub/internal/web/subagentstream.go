package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// Kinds of the events of a subagent's stream.
const (
	kindSubagentStep  = "subagent.step"
	kindSubagentState = "subagent.state"
	kindSubagentReset = "subagent.reset"
)

// How often a subagent's stream reads its steps when the chat's stream said
// nothing about it: while it runs, and once it ended.
const (
	subagentStreamRunning = 3 * time.Second
	subagentStreamEnded   = 30 * time.Second
)

// subagentState is the state event of a subagent's stream.
type subagentState struct {
	Running bool `json:"running"`
	Live    bool `json:"live"`
	Details bool `json:"details"`
}

// handleSubagentStream is the event stream of one subagent, as the chat has
// its own: each step (subagent.step, with its seq), the subagent's state
// when it changes (subagent.state), and subagent.reset when the hub read the
// transcript again from its start. Event IDs are "<epoch>.<seq>", so a
// reconnect goes on after the last step it got. It reads the steps when the
// chat's stream reports on the subagent, and every few seconds besides.
func (s *Server) handleSubagentStream(w http.ResponseWriter, r *http.Request) {
	a, ok := s.svc.(hub.SubagentTranscripts)
	if !ok {
		errorJSON(w, http.StatusNotFound, "this hub does not keep subagent steps")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	since := r.Header.Get("Last-Event-ID")
	if since == "" {
		since = r.URL.Query().Get("since")
	}
	epoch, after := parseStepID(since)
	user, backend, session, sub := userFrom(r), r.PathValue("backend"), r.PathValue("session"), r.PathValue("subagent")
	first, err := a.SubagentEvents(r.Context(), user, backend, session, sub, after)
	if err != nil {
		s.activityFail(w, err)
		return
	}
	var wake <-chan struct{}
	if ws, ok := s.svc.(hub.SubagentStreams); ok {
		ch, stop, err := ws.WatchSubagent(r.Context(), user, backend, session, sub)
		if err == nil {
			defer stop()
			wake = ch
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
	w.WriteHeader(http.StatusOK)
	defer out.Close()
	if _, err := fmt.Fprint(out, "retry: 2000\n\n"); err != nil {
		return
	}
	st := &subagentStream{w: out, epoch: epoch, after: after, known: epoch != 0 || after != 0}
	if !st.take(first) {
		return
	}
	out.Flush()
	keep := time.NewTicker(s.keepAlive)
	defer keep.Stop()
	for {
		wait := subagentStreamEnded
		if st.state.Running {
			wait = subagentStreamRunning
		}
		poll := time.NewTimer(wait)
		select {
		case <-r.Context().Done():
			poll.Stop()
			return
		case <-s.draining:
			poll.Stop()
			_, _ = fmt.Fprintf(out, "retry: %d\ndata: {\"kind\":%q}\n\n", reconnectRetry.Milliseconds(), kindReconnect)
			out.Flush()
			return
		case <-keep.C:
			poll.Stop()
			if _, err := fmt.Fprint(out, ": keepalive\n\n"); err != nil {
				return
			}
			out.Flush()
			continue
		case <-wake:
			poll.Stop()
		case <-poll.C:
		}
		for {
			got, err := a.SubagentEvents(r.Context(), user, backend, session, sub, st.after)
			if err != nil {
				if errors.Is(err, hub.ErrForbidden) || errors.Is(err, hub.ErrUnknownBackend) {
					return
				}
				break
			}
			if !st.take(got) {
				return
			}
			if !got.More {
				break
			}
		}
		out.Flush()
	}
}

// subagentStream is where one subagent's stream is.
type subagentStream struct {
	w      io.Writer
	epoch  int64
	after  int64
	known  bool
	state  subagentState
	stated bool
}

// take writes a page of steps and the state, and reports whether the
// stream may go on. A page of a new epoch starts the steps over.
func (st *subagentStream) take(p hub.SubagentEvents) bool {
	if st.known && p.Epoch != st.epoch {
		if !st.send("", kindSubagentReset, map[string]int64{"epoch": p.Epoch}) {
			return false
		}
		st.after = 0
		st.stated = false
	}
	st.known, st.epoch = true, p.Epoch
	for _, e := range p.Events {
		if e.Seq <= st.after {
			continue
		}
		if !st.send(strconv.FormatInt(st.epoch, 10)+"."+strconv.FormatInt(e.Seq, 10), kindSubagentStep, e) {
			return false
		}
		st.after = e.Seq
	}
	now := subagentState{Running: p.Running, Live: p.Live, Details: p.Details}
	if !st.stated || now != st.state {
		st.state, st.stated = now, true
		return st.send("", kindSubagentState, now)
	}
	return true
}

func (st *subagentStream) send(id, kind string, data any) bool {
	b, err := json.Marshal(map[string]any{"kind": kind, "data": data})
	if err != nil {
		return true
	}
	if id != "" {
		if _, err := fmt.Fprintf(st.w, "id: %s\n", id); err != nil {
			return false
		}
	}
	_, err = fmt.Fprintf(st.w, "data: %s\n\n", b)
	return err == nil
}

// parseStepID reads "<epoch>.<seq>"; anything else starts from the start.
func parseStepID(id string) (int64, int64) {
	e, s, ok := strings.Cut(id, ".")
	if !ok {
		return 0, 0
	}
	epoch, err1 := strconv.ParseInt(e, 10, 64)
	seq, err2 := strconv.ParseInt(s, 10, 64)
	if err1 != nil || err2 != nil || epoch < 0 || seq < 0 {
		return 0, 0
	}
	return epoch, seq
}

// handleSubagentToolOutput gives the whole result of one tool call of a
// subagent, whose step carries it cut.
func (s *Server) handleSubagentToolOutput(w http.ResponseWriter, r *http.Request) {
	t, ok := s.svc.(hub.SubagentToolOutputs)
	if !ok {
		errorJSON(w, http.StatusNotFound, hub.ErrNoToolOutput.Error())
		return
	}
	call := r.URL.Query().Get("call")
	if call == "" {
		errorJSON(w, http.StatusBadRequest, "name a tool call")
		return
	}
	out, err := t.SubagentToolOutput(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session"), r.PathValue("subagent"), call)
	switch {
	case errors.Is(err, hub.ErrNoToolOutput):
		errorJSON(w, http.StatusNotFound, hub.ErrNoToolOutput.Error())
		return
	case err != nil:
		s.activityFail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, max-age=300")
	_, _ = w.Write(out) //nolint:gosec // JSON the hub made from the gateway's row, served as application/json
}
