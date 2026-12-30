package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Errors from the client.
var (
	ErrClosed = errors.New("gateway connection closed")
	// ErrStalled is a connection the hub dropped because the gateway left
	// a request on it unanswered for too long. It always comes with
	// ErrClosed.
	ErrStalled      = errors.New("gateway stopped answering on this connection")
	ErrNoAuthority  = errors.New("gateway has no session authority")
	ErrProtocol     = errors.New("gateway protocol mismatch")
	ErrUnauthorized = errors.New("gateway login failed")
	// ErrNotReady is a gateway that is starting or draining for a restart:
	// it answers HTTP 503 gateway_not_ready, or closes a socket with 1013.
	ErrNotReady = errors.New("gateway is restarting")
	// ErrUnreachable is a gateway the hub cannot connect to.
	ErrUnreachable = errors.New("gateway unreachable")
	// ErrInvalidReceipt confirms neither acceptance nor refusal of a submit.
	ErrInvalidReceipt = errors.New("prompt.submit: invalid receipt")
)

// statusTryAgainLater is the WebSocket close code Hermes uses while it is
// not ready.
const statusTryAgainLater = websocket.StatusCode(1013)

// Retryable reports whether err means the backend is restarting or cannot
// be reached right now, so the same request may work later: a refused or
// lost connection, a gateway that is not ready, or a runtime_draining
// refusal.
func Retryable(err error) bool {
	var rerr *RPCError
	if errors.As(err, &rerr) {
		return rerr.Message == ReasonRuntimeDraining
	}
	return errors.Is(err, ErrNotReady) || errors.Is(err, ErrUnreachable) || errors.Is(err, ErrClosed) ||
		errors.Is(err, ErrNoAuthority)
}

// RestartClose reports whether a connection ended with the close a gateway
// sends when it goes away for a restart (1012 service restart, 1001 going
// away, or a normal closure the gateway chose), as opposed to a failure.
// Its sessions are on the next gateway.
func RestartClose(err error) bool {
	code := websocket.CloseStatus(err)
	return code == websocket.StatusServiceRestart || code == websocket.StatusGoingAway ||
		code == websocket.StatusNormalClosure
}

// RPCError is a JSON-RPC error answer from the gateway.
type RPCError struct {
	Code     int             `json:"code"`
	Message  string          `json:"message"`
	Data     json.RawMessage `json:"data,omitempty"`
	replaced <-chan struct{}
}

func Released(err error) <-chan struct{} {
	var rpc *RPCError
	if !errors.As(err, &rpc) || rpc.Code != 4001 || rpc.Message != ReasonRuntimeDraining {
		return nil
	}
	var data struct {
		Reason   string `json:"reason"`
		Admitted *bool  `json:"admitted"`
	}
	if json.Unmarshal(rpc.Data, &data) != nil || data.Reason != ReasonRuntimeDraining || data.Admitted == nil || *data.Admitted {
		return nil
	}
	return rpc.replaced
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("gateway error %d: %s", e.Code, e.Message)
}

// Credentials sign in to a Hermes Webapp listener with a dashboard password
// provider.
type Credentials struct {
	BaseURL  string
	Provider string
	Username string
	Password string
}

// Dialer opens authenticated gateway connections to one backend. It keeps
// the dashboard session cookies between dials and signs in again when they
// stop working.
type Dialer struct {
	creds Credentials
	http  *http.Client
	// slow shares the cookies of http but has no time limit of its own:
	// the caller's context bounds it.
	slow *http.Client
	// ws, when set, opens the socket (see At); nil uses the default client.
	ws *http.Client
}

// SuccessorHintQuery is the query parameter a dial sets to ask a Hermes
// gateway that hands over for SuccessorReadyEvent instead of a close
// (Talaria Hermes patch 0155).
const SuccessorHintQuery = "successor_hint=1"

