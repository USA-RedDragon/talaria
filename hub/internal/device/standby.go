package device

import (
	"context"
	"net/http"
	"time"

	"github.com/USA-RedDragon/talaria/assertion"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const standbyReady = `{"type":"standby_ready"}`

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

func (s *Server) takeStandby(ctx context.Context, d hub.Device, changed <-chan struct{}) execHop {
	s.mu.Lock()
	offer := s.standbys[standbyFor(d, changed)]
	s.mu.Unlock()
	if offer != nil {
		select {
		case hop := <-offer:
			if hop.up != nil {
				if hop.alive(ctx) {
					return hop
				}
				_ = hop.up.CloseNow()
			}
		case <-ctx.Done():
		case <-changed:
		case <-s.stopped:
		}
	}
	return execHop{}
}

func readStandby(ctx context.Context, up *websocket.Conn, changed <-chan struct{}) execHop {
	up.SetReadLimit(maxMessage)
	first := make(chan execFrame, 1)
	go func() {
		typ, data, err := up.Read(context.WithoutCancel(ctx))
		first <- execFrame{typ: typ, data: data, err: err}
	}()
	return execHop{up: up, changed: changed, first: first}
}

func (h execHop) alive(ctx context.Context) bool {
	pctx, cancel := context.WithTimeout(ctx, execDirectTimeout)
	defer cancel()
	return h.up.Ping(pctx) == nil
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
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.standbys, key)
		close(offer)
		s.mu.Unlock()
	}()
	for {
		started := time.Now()
		s.log.Info("exec preconnect start", "backend", key.backend, "device", key.name)
		up, renew := l.openStandby(target, addr, changed)
		if up == nil {
			return
		}
		s.log.Info("exec standby open", "backend", key.backend, "device", key.name, "took", time.Since(started).Round(time.Millisecond))
		hop := readStandby(l.ctx, up, changed)
		go l.signalStandby()
		if l.reserve(hop, offer, renew) {
			return
		}
		_ = up.CloseNow()
		current, generation := s.execRoute(l.dev.BackendID, target)
		if l.ctx.Err() != nil || generation != changed || current != addr || s.isClosed() {
			return
		}
	}
}

func (l *leg) reserve(hop execHop, offer chan<- execHop, renew bool) bool {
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
			if !renew || !hop.refresh(context.WithoutCancel(l.ctx)) {
				return false
			}
			if done != nil {
				go l.signalStandby()
			}
		}
	}
}

func (h execHop) refresh(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, execAttemptTimeout)
	defer cancel()
	return h.up.Write(ctx, websocket.MessageText, []byte(`{"type":"standby_renew"}`)) == nil && h.alive(ctx)
}

func (l *leg) openStandby(target, addr string, changed <-chan struct{}) (*websocket.Conn, bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(l.ctx), execAttemptTimeout)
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
			if wsjson.Read(ctx, up, &reply) == nil && reply.Type == "standby" {
				return up, reply.Renew
			}
			_ = up.CloseNow()
			return nil, false
		}
		if !retryExec(resp, err) || !l.s.waitExecRetry(ctx, changed) {
			return nil, false
		}
		select {
		case <-changed:
			return nil, false
		default:
		}
	}
}

func (l *leg) signalStandby() {
	if err := l.up.Write(l.ctx, websocket.MessageText, []byte(standbyReady)); err != nil && l.ctx.Err() == nil {
		l.s.log.Warn("exec standby acknowledgement failed", "backend", l.dev.BackendID, "device", l.dev.Name)
	}
}
