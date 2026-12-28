package device_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/device/devicetest"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	execRoute  = "/api/device/exec"
	standbyAck = `{"type":"standby_ready"}`
)

func TestExecRejectsSupersededDialBeforeDeviceHello(t *testing.T) {
	t.Parallel()
	old := gatewaytest.New(hubUser, "pw")
	t.Cleanup(old.Close)
	first := gatewaytest.New(hubUser, "pw")
	t.Cleanup(first.Close)
	t.Cleanup(first.Silence())
	next := gatewaytest.New(hubUser, "pw")
	t.Cleanup(next.Close)
	front := gatewaytest.NewFront(old)
	t.Cleanup(front.Close)
	srv, plugin, svc := execHandoverHub(t, front, next, 1, nil, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, initial := svc.DeviceExecSuccessor(backendID)
	old.Notify(first, true)
	select {
	case <-initial:
	case <-ctx.Done():
		t.Fatal("missing first hint")
	}
	_, changed := svc.DeviceExecSuccessor(backendID)
	entered := make(chan struct{}, 1)
	first.Handle("GET "+protocol.PluginExecPath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Error("missing second hint")
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.CloseNow() }()
		if _, _, err := ws.Read(ctx); err == nil {
			t.Error("device frame dispatched to superseded gateway")
		}
	}), false)
	start := time.Now()
	result := make(chan error, 1)
	go func() { result <- openHandoverExec(ctx, srv.URL, 0) }()
	select {
	case <-entered:
		old.Notify(next, true)
	case <-ctx.Done():
		t.Fatal("missing first dial")
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	assertSuccessorExecLegs(t, plugin, 1, start, 0)
}