// At returns a Dialer for the same backend whose connections all go to
// addr (host:port) instead of where the base URL's host resolves: the
// gateway that took over in the next pod, while the Service in front of
// both still routes to the old one. The URL, the Host header, the Origin
// and the cookies stay those of the base URL, and the cookies are shared
// with d.
func (d *Dialer) At(addr string) *Dialer {
	pin := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
	}
	var rt http.RoundTripper = &http.Transport{DialContext: pin}
	if tr, ok := d.http.Transport.(*http.Transport); ok {
		tr = tr.Clone()
		tr.DialContext = pin
		rt = tr
	}
	// The socket's own transport speaks HTTP/1.1 only: an upgrade cannot
	// go over HTTP/2.
	ws := &http.Transport{DialContext: pin, TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{}}
	if tr, ok := http.DefaultTransport.(*http.Transport); ok {
		ws = tr.Clone()
		ws.DialContext, ws.ForceAttemptHTTP2 = pin, false
		ws.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	return &Dialer{creds: d.creds, http: &http.Client{Jar: d.http.Jar, Timeout: d.http.Timeout, Transport: rt},
		slow: &http.Client{Jar: d.http.Jar, Transport: rt}, ws: &http.Client{Transport: ws}}
}

// DialSuccessor dials the gateway that took over at host:port (see At), or
// through the base URL when host is empty.
func (d *Dialer) DialSuccessor(ctx context.Context, host string, port int, onEvent func(Event)) (*Client, error) {
	if host == "" || port <= 0 {
		return d.Dial(ctx, onEvent)
	}
	return d.At(net.JoinHostPort(host, strconv.Itoa(port))).dial(ctx, onEvent, RestartBudget)
}

// RestartBudget is the longest a Hermes restart keeps a call from being
// answered, and every wait of the hub for a restarting backend uses it. A
// stopping gateway holds what it cannot serve up to
// gateway.restart_listener_hold_seconds, then forwards it once to the gateway
// that took over, which holds it until it is ready, up to
// gateway.listener_start_hold_seconds. Hermes owns that wait, so the hub
// sends a call once and waits the whole budget for its answer: a call sent
// again while the first is held would be held and forwarded too, and a write
// would run twice. The two keys together must stay below this (90 s and 20 s
// in the Flux overlays).
const RestartBudget = 2 * time.Minute

// attemptTimeout bounds one dashboard call, held across a restart or not.
const attemptTimeout = RestartBudget

// connectTimeout bounds opening the connection, so a backend that is gone
// still fails fast.
const connectTimeout = 10 * time.Second

// NewDialer returns a Dialer for creds.
func NewDialer(creds Credentials) *Dialer {
	return newDialer(creds, attemptTimeout)
}

