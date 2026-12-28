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
		case up := <-offer:
			if up != nil {
				return probeStandby(ctx, up, changed)
			}
		case <-ctx.Done():
		case <-changed:
		case <-s.stopped:
		}
	}
	return execHop{}
}

func probeStandby(ctx context.Context, up *websocket.Conn, changed <-chan struct{}) execHop {
	up.SetReadLimit(maxMessage)
	first := make(chan execFrame, 1)
	go func() {
		typ, data, err := up.Read(context.WithoutCancel(ctx))
		first <- execFrame{typ: typ, data: data, err: err}
	}()
	pctx, cancel := context.WithTimeout(ctx, execDirectTimeout)
	defer cancel()
	if up.Ping(pctx) != nil {
		_ = up.CloseNow()
		return execHop{}
	}
	return execHop{up: up, changed: changed, first: first}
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
	offer := make(chan *websocket.Conn)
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
		up := l.openStandby(target, addr, changed)
		if up == nil {
			return
		}
		s.log.Info("exec standby open", "backend", key.backend, "device", key.name, "took", time.Since(started).Round(time.Millisecond))
		go l.signalStandby()
		select {
		case offer <- up:
			return
		case <-changed:
		case <-s.stopped:
		case <-time.After(execWaitBudget):
			current, generation := s.execRoute(l.dev.BackendID, target)
			if l.ctx.Err() == nil && generation == changed && current == addr {
				_ = up.CloseNow()
				continue
			}
		}
		_ = up.CloseNow()
		return
	}
}

func (l *leg) openStandby(target, addr string, changed <-chan struct{}) *websocket.Conn {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(l.ctx), execAttemptTimeout)
	defer cancel()
	client := execClientAt(addr)
	for {
		h := http.Header{"X-Talaria-Standby": {"1"}}
		up, resp, err := l.s.dialLeg(ctx, execDirectTimeout, l.dev, assertion.LegExec, protocol.PluginExecPath, target, client, h)
		if err == nil {
			var reply protocol.Envelope
			if wsjson.Read(ctx, up, &reply) == nil && reply.Type == "standby" {
				return up
			}
			_ = up.CloseNow()
			return nil
		}
		if !retryExec(resp, err) || !l.s.waitExecRetry(ctx, changed) {
			return nil
		}
		select {
		case <-changed:
			return nil
		default:
		}
	}
}

func (l *leg) signalStandby() {
	_ = l.up.Write(l.ctx, websocket.MessageText, []byte(standbyReady))
}