func TestExecReadyIsHubOnly(t *testing.T) {
	t.Parallel()
	e := setup(t, nil)
	ws, carrier := e.connectExec(e.a, sandboxDevKey)
	writeJSON(t, ws, protocol.Envelope{Type: "standby_ready"})
	writeJSON(t, ws, protocol.Envelope{Type: protocol.TypeExit})
	select {
	case msg := <-carrier.Messages:
		if string(msg) != `{"type":"exit"}` {
			t.Errorf("unexpected frame: %s", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("missing exit")
	}
}

func TestExecStandbySurvivesCarrierRPCShutdown(t *testing.T) {
	t.Parallel()
	runStandbySwitch(t, 3, standbyNormal)
}

func TestExecPromotesAfterSuccessorHintExpires(t *testing.T) {
	t.Parallel()
	runStandbySwitch(t, 3, standbyCarried)
}

func TestExecRechecksPairingAtHandoff(t *testing.T) {
	t.Parallel()
	stores(t, func(t *testing.T, st *store.Store) {
		e := setup(t, st)
		next := gatewaytest.New(hubUser, "pw")
		t.Cleanup(next.Close)
		pub, _ := e.key.Public().(ed25519.PublicKey)
		plugin := devicetest.NewPlugin(next, backendID, pub)
		if _, err := e.svc.Sessions(t.Context(), userAlice); err != nil {
			t.Fatal(err)
		}
		b := e.backend()
		dev, err := device.New(device.Options{Store: st, Access: e.access, Backends: []config.Backend{b}, Key: e.key,
			Dialers: map[string]device.Dialer{backendID: gateway.NewDialer(gateway.Credentials{BaseURL: b.URL})}, ExecSuccessor: e.svc.DeviceExecSuccessor})
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(dev.Handler())
		t.Cleanup(srv.Close)
		t.Cleanup(dev.Drain)
		tok, id := e.pair(e.a)
		c, _, err := dial(t, &replica{url: srv.URL}, execRoute, tok)
		if err != nil {
			t.Fatal(err)
		}
		writeJSON(t, c, protocol.Hello{Type: protocol.TypeHello, Version: protocol.Version, Capabilities: []string{protocol.CapabilityExecHandoff}})
		for _, want := range []string{protocol.TypeWelcome, protocol.TypeResume} {
			if readJSON(t, c)["type"] != want {
				t.Fatalf("missing %s", want)
			}
		}
		carrier := e.plugin.Conn(id)
		e.gw.HandOver(next, true)
		select {
		case msg := <-carrier.Messages:
			if string(msg) != standbyAck {
				t.Fatal("wrong standby ack")
			}
		case <-time.After(4 * time.Second):
			t.Fatal("missing standby ack")
		}
		if ok, err := st.RevokeDevice(t.Context(), userAlice, id); !ok || err != nil {
			t.Fatalf("revoke: %v", err)
		}
		go carrier.Close(websocket.StatusGoingAway, "gateway handoff")
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != websocket.StatusGoingAway {
			t.Errorf("revoked device was offered a handoff: %v", err)
		}
		if plugin.Conn(id) != nil {
			t.Error("revoked device attached")
		}
	})
}

func TestExecSwitchesOnOriginalDeviceSocket(t *testing.T) {
	t.Parallel()
	switchInPlace(t, 3, false)
}

func TestExecPromotesWhenSuccessorHintFollowsCarrierClose(t *testing.T) {
	t.Parallel()
	e := setup(t, nil)
	next := gatewaytest.New(hubUser, "pw")
	t.Cleanup(next.Close)
	pub, _ := e.key.Public().(ed25519.PublicKey)
	plugin := devicetest.NewPlugin(next, backendID, pub)
	addr, ok := next.Server.Listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("successor has no TCP address")
	}
	initial, current := make(chan struct{}), make(chan struct{})
	entered := make(chan struct{}, 1)
	cut := new(atomic.Bool)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b := e.backend()
	dev, err := device.New(device.Options{Access: e.access, Backends: []config.Backend{b}, Key: e.key,
		Dialers: map[string]device.Dialer{backendID: gateway.NewDialer(gateway.Credentials{BaseURL: b.URL})},
		ExecSuccessor: func(string) (gateway.SuccessorReady, <-chan struct{}) {
			select {
			case <-initial:
				return gateway.SuccessorReady{Host: addr.IP.String(), Port: addr.Port}, current
			default:
			}
			if cut.Load() {
				entered <- struct{}{}
				select {
				case <-initial:
				case <-ctx.Done():
				}
			}
			return gateway.SuccessorReady{}, initial
		}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(dev.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(dev.Drain)
	c, _, err := dial(t, &replica{url: srv.URL}, execRoute, sandboxDevKey)
	if err != nil {
		t.Fatal(err)
	}
	hello := protocol.Hello{Type: protocol.TypeHello, Version: protocol.Version, Capabilities: []string{protocol.CapabilityExecHandoff}}
	writeJSON(t, c, hello)
	for _, want := range []string{protocol.TypeWelcome, protocol.TypeResume} {
		if readJSON(t, c)["type"] != want {
			t.Fatalf("missing %s", want)
		}
	}
	select {
	case carrier := <-e.plugin.Connected:
		cut.Store(true)
		go carrier.Close(websocket.StatusGoingAway, "gateway handoff")
	case <-ctx.Done():
		t.Fatal("carrier did not register the device")
	}
	select {
	case <-entered:
		close(initial)
	case <-ctx.Done():
		t.Fatal("promotion did not look up successor after carrier close")
	}
	var boundary protocol.ExecHandoff
	if err := wsjson.Read(ctx, c, &boundary); err != nil || boundary.Type != protocol.TypeExecHandoff || boundary.ID == "" {
		t.Fatalf("want handoff on the original device socket, got %v: %v", boundary, err)
	}
	hello.HandoffID = boundary.ID
	writeJSON(t, c, hello)
	for _, want := range []string{protocol.TypeWelcome, protocol.TypeResume} {
		if readJSON(t, c)["type"] != want {
			t.Fatalf("missing successor %s", want)
		}
	}
	if active := plugin.Conn(sandboxID); active == nil || !active.Standby || active.Hello.HandoffID != boundary.ID {
		t.Fatal("the standby did not register the device's boundary hello")
	}
}

func TestExecReopensAfterFailedRenewal(t *testing.T) {
	t.Parallel()
	switchInPlace(t, 1, true)
}

func renewingCarrier(old *gatewaytest.Gateway, devices int) (<-chan struct{}, chan struct{}) {
	ready := make(chan struct{}, devices)
	cut := make(chan struct{})
	old.Handle("GET "+protocol.PluginExecPath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close(websocket.StatusGoingAway, "gateway handoff") }()
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		var h protocol.Hello
		if wsjson.Read(ctx, c, &h) != nil || h.Type != protocol.TypeHello {
			return
		}
		for range 4 {
			_, frame, err := c.Read(ctx)
			if err != nil || string(frame) != standbyAck {
				return
			}
		}
		ready <- struct{}{}
		select {
		case <-cut:
		case <-ctx.Done():
		}
	}), false)
	return ready, cut
}

func switchInPlace(t *testing.T, devices int, replace bool) {
	t.Helper()
	old := gatewaytest.New(hubUser, "pw")
	t.Cleanup(old.Close)
	next := gatewaytest.New(hubUser, "pw")
	t.Cleanup(next.Close)
	front := gatewaytest.NewFront(old)
	t.Cleanup(front.Close)
	ready, cut := renewingCarrier(old, devices)
	out, err := os.CreateTemp(t.TempDir(), "standby")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	srv, plugin, _ := execHandoverHub(t, front, next, devices, slog.New(slog.NewTextHandler(out, nil)), new(atomic.Bool))
	if !replace {
		plugin.DelaySecondRenew = 1100 * time.Millisecond
	}
	hello := protocol.Hello{Type: protocol.TypeHello, Version: protocol.Version, Capabilities: []string{protocol.CapabilityExecHandoff}}
	sockets := make([]*websocket.Conn, devices)
	for i := range devices {
		c, _, err := dial(t, &replica{url: srv.URL}, execRoute, execHandoverToken(i))
		if err != nil {
			t.Fatal(err)
		}
		sockets[i] = c
		writeJSON(t, c, hello)
	}
	old.HandOver(next, true)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	if replace {
		select {
		case up := <-plugin.Standbys:
			plugin.RefuseStandbys.Store(5)
			_ = up.CloseNow()
		case <-ctx.Done():
			t.Fatal("no standby")
		}
	}
	for range devices {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("missing third renewal")
		}
	}
	start := time.Now()
	close(cut)
	for i, c := range sockets {
		var boundary protocol.ExecHandoff
		if err := wsjson.Read(ctx, c, &boundary); err != nil || boundary.Type != protocol.TypeExecHandoff || boundary.ID == "" {
			t.Fatalf("expected boundary, got %v: %v", boundary, err)
		}
		writeJSON(t, c, protocol.Hello{Type: protocol.TypeHello, Version: protocol.Version, HandoffID: "stale"})
		writeJSON(t, c, protocol.Exit{Type: protocol.TypeExit, ID: "old"})
		hello.HandoffID = boundary.ID
		writeJSON(t, c, hello)
		for _, want := range []string{protocol.TypeWelcome, protocol.TypeResume} {
			if got := readJSON(t, c); got["type"] != want {
				t.Fatalf("want %s, got %v", want, got)
			}
		}
		if active := plugin.Conn(fmt.Sprintf("device-%d", i)); active == nil || active.Hello.HandoffID != boundary.ID {
			t.Fatal("stale session reached successor")
		}
	}
	if gap := time.Since(start); gap >= 200*time.Millisecond {
		t.Errorf("handoff took %s", gap)
	}
	assertSuccessorExecLegs(t, plugin, devices, start, devices)
	logs, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	if replace && !strings.Contains(string(logs), `stage=renew reason=`) {
		t.Errorf("missing renewal failure: %s", logs)
	}
	if got := len(plugin.Standbys); got != devices {
		t.Errorf("opened %d standbys; want %d", got, devices)
	}
}