func newDialer(creds Credentials, attempt time.Duration) *Dialer {
	jar, _ := cookiejar.New(nil)
	rt := http.DefaultTransport
	if tr, ok := rt.(*http.Transport); ok {
		tr = tr.Clone()
		tr.DialContext = (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext
		rt = tr
	}
	return &Dialer{creds: creds, http: &http.Client{Jar: jar, Timeout: attempt, Transport: rt},
		slow: &http.Client{Jar: jar, Transport: rt}}
}

const maxFrame = 64 << 20

// Dial signs in if needed, mints a single-use gateway socket ticket and dials
// /api/ws the way the Hermes Webapp page does: native_dial=browser and an
// Origin naming the listener. With an Origin, Hermes sends the dial to the
// Webapp's ticket gate, never to its loopback-only native gate. onEvent gets every event notification in the order the gateway
// sent them, on the connection's reader goroutine.
func (d *Dialer) Dial(ctx context.Context, onEvent func(Event)) (*Client, error) {
	return d.dial(ctx, onEvent, readyTimeout)
}

func (d *Dialer) dial(ctx context.Context, onEvent func(Event), waitReady time.Duration) (*Client, error) {
	for attempt := 1; ; attempt++ {
		conn, err := d.dialRaw(ctx, "&"+SuccessorHintQuery+"&retry_released=1")
		if err != nil {
			return nil, err
		}
		c, err := newClient(ctx, conn, onEvent, waitReady)
		if err == nil || attempt >= maxTicketRedials || !ticketRefused(err) || ctx.Err() != nil {
			return c, err
		}
	}
}

// maxTicketRedials bounds the dials one Dial makes when the ticket is refused.
const maxTicketRedials = 3

// ticketRefused reports a socket that closed with 1008 before gateway.ready:
// a stopping Hermes gateway that held the dial forwards it to the gateway
// that took over, which does not know a ticket the old one minted and
// refuses it. A fresh ticket from the new gateway opens the socket.
func ticketRefused(err error) bool {
	return websocket.CloseStatus(err) == websocket.StatusPolicyViolation
}

// DialRaw dials the gateway socket as Dial does and returns it before
// anything is read from it, so the gateway.ready event is its first
// message. The caller owns the connection.
func (d *Dialer) DialRaw(ctx context.Context) (*websocket.Conn, error) {
	return d.dialRaw(ctx, "")
}

// dialRaw is DialRaw with query added to the socket's URL.
func (d *Dialer) dialRaw(ctx context.Context, query string) (*websocket.Conn, error) {
	ticket, err := d.ticket(ctx)
	if errors.Is(err, ErrUnauthorized) {
		if err = d.login(ctx); err != nil {
			return nil, err
		}
		ticket, err = d.ticket(ctx)
	}
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(d.creds.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("gateway url: %w", err)
	}
	origin := base.Scheme + "://" + base.Host
	conn, resp, err := websocket.Dial(ctx, WebSocketURL(d.creds.BaseURL)+"/api/ws?native_dial=browser"+query, &websocket.DialOptions{
		Subprotocols: []string{Subprotocol, TicketPrefix + ticket},
		HTTPHeader:   http.Header{"Origin": []string{origin}},
		HTTPClient:   d.ws,
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	switch {
	case err != nil && resp == nil:
		return nil, fmt.Errorf("dial gateway: %w: %w", ErrUnreachable, err)
	case err != nil && resp.StatusCode == http.StatusServiceUnavailable:
		return nil, fmt.Errorf("dial gateway: %w: %w", ErrNotReady, err)
	case err != nil:
		return nil, fmt.Errorf("dial gateway: %w", err)
	}
	if conn.Subprotocol() != Subprotocol {
		_ = conn.Close(websocket.StatusPolicyViolation, "protocol")
		return nil, ErrProtocol
	}
	conn.SetReadLimit(maxFrame)
	return conn, nil
}

// WebSocketURL turns an http or https base URL into ws or wss.
func WebSocketURL(base string) string {
	if rest, ok := strings.CutPrefix(base, "https:"); ok {
		return "wss:" + rest
	}
	if rest, ok := strings.CutPrefix(base, "http:"); ok {
		return "ws:" + rest
	}
	return base
}

// Request sends one HTTP request to the listener with the dashboard
// session, signing in again once when it is refused with 401. body may be
// nil. The caller closes the response body. A restarting gateway holds it
// and forwards it to the next one; it is never sent twice (RestartBudget).
func (d *Dialer) Request(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	return d.request(ctx, d.http, method, path, body)
}

// RequestSlow is Request with only ctx to bound it, for a request that
// may take longer than a dashboard call, such as an upload.
func (d *Dialer) RequestSlow(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	return d.request(ctx, d.slow, method, path, body)
}

func (d *Dialer) request(ctx context.Context, c *http.Client, method, path string, body []byte) (*http.Response, error) {
	resp, err := d.send(ctx, c, method, path, body)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if err := d.login(ctx); err != nil {
		return nil, err
	}
	return d.send(ctx, c, method, path, body)
}

func (d *Dialer) send(ctx context.Context, c *http.Client, method, path string, body []byte) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, d.creds.BaseURL+path, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w: %w", method, path, ErrUnreachable, err)
	}
	return resp, nil
}

func (d *Dialer) post(ctx context.Context, path string, body any) (*http.Response, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		r = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.creds.BaseURL+path, r)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return d.http.Do(req)
}

