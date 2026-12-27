package device_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/device/devicetest"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const execRoute = "/api/device/exec"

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

	srv, plugin := execHandoverHub(t, front, next, devices)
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
	assertSuccessorExecLegs(t, plugin, devices, takeover)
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
	srv, plugin := execHandoverHub(t, front, next, 1)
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
	assertSuccessorExecLegs(t, plugin, 1, ready)
}

func execHandoverHub(t *testing.T, front *gatewaytest.Front, next *gatewaytest.Gateway, devices int) (*httptest.Server, *devicetest.Plugin) {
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
	dev, err := device.New(device.Options{Access: svc, Sessions: svc, Backends: backends, Dialers: map[string]device.Dialer{backendID: dialer},
		ExecSuccessor: svc.DeviceExecSuccessor, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(dev.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(dev.Drain)
	return srv, plugin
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
	return nil
}

func assertSuccessorExecLegs(t *testing.T, plugin *devicetest.Plugin, devices int, ready time.Time) {
	t.Helper()
	seen := map[string]bool{}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for range devices {
		select {
		case c := <-plugin.Connected:
			seen[c.Claims.DeviceID] = true
		case <-ctx.Done():
			t.Fatal("exec returned without registering on the successor")
		}
	}
	for i := range devices {
		if !seen[fmt.Sprintf("device-%d", i)] {
			t.Errorf("successor is missing device %d", i)
		}
	}
	elapsed := time.Since(ready).Round(time.Millisecond)
	t.Logf("all %d successor exec legs open in %s", devices, elapsed)
	if elapsed >= 5*time.Second {
		t.Errorf("all legs opened in %s; want under 5s", elapsed)
	}
}