func TestExecRedialsDeadStandbyBeforeUpgrade(t *testing.T) {
	t.Parallel()
	runStandbySwitch(t, 1, standbyLost)
}

func TestExecRetriesStandbyWhileSuccessorStarts(t *testing.T) {
	t.Parallel()
	runStandbySwitch(t, 1, standbyStarting)
}

type standbyMode int

const (
	standbyNormal standbyMode = iota
	standbyLost
	standbyStarting
	standbyCarried
)

func carrierFixture(t *testing.T, old *gatewaytest.Gateway, devices, calls int, mode standbyMode) (chan struct{}, <-chan bool) {
	t.Helper()
	draining := make(chan struct{})
	ready := make(chan bool, devices)
	old.Handle("GET "+protocol.PluginExecPath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-draining:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		default:
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.Close(websocket.StatusGoingAway, "gateway handoff") }()
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		var hello protocol.Hello
		if wsjson.Read(ctx, c, &hello) != nil || hello.Type != protocol.TypeHello {
			return
		}
		for i := range calls {
			if wsjson.Write(ctx, c, protocol.Exec{Type: protocol.TypeExec, ID: fmt.Sprintf("call-%d", i)}) != nil {
				return
			}
		}
		_, frame, err := c.Read(ctx)
		ready <- err == nil && string(frame) == standbyAck
		if mode == standbyCarried {
			for i := range calls {
				var exit protocol.Exit
				if err := wsjson.Read(ctx, c, &exit); err != nil {
					t.Errorf("missing carried command: %v", err)
					return
				}
				for exit.Type == "standby_ready" {
					if err := wsjson.Read(ctx, c, &exit); err != nil {
						t.Errorf("missing carried exit: %v", err)
						return
					}
				}
				if exit.Type != protocol.TypeExit || exit.ID != fmt.Sprintf("call-%d", i) {
					t.Errorf("carried exit: %v", exit)
				}
			}
			_, frame, err = c.Read(ctx)
			if err != nil || string(frame) != standbyAck {
				t.Error("no standby refresh after carry")
			}
		}
	}), false)
	return draining, ready
}