// login signs in.
func (d *Dialer) login(ctx context.Context) error {
	resp, err := d.post(ctx, "/auth/password-login", map[string]string{
		"provider": d.creds.Provider, "username": d.creds.Username, "password": d.creds.Password,
	})
	if err != nil {
		return fmt.Errorf("gateway login: %w: %w", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode == http.StatusServiceUnavailable {
		return fmt.Errorf("gateway login: %w", ErrNotReady)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: status %d", ErrUnauthorized, resp.StatusCode)
	}
	return nil
}

// ticket mints a socket ticket.
func (d *Dialer) ticket(ctx context.Context) (string, error) {
	resp, err := d.post(ctx, "/api/webapp/socket-ticket?socket=gateway", nil)
	if err != nil {
		return "", fmt.Errorf("gateway ticket: %w: %w", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusServiceUnavailable {
		_, _ = io.Copy(io.Discard, resp.Body)
		return "", fmt.Errorf("gateway ticket: %w", ErrNotReady)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		_, _ = io.Copy(io.Discard, resp.Body)
		return "", ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return "", fmt.Errorf("gateway ticket: status %d", resp.StatusCode)
	}
	var out struct {
		Ticket string `json:"ticket"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out); err != nil || out.Ticket == "" {
		return "", fmt.Errorf("gateway ticket: bad answer: %w", err)
	}
	return out.Ticket, nil
}

type frame struct {
	ID     *int64          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *RPCError       `json:"error,omitempty"`
}

type answer struct {
	result json.RawMessage
	err    error
}

// After the foreground deadline, wake the holder for a late answer. Such
// a waiter no longer has a deadline that can break a stall for younger calls.
type waiter struct {
	ch   chan answer
	wake chan<- struct{}
}

func (w waiter) deliver(a answer) {
	w.ch <- a
	if w.wake != nil {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}

// Client is one gateway WebSocket connection.
type Client struct {
	conn    *websocket.Conn
	onEvent func(Event)

	writeMu     sync.Mutex
	mu          sync.Mutex
	nextID      int64
	pending     map[int64]waiter
	done        chan struct{}
	replaced    chan struct{}
	replaceOnce sync.Once
	err         error
	// stallAfter is how long a request may wait for its answer before a
	// deadline that ends it also ends the connection (see Call).
	stallAfter time.Duration
}

const jsonRPCVersion = "2.0"
const readyTimeout = 10 * time.Second

// DefaultStallAfter is the stallAfter of a new Client.
const DefaultStallAfter = 15 * time.Second

// SetStallAfter sets how long a request may go unanswered before its
// deadline ends the connection too; 0 never ends it.
func (c *Client) SetStallAfter(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stallAfter = d
}

func newClient(ctx context.Context, conn *websocket.Conn, onEvent func(Event), waitReady time.Duration) (*Client, error) {
	c := &Client{conn: conn, onEvent: onEvent, pending: map[int64]waiter{}, done: make(chan struct{}),
		stallAfter: DefaultStallAfter, replaced: make(chan struct{})}
	readyCtx, cancel := context.WithTimeout(ctx, waitReady)
	defer cancel()
	var ready struct {
		Type    string `json:"type"`
		Payload struct {
			SessionAuthority bool `json:"session_authority"`
		} `json:"payload"`
	}
	for ready.Type != ReadyEvent {
		_, data, err := conn.Read(readyCtx)
		if err != nil {
			_ = conn.CloseNow()
			return nil, fmt.Errorf("wait for gateway.ready: %w: %w", ErrNotReady, err)
		}
		var f frame
		if json.Unmarshal(data, &f) != nil || f.Method != methodEvent {
			continue
		}
		_ = json.Unmarshal(f.Params, &ready)
	}
	if !ready.Payload.SessionAuthority {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		return nil, ErrNoAuthority
	}
	go c.read(context.WithoutCancel(ctx))
	return c, nil
}

// read runs for the life of the connection, past any request context: ctx
// carries the values of the dial's but not its cancellation.
func (c *Client) read(ctx context.Context) {
	var err error
	defer func() { c.fail(err) }()
	for {
		var data []byte
		_, data, err = c.conn.Read(ctx)
		if err != nil {
			return
		}
		if id, method, ok := serverRequest(data); ok {
			go c.decline(ctx, id, method)
			continue
		}
		var f frame
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		switch {
		case f.ID != nil && f.Method == "":
			c.mu.Lock()
			if w, ok := c.pending[*f.ID]; ok {
				delete(c.pending, *f.ID)
				a := answer{result: f.Result}
				if f.Error != nil {
					f.Error.replaced = c.replaced
					a.err = f.Error
				}
				w.deliver(a)
			}
			c.mu.Unlock()
		case f.Method == methodEvent:
			var ev Event
			if json.Unmarshal(f.Params, &ev) == nil && c.onEvent != nil {
				c.onEvent(ev)
			}
		}
	}
}

// declineTimeout bounds the write of a decline, so a stuck socket never
// holds the reader's goroutines.
const declineTimeout = 5 * time.Second

// methodEvent is the method of the gateway's event notifications.
const methodEvent = "event"

// codeMethodNotFound is JSON-RPC's "method not found".
const codeMethodNotFound = -32601

// serverRequest reports whether data is a request from the gateway to this
// client (a sudo password, a secret, a classic CLI's clarify batch), with
// its raw id and method.
func serverRequest(data []byte) (json.RawMessage, string, bool) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(data, &req) != nil || req.Method == "" || req.Method == methodEvent {
		return nil, "", false
	}
	if id := bytes.TrimSpace(req.ID); len(id) == 0 || string(id) == "null" {
		return nil, "", false
	}
	return req.ID, req.Method, true
}

// decline answers a server request the hub cannot show with an error at
// once. The gateway then stops waiting as soon as no other viewer can
// answer it, instead of holding the agent's tool call until it times out.
func (c *Client) decline(ctx context.Context, id json.RawMessage, method string) {
	msg, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   RPCError        `json:"error"`
	}{jsonRPCVersion, id, RPCError{Code: codeMethodNotFound, Message: "the hub cannot answer " + method + " requests"}})
	if err != nil {
		return
	}
	wctx, cancel := context.WithTimeout(ctx, declineTimeout)
	defer cancel()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.conn.Write(wctx, websocket.MessageText, msg)
}

func (c *Client) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.done:
		return
	default:
	}
	if websocket.CloseStatus(err) == statusTryAgainLater {
		err = fmt.Errorf("%w: %w", ErrNotReady, err)
	}
	c.err = fmt.Errorf("%w: %w", ErrClosed, err)
	for id, w := range c.pending {
		w.deliver(answer{err: c.err})
		delete(c.pending, id)
	}
	close(c.done)
	c.Replaced()
}

func (c *Client) Replaced() { c.replaceOnce.Do(func() { close(c.replaced) }) }

// Done is closed when the connection ends.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err is why the connection ended.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close ends the connection. Sessions stay owned by the gateway.
func (c *Client) Close() {
	_ = c.conn.Close(websocket.StatusNormalClosure, "")
	c.fail(ErrClosed)
}

// ReadQueueFull identifies a per-request refusal before dispatch, not a
// restarting backend. In particular it must not make Retryable true.
func ReadQueueFull(err error) bool {
	var rpc *RPCError
	if !errors.As(err, &rpc) || rpc.Code != -32000 || rpc.Message != "read_queue_full" {
		return false
	}
	var data struct {
		Reason    string `json:"reason"`
		Retryable bool   `json:"retryable"`
	}
	return json.Unmarshal(rpc.Data, &data) == nil && data.Reason == rpc.Message && data.Retryable
}

// Call sends a request and decodes its result into out (which may be nil).
// Only a refused read may be resubmitted, on the same socket and within
// the original deadline. Keep the serialized page/cursor, but use fresh IDs.
func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	return c.call(ctx, context.WithoutCancel(ctx), method, params, out)
}

// CallRead lets the caller stop waiting without closing the shared socket.
// Only the service timeout may interrupt a frame write or signal a stall:
// coder/websocket closes the connection if the write context is canceled.
func (c *Client) CallRead(caller context.Context, timeout time.Duration, method string, params, out any) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(caller), timeout)
	defer cancel()
	return c.call(ctx, caller, method, params, out)
}

func (c *Client) call(ctx, caller context.Context, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	resume, _ := params.(ResumeParams)
	switch method {
	case MethodSessionList, MethodTranscript, "session.active_list", "session.context_breakdown", "session.account_usage":
		// tui_gateway/ws.py: _WS_CONCURRENT_READ_METHODS.
	default:
		return c.callOnce(ctx, caller, method, raw, resume, out, nil)
	}
	// Five jittered waits (under 3.1s total), outside the writer and
	// pending map, so queued readers neither synchronize nor block controls.
	for delay := 50 * time.Millisecond; ; delay *= 2 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		err := c.callOnce(ctx, caller, method, raw, resume, out, nil)
		if err == nil || delay > 800*time.Millisecond || !ReadQueueFull(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", method, ctx.Err())
		case <-c.done:
			return fmt.Errorf("%s: %w", method, c.Err())
		case <-caller.Done():
			return fmt.Errorf("%s: %w", method, caller.Err())
		case <-time.After(readBackoff(delay)):
		}
	}
}

// readBackoff spreads refused readers uniformly over [delay, 2*delay).
func readBackoff(delay time.Duration) time.Duration {
	jitter, err := rand.Int(rand.Reader, big.NewInt(int64(delay)))
	if err != nil {
		return delay
	}
	return delay + time.Duration(jitter.Int64())
}

// PendingSubmitError means the frame went out but its answer is still pending.
// The holder must collect the answer with Poll or call Forget.
type PendingSubmitError struct {
	client *Client
	id     int64
	ch     <-chan answer
}

func (*PendingSubmitError) Error() string { return "prompt.submit: still awaiting admission" }

// Poll consumes the original answer if available, without blocking other chats.
func (p *PendingSubmitError) Poll() (bool, error) {
	select {
	case a := <-p.ch:
		var r Receipt
		return true, decodeAnswer(MethodPromptSubmit, a, &r)
	default:
		return false, nil
	}
}

// Forget releases the waiter when the hold expires or cannot be kept.
func (p *PendingSubmitError) Forget() {
	if p == nil {
		return
	}
	p.client.mu.Lock()
	delete(p.client.pending, p.id)
	p.client.mu.Unlock()
}

// Submit is Call for a prompt the hub can hold. Only after a successful write
// and only while the connection survives a deadline can it return *PendingSubmitError.
func (c *Client) Submit(ctx context.Context, params SubmitParams, out *Receipt, wake chan<- struct{}) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.callOnce(ctx, context.WithoutCancel(ctx), MethodPromptSubmit, raw, ResumeParams{}, out, wake)
}

// callOnce sends one frame and waits for its own answer.
//
// A Hermes gateway answers the control requests of one connection one at a
// time, in the order they came (tui_gateway/ws.py, _dispatch_loop). One
// request it does not finish holds every later one on the connection, while
// the other connections of the same gateway keep working. So when a request
// that waited stallAfter or longer runs out of time, Call ends the
// connection: every request still waiting on it fails with ErrClosed and
// ErrStalled, which callers retry on a new connection.
func (c *Client) callOnce(ctx, caller context.Context, method string, raw json.RawMessage, resume ResumeParams, out any, wake chan<- struct{}) error {
	ch := make(chan answer, 1)
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return c.err
	default:
	}
	c.nextID++
	id := c.nextID
	c.pending[id] = waiter{ch: ch}
	stallAfter := c.stallAfter
	c.mu.Unlock()
	sent := time.Now()
	msg, err := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      int64           `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}{jsonRPCVersion, id, method, raw})
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	if err = caller.Err(); err == nil {
		err = c.conn.Write(ctx, websocket.MessageText, msg)
	}
	c.writeMu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		if ctx.Err() == nil && caller.Err() == nil {
			// The peer closed the socket before the reader saw its close
			// frame: a lost connection, which a caller may retry.
			err = fmt.Errorf("%w: %w", ErrClosed, err)
		}
		return fmt.Errorf("%s: %w", method, err)
	}
	if resume.Promote != nil {
		select {
		case <-resume.Promote:
			notice, encodeErr := json.Marshal(map[string]any{"jsonrpc": jsonRPCVersion, "method": "$/prioritizeResume",
				"params": map[string]any{"session_id": resume.SessionID, "request_id": id}})
			if encodeErr == nil && ctx.Err() == nil {
				c.writeMu.Lock()
				err = c.conn.Write(ctx, websocket.MessageText, notice)
				c.writeMu.Unlock()
				if err != nil {
					c.fail(fmt.Errorf("prioritize resume: %w", err))
				}
			}
		case a := <-ch:
			return decodeAnswer(method, a, out)
		case <-ctx.Done():
		}
	}
	select {
	case a := <-ch:
		return decodeAnswer(method, a, out)
	case <-caller.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("%s: %w", method, caller.Err())
	case <-ctx.Done():
		c.mu.Lock()
		// The gateway answers one request at a time: a request that waited
		// behind an older one that is still unanswered is held by that one,
		// not stuck itself. Ending the connection for it would send the
		// older request again on a new connection, one full read of the chat
		// each time; the older request's own deadline decides.
		behind := false
		for older, w := range c.pending {
			if older < id && w.wake == nil {
				behind = true
				break
			}
		}
		waited := time.Since(sent)
		stall := stallAfter > 0 && !behind && waited >= stallAfter && errors.Is(ctx.Err(), context.DeadlineExceeded)
		if wake != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			if _, ok := c.pending[id]; !ok {
				// The reader (or fail) already delivered under this lock.
				c.mu.Unlock()
				return decodeAnswer(method, <-ch, out)
			}
			if !stall {
				c.pending[id] = waiter{ch: ch, wake: wake}
				c.mu.Unlock()
				return &PendingSubmitError{client: c, id: id, ch: ch}
			}
		}
		delete(c.pending, id)
		c.mu.Unlock()
		if stall {
			return fmt.Errorf("%s: %w", method, c.stall(method, waited))
		}
		return fmt.Errorf("%s: %w", method, ctx.Err())
	}
}

func decodeAnswer(method string, a answer, out any) error {
	if a.err != nil {
		return fmt.Errorf("%s: %w", method, a.err)
	}
	if r, ok := out.(*Receipt); ok && method == MethodPromptSubmit {
		return decodeSubmit(a.result, r)
	}
	if out != nil && len(a.result) > 0 {
		if err := json.Unmarshal(a.result, out); err != nil {
			return fmt.Errorf("%s: decode result: %w", method, err)
		}
	}
	return nil
}

// decodeSubmit checks both arms of CanonicalSubmitResult on either side of
// the caller's deadline. Decode into a fresh value so a reused receipt can't
// turn an empty reply into an acknowledgement.
func decodeSubmit(raw json.RawMessage, out *Receipt) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	var r Receipt
	if stop, ok := fields["voice_stopped"]; ok {
		if len(fields) != 1 || string(stop) != "true" {
			return ErrInvalidReceipt
		}
		r.VoiceStopped = true
	} else {
		if err := json.Unmarshal(raw, &r); err != nil || strings.TrimSpace(r.AdmissionID) == "" || r.VoiceStopped {
			return ErrInvalidReceipt
		}
		switch r.Status {
		case AdmissionQueued, AdmissionStarted, AdmissionUnknown, "terminal":
		default:
			return ErrInvalidReceipt
		}
	}
	if out != nil {
		*out = r
	}
	return nil
}

