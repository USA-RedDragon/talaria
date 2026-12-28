package device

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/USA-RedDragon/talaria/assertion"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	standbyReady = `{"type":"standby_ready"}`
	superseded   = "superseded"
)

type execHop struct {
	up      *websocket.Conn
	changed <-chan struct{}
	first   <-chan execFrame
}

type execFrame struct {
	typ  websocket.MessageType
	data []byte
	err  error
}

type standbyKey struct {
	backend, user, id, name string
	service                 bool
	created                 time.Time
	changed                 <-chan struct{}
}

func standbyFor(d hub.Device, changed <-chan struct{}) standbyKey {
	return standbyKey{backend: d.BackendID, user: d.User, id: d.ID, name: d.Name, service: d.Service, created: d.CreatedAt, changed: changed}
}

func (s *Server) standbyFailure(d hub.Device, stage, reason string, started time.Time) {
	s.log.Info("exec standby failed", "backend", d.BackendID, "device", d.Name, "stage", stage, "reason", reason, "took", time.Since(started).Round(time.Millisecond))
}

func (s *Server) takeStandby(ctx context.Context, d hub.Device, changed <-chan struct{}, expected bool) execHop {
	s.mu.Lock()
	offer := s.standbys[standbyFor(d, changed)]
	s.mu.Unlock()
	return s.claimStandby(ctx, d, changed, offer, expected)
}

func (s *Server) waitStandby(ctx context.Context, d hub.Device) execHop {
	wait, cancel := context.WithTimeout(ctx, execAttemptTimeout)
	defer cancel()
	started := time.Now()
	for wait.Err() == nil {
		_, changed := s.opts.ExecSuccessor(d.BackendID)
		s.mu.Lock()
		offer := s.standbys[standbyFor(d, changed)]
		if offer != nil {
			s.mu.Unlock()
			hop := s.claimStandby(ctx, d, changed, offer, true)
			if hop.up != nil {
				return hop
			}
			select {
			case <-changed:
				continue
			default:
				return execHop{}
			}
		}
		if s.standbyAdded == nil {
			s.standbyAdded = make(chan struct{})
		}
		added := s.standbyAdded
		s.mu.Unlock()
		select {
		case <-added:
		case <-changed:
		case <-wait.Done():
		case <-s.stopped:
			s.standbyFailure(d, "promote", "hub stopped", started)
			return execHop{}
		}
	}
	s.standbyFailure(d, "promote", "no offer", started)
	return execHop{}
}

func (s *Server) claimStandby(ctx context.Context, d hub.Device, changed <-chan struct{}, offer <-chan execHop, expected bool) execHop {
	started := time.Now()
	if offer == nil {
		if expected {
			s.standbyFailure(d, "promote", "no offer", started)
		}
		return execHop{}
	}
	var reason string
	select {
	case hop, ok := <-offer:
		if !ok {
			reason = "offer withdrawn"
			break
		}
		reason = hop.probe(ctx, execDirectTimeout)
		if reason == "" {
			select {
			case <-changed:
				reason = superseded
			default:
				return hop
			}
		}
		_ = hop.up.CloseNow()
	case <-ctx.Done():
		reason = "offer wait canceled"
	case <-changed:
		reason = superseded
	case <-s.stopped:
		reason = "hub stopped"
	}
	s.standbyFailure(d, "promote", reason, started)
	return execHop{}
}

func readStandby(ctx context.Context, up *websocket.Conn, changed <-chan struct{}) execHop {
	up.SetReadLimit(maxMessage)
	first := make(chan execFrame, 1)
	go func() {
		typ, data, err := up.Read(context.WithoutCancel(ctx))
		if err != nil {
			_ = up.CloseNow()
		}
		first <- execFrame{typ: typ, data: data, err: err}
	}()
	return execHop{up: up, changed: changed, first: first}
}

func (h execHop) probe(ctx context.Context, timeout time.Duration) string {
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := h.up.Ping(pctx); err != nil {
		if errors.Is(pctx.Err(), context.DeadlineExceeded) {
			return "pong timeout"
		}
		if ctx.Err() != nil {
			return "probe canceled"
		}
		return "probe transport"
	}
	return ""
}

func (l *leg) watchExec() {
	changed := l.exec.changed
	target := gateway.WebSocketURL(l.s.backends[l.dev.BackendID].cfg.URL) + protocol.PluginExecPath
	for {
		select {
		case <-l.ctx.Done():
			return
		case <-l.s.stopped:
			return
		case <-changed:
		}
		var addr string
		addr, changed = l.s.execRoute(l.dev.BackendID, target)
		if addr != "" {
			l.offerStandby(target, addr, changed)
		}
	}
}