func runStandbySwitch(t *testing.T, devices int, mode standbyMode) {
	t.Helper()
	old := gatewaytest.New(hubUser, "pw")
	t.Cleanup(old.Close)
	next := gatewaytest.New(hubUser, "pw")
	t.Cleanup(next.Close)
	front := gatewaytest.NewFront(old)
	t.Cleanup(front.Close)
	calls := 1
	var expired *atomic.Bool
	if mode == standbyCarried {
		calls = 10
		expired = new(atomic.Bool)
	}
	draining, ready := carrierFixture(t, old, devices, calls, mode)
	t.Cleanup(next.Silence())
	out, err := os.CreateTemp(t.TempDir(), "handover")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	srv, plugin, _ := execHandoverHub(t, front, next, devices+1, slog.New(slog.NewTextHandler(out, nil)), expired)
	if mode == standbyStarting {
		plugin.RefuseStandbys.Store(1)
	}
	before := make([]*websocket.Conn, devices)
	for i := range devices {
		c, _, err := dial(t, &replica{url: srv.URL}, execRoute, execHandoverToken(i))
		if err != nil {
			t.Fatal(err)
		}
		before[i] = c
		writeJSON(t, c, protocol.Hello{Type: protocol.TypeHello, Version: protocol.Version})
		for j := range calls {
			if got := readJSON(t, c); got["id"] != fmt.Sprintf("call-%d", j) {
				t.Fatalf("carrier request = %v", got)
			}
		}
	}
	close(draining)
	takeover := time.Now()
	old.HandOver(next, true)
	old.RestartConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 32*time.Second)
	defer cancel()
	results := make(chan error, devices+1)
	go func() { results <- openHandoverExec(ctx, srv.URL, devices) }()
	for range devices {
		select {
		case ok := <-ready:
			if !ok {
				t.Fatal("carrier closed before standby_ready")
			}
		case <-ctx.Done():
			t.Fatal("missing carrier result")
		}
	}
	if mode == standbyCarried {
		front.Route(next)
		expired.Store(true)
		for _, c := range before {
			for j := range calls {
				writeJSON(t, c, protocol.Exit{Type: protocol.TypeExit, ID: fmt.Sprintf("call-%d", j)})
			}
		}
	}
	for i, c := range before {
		if _, data, err := c.Read(ctx); websocket.CloseStatus(err) != websocket.StatusGoingAway {
			t.Errorf("device %d: expected 1001 after carry, got %q, %v", i, data, err)
		}
		if mode == standbyLost {
			select {
			case up := <-plugin.Standbys:
				_ = up.CloseNow()
			case <-ctx.Done():
				t.Fatal("missing standby")
			}
		}
		go func() { results <- openHandoverExec(ctx, srv.URL, i) }()
	}
	for range devices + 1 {
		if err := <-results; err != nil {
			t.Errorf("upgrade during switch: %v", err)
		}
	}
	if t.Failed() {
		return
	}
	want := devices
	if mode == standbyLost {
		want = 0
	}
	assertSuccessorExecLegs(t, plugin, devices+1, takeover, want)
	logs, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	if mode == standbyLost && !strings.Contains(string(logs), `stage=promote reason="probe transport"`) {
		t.Errorf("missing failed probe reason: %s", logs)
	}
	for event, count := range map[string]int{"exec preconnect start": devices, "exec standby open": devices, "exec standby promote": want} {
		if got := strings.Count(string(logs), `level=INFO msg="`+event+`"`); got != count {
			t.Errorf("%s: got %d records, want %d", event, got, count)
		}
	}
}

