package broker_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/host"
)

const (
	installTypeKey = "install_type"
	standbyKey     = "standby"
	buildKey       = "build"
	versionKey     = "version"
	releaseBuild   = "0123456789abcdef"
)

// installedHello is the hello of the extension the user installed from a
// release: a build digest and Firefox's install type "normal".
func installedHello(version string) map[string]any {
	return map[string]any{typeKey: helloType, versionKey: version, buildKey: releaseBuild, installTypeKey: "normal"}
}

// devHello is the hello of the extension loaded unpacked or as a temporary
// add-on, as a test harness does.
func devHello() map[string]any {
	return map[string]any{typeKey: helloType, versionKey: "0.3.0", buildKey: releaseBuild, installTypeKey: "development"}
}

// firefoxHost opens a raw host connection and sends hello; it returns the
// connection and the first frame the broker answered with.
func firefoxHost(t *testing.T, sock string, hello map[string]any) (net.Conn, broker.Message) {
	t.Helper()
	c := dialRaw(t, sock)
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	sendFrame(t, c, broker.Message{Type: broker.TypeHostHello, ExtensionID: host.ExtensionID, HostPID: 1})
	sendFrame(t, c, hello)
	return c, readFrame(t, c)
}

// connected waits until the broker reports an extension of version.
func connected(ctx context.Context, t *testing.T, b *broker.Broker, version string) broker.Hello {
	t.Helper()
	for {
		ch := b.Changed()
		if h, ok := b.Connected(); ok && h.Version == version {
			return h
		}
		select {
		case <-ch:
		case <-ctx.Done():
			h, _ := b.Connected()
			t.Fatalf("waiting for extension %s: connected is %+v", version, h)
		}
	}
}

func TestDevExtensionDoesNotReplaceInstalled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b, sock := start(t)
	installed, m := firefoxHost(t, sock, installedHello("0.32.64"))
	if m.Type != broker.TypeConfig {
		t.Fatalf("installed extension got %+v", m)
	}
	connected(ctx, t, b, "0.32.64")

	for name, hello := range map[string]map[string]any{
		"temporary add-on": devHello(),
		// An older checkout's extension/core sends no install type and has
		// no build.txt: the build digest the release build writes.
		"unpacked without build": {typeKey: helloType, versionKey: "0.3.0"},
	} {
		dev, m := firefoxHost(t, sock, hello)
		if m.Type != broker.TypeReplaced {
			t.Fatalf("%s: broker answered %+v, want %q so it stands by", name, m, broker.TypeReplaced)
		}
		wantClosed(t, dev)
		if h, ok := b.Connected(); !ok || h.Version != "0.32.64" {
			t.Fatalf("%s replaced the installed extension: %+v", name, h)
		}
	}
	// The installed extension still answers calls and was never told to go.
	got := make(chan error, 1)
	go func() {
		_, err := b.Call(ctx, "echo", 1)
		got <- err
	}()
	_ = installed.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		m := readFrame(t, installed)
		if m.Type == broker.TypeReplaced {
			t.Fatal("installed extension was told it was replaced")
		}
		if m.Type == broker.TypeRequest {
			sendFrame(t, installed, broker.Message{Type: broker.TypeResponse, ID: m.ID, OK: true, Result: m.Args})
			break
		}
	}
	if err := <-got; err != nil {
		t.Fatalf("call after the dev attempts: %v", err)
	}
}

func TestInstalledExtensionReplacesDev(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b, sock := start(t)
	dev, m := firefoxHost(t, sock, devHello())
	if m.Type != broker.TypeConfig {
		t.Fatalf("dev extension alone got %+v", m)
	}
	if h := connected(ctx, t, b, "0.3.0"); !h.Dev {
		t.Fatalf("dev hello not marked: %+v", h)
	}
	// Even an installed extension that only stands by takes the place of a
	// development build.
	hello := installedHello("0.32.64")
	hello[standbyKey] = true
	_, m = firefoxHost(t, sock, hello)
	if m.Type != broker.TypeConfig {
		t.Fatalf("installed extension got %+v", m)
	}
	if h := connected(ctx, t, b, "0.32.64"); h.Dev {
		t.Fatalf("installed extension marked dev: %+v", h)
	}
	waitReplaced(t, dev)
}

// waitReplaced reads c until the broker says another connection took its
// place.
func waitReplaced(t *testing.T, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if readFrame(t, c).Type == broker.TypeReplaced {
			return
		}
	}
}

func TestDisplacedExtensionRejoinsOnStandby(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b, sock := start(t)
	first, _ := firefoxHost(t, sock, installedHello("0.32.64"))
	connected(ctx, t, b, "0.32.64")
	// Another Firefox the user started takes over, as before.
	second, _ := firefoxHost(t, sock, installedHello("0.32.65"))
	connected(ctx, t, b, "0.32.65")
	waitReplaced(t, first)
	_ = first.Close()

	// The displaced extension retries on standby: refused while the other
	// one is connected, so the two never take turns kicking each other.
	standby := installedHello("0.32.64")
	standby[standbyKey] = true
	c, m := firefoxHost(t, sock, standby)
	if m.Type != broker.TypeReplaced {
		t.Fatalf("standby while another is connected: %+v", m)
	}
	wantClosed(t, c)
	if h, _ := b.Connected(); h.Version != "0.32.65" {
		t.Fatalf("standby took over: %+v", h)
	}

	_ = second.Close()
	for {
		ch := b.Changed()
		if _, ok := b.Connected(); !ok {
			break
		}
		<-ch
	}
	c, m = firefoxHost(t, sock, standby)
	if m.Type != broker.TypeConfig {
		t.Fatalf("standby with nobody connected: %+v", m)
	}
	connected(ctx, t, b, "0.32.64")
	_ = c.Close()
}