func (l *leg) offerStandby(target, addr string, changed <-chan struct{}) {
	s := l.s
	key := standbyFor(l.dev, changed)
	offer := make(chan execHop)
	s.mu.Lock()
	if s.closed || s.standbys[key] != nil {
		s.mu.Unlock()
		return
	}
	s.standbys[key] = offer
	if s.standbyAdded != nil {
		close(s.standbyAdded)
		s.standbyAdded = nil
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.standbys, key)
		close(offer)
		s.mu.Unlock()
	}()
	budget := execAttemptTimeout
	for {
		started := time.Now()
		s.log.Info("exec preconnect start", "backend", key.backend, "device", key.name)
		up, renew, reason := l.openStandby(target, addr, changed, budget)
		if up == nil {
			s.standbyFailure(l.dev, "open", reason, started)
			return
		}
		s.log.Info("exec standby open", "backend", key.backend, "device", key.name, "took", time.Since(started).Round(time.Millisecond))
		hop := readStandby(l.ctx, up, changed)
		carrier := l.upstream()
		go l.signalStandby(carrier)
		if l.reserve(hop, offer, renew, carrier) {
			return
		}
		_ = up.CloseNow()
		budget = execWaitBudget / 2
		current, generation := s.execRoute(l.dev.BackendID, target)
		if l.ctx.Err() != nil || generation != changed || current != addr || s.isClosed() {
			return
		}
	}
}

func (l *leg) reserve(hop execHop, offer chan<- execHop, renew bool, carrier *websocket.Conn) bool {
	interval := execWaitBudget
	if renew {
		interval = min(l.s.opts.PingInterval, execWaitBudget/2)
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	done := l.done
	var expired <-chan time.Time
	for {
		select {
		case offer <- hop:
			return true
		case <-hop.changed:
			return false
		case <-l.s.stopped:
			return false
		case <-done:
			done = nil
			expired = time.After(execWaitBudget)
		case <-expired:
			return false
		case <-tick.C:
			if !renew {
				return false
			}
			started := time.Now()
			if reason := hop.refresh(context.WithoutCancel(l.ctx), min(l.s.opts.PingTimeout, execWaitBudget/2)); reason != "" {
				l.s.standbyFailure(l.dev, "renew", reason, started)
				return false
			}
			if done != nil {
				go l.signalStandby(carrier)
			}
		}
	}
}

func (h execHop) refresh(ctx context.Context, timeout time.Duration) string {
	wctx, cancel := context.WithTimeout(ctx, execAttemptTimeout)
	defer cancel()
	if err := h.up.Write(wctx, websocket.MessageText, []byte(`{"type":"standby_renew"}`)); err != nil {
		return "renew write"
	}
	return h.probe(ctx, timeout)
}

func (l *leg) openStandby(target, addr string, changed <-chan struct{}, budget time.Duration) (*websocket.Conn, bool, string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(l.ctx), budget)
	defer cancel()
	client := execClientAt(addr)
	for {
		h := http.Header{"X-Talaria-Standby": {"1"}}
		up, resp, err := l.s.dialLeg(ctx, execDirectTimeout, l.dev, assertion.LegExec, protocol.PluginExecPath, target, client, h)
		if err == nil {
			var reply struct {
				protocol.Envelope
				Renew bool `json:"renew"`
			}
			rctx, stop := context.WithTimeout(ctx, execAttemptTimeout)
			err = wsjson.Read(rctx, up, &reply)
			stop()
			if err == nil && reply.Type == "standby" {
				return up, reply.Renew, ""
			}
			_ = up.CloseNow()
			if !errors.Is(err, context.DeadlineExceeded) {
				return nil, false, "invalid standby reply"
			}
		} else if !retryExec(resp, err) {
			return nil, false, "dial refused"
		}
		if !l.s.waitExecRetry(ctx, changed) {
			return nil, false, "retry stopped"
		}
		current, generation := l.s.execRoute(l.dev.BackendID, target)
		if generation != changed || current != addr {
			return nil, false, superseded
		}
	}
}

func (l *leg) signalStandby(carrier *websocket.Conn) {
	started := time.Now()
	if err := carrier.Write(l.ctx, websocket.MessageText, []byte(standbyReady)); err != nil && l.ctx.Err() == nil {
		l.s.standbyFailure(l.dev, "ack", "carrier write", started)
	}
}