func TestExecLegsReopenOnSuccessorWhileServiceStillRoutesToCarrier(t *testing.T) {
	t.Parallel()
	const devices = 3
	old := gatewaytest.New(hubUser, "pw")
	t.Cleanup(old.Close)
	next := gatewaytest.New(hubUser, "pw")
	t.Cleanup(next.Close)
	front := gatewaytest.NewFront(old)
	t.Cleanup(front.Close)
	started := make(chan struct{}, devices)
	carrierLegs := make(chan *websocket.Conn, devices)
	carrierDraining := make(chan struct{})
	old.Handle("GET "+protocol.PluginExecPath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-carrierDraining:
			select {
			case started <- struct{}{}:
			case <-r.Context().Done():
				return
			}
			<-r.Context().Done()
		default:
			c, err := websocket.Accept(w, r, nil)
			if err == nil {
				carrierLegs <- c
				<-c.CloseRead(r.Context()).Done()
			}
		}
	}), false)
	releaseTickets := next.Silence()
	t.Cleanup(releaseTickets)

	srv, plugin, _ := execHandoverHub(t, front, next, devices, nil, nil)
	before := make([]*websocket.Conn, devices)
	for i := range devices {
		before[i], _, _ = dial(t, &replica{url: srv.URL}, execRoute, execHandoverToken(i))
		if before[i] == nil {
			t.Fatalf("device %d did not open on the carrier", i)
		}
	}
	close(carrierDraining)
	var closes sync.WaitGroup
	for range devices {
		c := <-carrierLegs
		closes.Go(func() { _ = c.Close(websocket.StatusGoingAway, "gateway handoff") })
	}
	for _, c := range before {
		if code := closeCode(t, c); code != websocket.StatusGoingAway {
			t.Errorf("carrier close code = %d; want 1001", code)
		}
	}
	closes.Wait()

	ctx, cancel := context.WithTimeout(t.Context(), 23*time.Second)
	results := make(chan error, devices)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	for i := range devices {
		wg.Go(func() { results <- openHandoverExec(ctx, srv.URL, i) })
	}
	for range devices {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("carrier did not receive every concurrent exec upgrade")
		}
	}

	takeover := time.Now()
	old.HandOver(next, true)
	for range devices {
		if err := <-results; err != nil {
			t.Errorf("exec issued during handover failed after %s: %v", time.Since(takeover).Round(time.Millisecond), err)
		}
	}
	if t.Failed() {
		return
	}
	assertSuccessorExecLegs(t, plugin, devices, takeover, 0)
}

func TestExecRequestWaitsForServiceToReachSuccessorWithoutHint(t *testing.T) {
	t.Parallel()
	old := gatewaytest.New(hubUser, "pw")
	t.Cleanup(old.Close)
	next := gatewaytest.New(hubUser, "pw")
	t.Cleanup(next.Close)
	front := gatewaytest.NewFront(old)
	t.Cleanup(front.Close)
	started := make(chan struct{}, 1)
	old.Handle("GET "+protocol.PluginExecPath, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusForbidden)
	}), false)
	srv, plugin, _ := execHandoverHub(t, front, next, 1, nil, nil)
	old.HandOver(next, false)

	ctx, cancel := context.WithTimeout(t.Context(), 24*time.Second)
	result := make(chan error, 1)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wg.Go(func() { result <- openHandoverExec(ctx, srv.URL, 0) })
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("carrier did not receive the exec upgrade")
	}

	stale := time.NewTimer(16 * time.Second)
	defer stale.Stop()
	select {
	case err := <-result:
		t.Fatalf("exec request returned before the Service reached the successor: %v", err)
	case <-stale.C:
	}
	ready := time.Now()
	front.Route(next)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	assertSuccessorExecLegs(t, plugin, 1, ready, 0)
}

