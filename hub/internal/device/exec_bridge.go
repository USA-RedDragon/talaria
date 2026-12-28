package device

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"time"

	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type execBoundary struct {
	id      string
	changed <-chan struct{}
	ready   chan string
}

func (l *leg) upstream() *websocket.Conn {
	l.routeMu.Lock()
	defer l.routeMu.Unlock()
	return l.up
}

func (l *leg) fromDevice() {
	first := true
	for {
		typ, data, err := l.down.Read(l.ctx)
		if err != nil {
			l.ended(err, true)
			return
		}
		if typ == websocket.MessageText && string(data) == standbyReady || l.takeDisk(typ, data) {
			continue
		}
		l.routeMu.Lock()
		up, boundary := l.up, l.pending
		l.routeMu.Unlock()
		if first || boundary != nil {
			var h protocol.Hello
			hello := typ == websocket.MessageText && json.Unmarshal(data, &h) == nil && h.Type == protocol.TypeHello
			if boundary != nil {
				if !hello || h.HandoffID != boundary.id {
					continue
				}
				select {
				case <-boundary.changed:
					return
				default:
				}
			}
			l.routeMu.Lock()
			l.canHandoff = hello && max(h.Version, h.MaxVersion) >= protocol.ResumeVersion && slices.Contains(h.Capabilities, protocol.CapabilityExecHandoff)
			l.routeMu.Unlock()
		}
		if err := up.Write(l.ctx, typ, data); err != nil {
			if boundary != nil {
				boundary.ready <- "hello write"
				return
			}
			if first || !errors.Is(err, net.ErrClosed) {
				l.ended(err, false)
				return
			}
			continue
		}
		if boundary != nil {
			l.routeMu.Lock()
			l.pending = nil
			l.routeMu.Unlock()
			boundary.ready <- ""
		}
		if first {
			first = false
			if l.exec.changed != nil {
				go l.watchExec()
			}
			l.recordHello(typ, data)
		}
	}
}

func (h *execHop) read(ctx context.Context) (websocket.MessageType, []byte, error) {
	if h.first != nil {
		frame := <-h.first
		h.first = nil
		return frame.typ, frame.data, frame.err
	}
	return h.up.Read(ctx)
}

func (l *leg) fromBackend(token string) {
	hop := l.exec
	for {
		typ, data, err := hop.read(l.ctx)
		if err != nil {
			if code, reason, ok := closeOf(err); ok && code == websocket.StatusGoingAway && reason == "gateway handoff" {
				if next := l.promote(token); next.up != nil {
					hop = next
					continue
				}
			}
			l.ended(err, false)
			return
		}
		if err := l.down.Write(l.ctx, typ, data); err != nil {
			l.ended(err, true)
			return
		}
	}
}

func (l *leg) checkPromotion() string {
	l.routeMu.Lock()
	supported, closing := l.canHandoff, l.closing
	l.routeMu.Unlock()
	switch {
	case closing:
		return "leg closed"
	case !supported:
		return "device lacks exec_handoff"
	case l.s.opts.ExecSuccessor == nil:
		return "no successor source"
	}
	return ""
}

func (l *leg) checkPromotionIdentity(ctx context.Context, token string) string {
	d, ok := l.s.serviceDevice(token)
	if !l.dev.Service {
		var err error
		d, ok, err = l.s.store.DeviceByToken(ctx, token)
		if err != nil {
			return "token lookup"
		}
		if ok && l.s.allowed(ctx, d) != nil {
			return "backend access"
		}
	}
	if !ok || standbyFor(d, nil) != standbyFor(l.dev, nil) {
		return "identity check"
	}
	return ""
}

func (l *leg) promote(token string) execHop {
	started := time.Now()
	ctx, cancel := context.WithTimeout(l.ctx, protocol.HelloTimeout)
	defer cancel()
	if reason := l.checkPromotion(); reason != "" {
		l.s.standbyFailure(l.dev, "promote", reason, started)
		return execHop{}
	}
	hop := l.s.waitStandby(ctx, l.dev)
	if hop.up == nil {
		return execHop{}
	}
	reason := l.checkPromotionIdentity(ctx, token)
	if reason == "" {
		reason = l.switchExec(ctx, hop)
	}
	if reason != "" {
		_ = hop.up.CloseNow()
		l.s.standbyFailure(l.dev, "promote", reason, started)
		return execHop{}
	}
	l.s.log.Info("exec standby promote", "backend", l.dev.BackendID, "device", l.dev.Name, "took", time.Since(started).Round(time.Millisecond))
	return hop
}

func (l *leg) switchExec(ctx context.Context, hop execHop) string {
	boundary := &execBoundary{id: legID(), changed: hop.changed, ready: make(chan string, 1)}
	l.routeMu.Lock()
	if l.closing {
		l.routeMu.Unlock()
		return "leg closed"
	}
	select {
	case <-hop.changed:
		l.routeMu.Unlock()
		return superseded
	default:
	}
	l.up, l.pending = hop.up, boundary
	l.routeMu.Unlock()
	if wsjson.Write(ctx, l.down, protocol.ExecHandoff{Type: protocol.TypeExecHandoff, ID: boundary.id}) != nil {
		return "boundary write"
	}
	select {
	case reason := <-boundary.ready:
		return reason
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "hello deadline"
		}
		return "device closed"
	case <-hop.changed:
		return superseded
	case <-l.s.stopped:
		return "hub stopped"
	}
}
