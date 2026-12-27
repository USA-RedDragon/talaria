package device

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"time"

	"github.com/USA-RedDragon/talaria/assertion"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

const (
	execAttemptTimeout = 2 * time.Second
	execDirectTimeout  = time.Second
	execRetryInterval  = 500 * time.Millisecond
	execWaitBudget     = 25 * time.Second
)

var errAssertionSign = errors.New("sign device assertion")

func refuseLegRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (s *Server) dialExec(ctx context.Context, d hub.Device, target string) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, execWaitBudget)
	defer cancel()
	client := &http.Client{CheckRedirect: refuseLegRedirect}
	for {
		if addr := s.execSuccessorAddr(d.BackendID, target); addr != "" {
			up, _, err := s.dialLeg(ctx, execDirectTimeout, d, assertion.LegExec, protocol.PluginExecPath, target, execClientAt(addr))
			if err == nil || errors.Is(err, errAssertionSign) {
				return up, err
			}
		}
		up, resp, err := s.dialLeg(ctx, execAttemptTimeout, d, assertion.LegExec, protocol.PluginExecPath, target, client)
		if err == nil || !retryExec(resp, err) {
			return up, err
		}
		if !s.waitExecRetry(ctx) {
			return nil, err
		}
	}
}

func retryExec(resp *http.Response, err error) bool {
	if resp == nil {
		var opErr *net.OpError
		return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &opErr)
	}
	switch resp.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	case http.StatusForbidden:
		// Uvicorn returns an empty 403 when the restarting gateway closes before accepting.
		return resp.ContentLength == 0
	default:
		return false
	}
}

func (s *Server) waitExecRetry(ctx context.Context) bool {
	t := time.NewTimer(execRetryInterval)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-s.stopped:
		return false
	case <-t.C:
		return true
	}
}

func (s *Server) execSuccessorAddr(backendID, target string) string {
	if s.opts.ExecSuccessor == nil {
		return ""
	}
	to, known := s.opts.ExecSuccessor(backendID)
	if !known || to.Port < 1 || to.Port > 65535 {
		return ""
	}
	ip, err := netip.ParseAddr(to.Host)
	if err != nil || ip.Zone() != "" || (!ip.IsGlobalUnicast() && !ip.IsLoopback()) {
		return ""
	}
	base, err := url.Parse(target)
	if err != nil {
		return ""
	}
	if ip.IsLoopback() {
		backendIP, _ := netip.ParseAddr(base.Hostname())
		if !backendIP.IsLoopback() {
			return ""
		}
	}
	if base.Scheme != "wss" && !ip.IsPrivate() && !ip.IsLoopback() {
		return ""
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(to.Port))
}

func execClientAt(addr string) *http.Client {
	var dialer net.Dialer
	transport := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, addr)
	}, DisableKeepAlives: true}
	return &http.Client{Transport: transport, CheckRedirect: refuseLegRedirect}
}

func (s *Server) dialLeg(ctx context.Context, timeout time.Duration, d hub.Device, legName, path, target string, client *http.Client) (*websocket.Conn, *http.Response, error) {
	tok, err := s.Sign(d, legName, path)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errAssertionSign, err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	h := http.Header{assertion.Header: {tok}}
	up, resp, err := websocket.Dial(ctx, target, &websocket.DialOptions{HTTPHeader: h, HTTPClient: client})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	return up, resp, err
}