func execHandoverHub(t *testing.T, front *gatewaytest.Front, next *gatewaytest.Gateway, devices int, logger *slog.Logger, expired *atomic.Bool) (*httptest.Server, *devicetest.Plugin, *service.Service) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b := config.Backend{ID: backendID, URL: front.URL(), Provider: providerBasic, Username: hubUser, Password: "pw", Devices: true, Users: []string{userAlice}}
	for i := range devices {
		b.ServiceDevices = append(b.ServiceDevices, config.ServiceDevice{ID: fmt.Sprintf("device-%d", i), Name: fmt.Sprintf("Computer %d", i), Token: execHandoverToken(i)})
	}
	backends := []config.Backend{b}
	plugin := devicetest.NewPlugin(next, backendID, pub)
	svc := service.New(backends, nil, service.Options{})
	t.Cleanup(svc.Close)
	if _, err := svc.Sessions(t.Context(), userAlice); err != nil {
		t.Fatalf("open carrier control socket: %v", err)
	}
	dialer := gateway.NewDialer(gateway.Credentials{BaseURL: b.URL, Provider: b.Provider, Username: b.Username, Password: b.Password})
	var ping time.Duration
	if expired != nil {
		ping = 250 * time.Millisecond
	}
	dev, err := device.New(device.Options{PingInterval: ping, Access: svc, Sessions: svc, Backends: backends, Dialers: map[string]device.Dialer{backendID: dialer},
		ExecSuccessor: func(id string) (gateway.SuccessorReady, <-chan struct{}) {
			to, changed := svc.DeviceExecSuccessor(id)
			if expired != nil && expired.Load() {
				return gateway.SuccessorReady{}, changed
			}
			return to, changed
		}, Key: key, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(dev.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(dev.Drain)
	return srv, plugin, svc
}

func execHandoverToken(i int) string { return fmt.Sprintf("fixture-device-token-%d", i) }

func openHandoverExec(ctx context.Context, base string, i int) error {
	h := http.Header{"Authorization": {"Bearer " + execHandoverToken(i)}}
	ws, resp, err := websocket.Dial(ctx, gateway.WebSocketURL(base)+execRoute, &websocket.DialOptions{HTTPHeader: h})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		if resp != nil {
			return fmt.Errorf("HTTP %d: %w", resp.StatusCode, err)
		}
		return err
	}
	defer func() { _ = ws.CloseNow() }()
	hello := protocol.Hello{Type: protocol.TypeHello, Version: protocol.MinVersion, MaxVersion: protocol.Version,
		Roots: []string{homeDir}, Home: homeDir, Hostname: hostName, OS: osLinux, Arch: archAMD64, Shell: "bash"}
	if err := wsjson.Write(ctx, ws, hello); err != nil {
		return err
	}
	var welcome protocol.Welcome
	if err := wsjson.Read(ctx, ws, &welcome); err != nil {
		return err
	}
	if welcome.Type != protocol.TypeWelcome {
		return fmt.Errorf("unexpected welcome: %q", welcome.Type)
	}
	var resume protocol.Envelope
	if err := wsjson.Read(ctx, ws, &resume); err != nil {
		return err
	}
	if resume.Type != protocol.TypeResume {
		return fmt.Errorf("unexpected resume: %q", resume.Type)
	}
	if err := wsjson.Write(ctx, ws, protocol.Ping{Type: protocol.TypePing, Seq: 42}); err != nil {
		return err
	}
	var pong protocol.Ping
	if err := wsjson.Read(ctx, ws, &pong); err != nil {
		return err
	}
	if pong.Type != protocol.TypePong || pong.Seq != 42 {
		return fmt.Errorf("expected pong after resume without replay, got %v", pong)
	}
	return nil
}

func assertSuccessorExecLegs(t *testing.T, plugin *devicetest.Plugin, devices int, ready time.Time, standbys int) {
	t.Helper()
	seen := map[string]*devicetest.Conn{}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for range devices {
		select {
		case c := <-plugin.Connected:
			seen[c.Claims.DeviceID] = c
		case <-ctx.Done():
			t.Fatal("exec returned without registering on the successor")
		}
	}
	for i := range devices {
		c := seen[fmt.Sprintf("device-%d", i)]
		if c == nil {
			t.Errorf("successor is missing device %d", i)
		} else if c.Standby != (i < standbys) {
			t.Errorf("device %d: standby=%t", i, c.Standby)
		}
	}
	elapsed := time.Since(ready).Round(time.Millisecond)
	t.Logf("all %d successor exec legs open in %s (%d preconnected)", devices, elapsed, standbys)
	if elapsed >= 5*time.Second {
		t.Errorf("all legs opened in %s; want under 5s", elapsed)
	}
}