// stall ends a connection whose gateway left a request unanswered for
// waited, and returns the error every request on it gets.
func (c *Client) stall(method string, waited time.Duration) error {
	c.fail(fmt.Errorf("%w: no answer to %s in %s", ErrStalled, method, waited.Round(time.Millisecond)))
	// The close handshake may wait for a peer that is stuck too: never
	// hold the caller for it.
	go func() { _ = c.conn.Close(websocket.StatusNormalClosure, "no answer") }()
	return c.Err()
}

// ErrNoFile is a file the listener does not serve: missing, not a regular
// file, refused by its read rules, or too large.
var ErrNoFile = errors.New("the backend has no such file")

// File opens a file of the listener's server the way the Hermes Webapp
// page downloads one: POST /api/files/ticket mints a ticket bound to the
// path, and GET /api/fs/download with that ticket streams the file. Only
// ctx bounds the download. The caller closes the response body.
func (d *Dialer) File(ctx context.Context, path string) (*http.Response, error) {
	body, err := json.Marshal(map[string]string{"route": "download", "path": path})
	if err != nil {
		return nil, err
	}
	resp, err := d.Request(ctx, http.MethodPost, "/api/files/ticket", body)
	if err != nil {
		return nil, err
	}
	var out struct {
		Ticket string `json:"ticket"`
	}
	err = fileStatus(resp, "file ticket")
	if err == nil && (json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out) != nil || out.Ticket == "") {
		err = errors.New("file ticket: bad answer")
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	q := url.Values{"path": {path}, "ticket": {out.Ticket}}
	resp, err = d.send(ctx, d.slow, http.MethodGet, "/api/fs/download?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	if err := fileStatus(resp, "download"); err != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

// SeenImage opens a kept copy of an image the model saw, by its sha256 id:
// GET /api/seen-images/<id>, the thumbnail with thumb when Hermes kept one.
// The caller closes the response body. A copy Hermes does not have is
// ErrNoFile.
func (d *Dialer) SeenImage(ctx context.Context, id string, thumb bool) (*http.Response, error) {
	p := "/api/seen-images/" + url.PathEscape(id)
	if thumb {
		p += "?size=thumb"
	}
	resp, err := d.request(ctx, d.slow, http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	if err := fileStatus(resp, "seen image"); err != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

func fileStatus(resp *http.Response, what string) error {
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict,
		http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return fmt.Errorf("%s: %w: status %d", what, ErrNoFile, resp.StatusCode)
	case http.StatusServiceUnavailable:
		return fmt.Errorf("%s: %w", what, ErrNotReady)
	case http.StatusUnauthorized:
		return fmt.Errorf("%s: %w", what, ErrUnauthorized)
	}
	return fmt.Errorf("%s: status %d", what, resp.StatusCode)
}
