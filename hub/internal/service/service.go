// Package service implements hub.Service over Hermes gateway connections,
// with per-user authorization of every backend.
package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/google/uuid"
)

// Directory returns the groups a user had at their latest login.
type Directory interface {
	Groups(ctx context.Context, user string) ([]string, error)
}

// Grants returns the backends an admin gave a user in Settings > Users,
// on top of backends[].users and groups.
type Grants interface {
	Grants(ctx context.Context, user string) ([]string, error)
}

// Dialer opens gateway connections to one backend.
type Dialer interface {
	Dial(ctx context.Context, onEvent func(gateway.Event)) (*gateway.Client, error)
}

// Options tune a Service. Zero values pick the defaults.
type Options struct {
	// IdleDetach is how long a session stays subscribed with no viewer.
	IdleDetach time.Duration
	// RingSize is how many events per session the hub keeps for viewers
	// that reconnect.
	RingSize int
	// ViewerBuffer is each viewer's channel size. A viewer that falls this
	// far behind is dropped and must attach again.
	ViewerBuffer int
	// CallTimeout bounds each gateway request.
	CallTimeout time.Duration
	// LongCallTimeout bounds the requests Hermes may legitimately take long
	// to answer, session.resume of a very long chat and slash.exec, which
	// CallTimeout would cut short and send again. Default 2 minutes.
	LongCallTimeout time.Duration
	// StallAfter is how long a gateway request may go unanswered before
	// its deadline also ends the connection, so later requests go out on a
	// new one (see gateway.Client.Call). Default gateway.DefaultStallAfter.
	StallAfter time.Duration
	// Dialer builds the dialer of a backend. Default: gateway.NewDialer.
	Dialer func(config.Backend) Dialer
	Logger *slog.Logger
	// HoldTimeout is how long a prompt waits for a restarting or
	// unreachable backend before the hub gives up on it. Default 10m.
	HoldTimeout time.Duration
	// HoldRetryMin and HoldRetryMax bound the backoff between attempts to
	// send held prompts. Defaults 250ms and 5s.
	HoldRetryMin, HoldRetryMax time.Duration
	// Relay carries held-prompt events to the other replicas. Nil for a
	// single replica.
	Relay Relay
	// PDF reads attached PDFs, so the agent gets their text and first
	// pages. Nil: a PDF is a plain file.
	PDF PDFReader
	// Answers records the answers to approvals that pass through the hub,
	// so every replica can say which choice answered one. Nil: the hub
	// works every outcome out from the tool call.
	Answers hub.AnswerStore
	// SubagentLog keeps the steps of subagents and the messages users sent
	// them. Nil: the hub reads a subagent's steps from Hermes every time,
	// and they are gone once Hermes cannot read them.
	SubagentLog hub.SubagentLog
	// Commands keeps the slash commands that wait for a turn to end
	// (/compress sent while the chat runs), for every replica and across
	// restarts. Nil: each replica keeps its own in memory.
	Commands hub.CommandQueue
	// Questions keeps the questions of subagents once they are over, for
	// the chat's card after a reload. Nil: such a card is gone then.
	Questions hub.QuestionLog
	// Grants are the backends admins gave users. Nil: only the config
	// decides.
	Grants Grants
	// SteerRetry is how long a steer waits before it tries again while the
	// running turn has no agent to take it, and SteerWindow how long it
	// keeps trying. Defaults 250ms and 3s.
	SteerRetry, SteerWindow time.Duration
	// SteerSettle is how long StopAndSend waits for a stopped turn to give
	// back the steer it held.
	SteerSettle time.Duration
	// Views keeps the hub's copy of each backend's chat list and chats for
	// every replica. Nil: each replica keeps its own in memory.
	Views hub.ViewCache
	// ListFast and AttachFast are how long Sessions and Attach wait for a
	// slow backend before they answer with the hub's copy (with
	// hub.WithCached). Defaults 800ms.
	ListFast, AttachFast time.Duration
	// ListMinGap is the least time between two reads of a backend's chat
	// list from Hermes for the pages that ask (hub.WithCached): every page,
	// tab and device of every user shares one read, and a change the hub
	// hears of (a turn, a title) is read behind the answer at most this
	// late. A change the user made (hub.WithListAfter) is read before the
	// answer, at once. Default 5s.
	ListMinGap time.Duration
	// ListRefreshEvery is how often a chat list nothing marked out of date
	// is read again while pages ask for it, for the changes the hub does not
	// hear of (chats it does not follow). Default 5s.
	ListRefreshEvery time.Duration
	// ListResync is how often the chat list of a backend whose Hermes pushes
	// its changes (gateway.CapSessionsChangedIDs) is read again whole while
	// pages ask for it, in case a push was missed. Default 2m.
	ListResync time.Duration
	// DeepFor is how long a deep read of a backend's chats is reused, and
	// DeepRetry how long after a failed one the hub does not try again,
	// going on with the last good read. Defaults 30s and 15s.
	DeepFor, DeepRetry time.Duration
	// AwayNotice is how long a backend may not answer before a page is told
	// it is away. Default 60s.
	AwayNotice time.Duration
	// AwayAlarm is how long a backend may not answer before the page
	// calls it down and not restarting. Default gateway.RestartBudget.
	AwayAlarm time.Duration
	// ReconnectGrace is how long viewers of a chat stay shown as connected
	// after the backend connection drops, while the hub reconnects: a gateway
	// switchover that ends sooner goes unseen. Default 10s.
	ReconnectGrace time.Duration
}

// Service is the hub core.
type Service struct {
	// cmdRuns are the slash commands run lately, by backend, chat and ID
	// (cmdRunsMu).
	cmdRunsMu sync.Mutex
	cmdRuns   map[string]*cmdRun

	backends map[string]*backend
	order    []string
	dir      Directory
	grants   Grants
	opts     Options
	// cmds is the queue of commands that wait for a turn to end.
	cmds hub.CommandQueue
	// beforeDetach runs in an idle detach, after the session left the
	// map and before the gateway is told, for a test to open it again.
	beforeDetach func()
	log          *slog.Logger
	origin       string
	relayOut     chan []byte
	// relayPending counts relay events queued but not yet published.
	relayPending atomic.Int64
	stop         context.CancelFunc
	// saves counts the background work that uses the store; Close waits for it,
	// and none starts after it (savesMu, savesClosed).
	saves       sync.WaitGroup
	savesMu     sync.Mutex
	savesClosed bool
	// ctx ends with Close; background work of the service runs under it.
	ctx context.Context //nolint:containedctx // the service owns background work that outlives requests
	// files places attached files on devices. Nil without devices.
	files hub.SessionFiles
	// uploads counts the prompts with attachments being staged.
	uploads chan struct{}
	// notify takes the notices of every subscribed session.
	notify atomic.Pointer[func(hub.Notice)]
	// loginGrants signs sign-in grants (see SetLoginGrants).
	loginGrants atomic.Pointer[hub.LoginGrants]
	// passkeyGrants signs passkey grants (see SetPasskeyGrants).
	passkeyGrants atomic.Pointer[hub.PasskeyGrants]
	// turnErrors takes the failed turns of every subscribed session.
	turnErrors atomic.Pointer[func(TurnError)]
	// subagentLocks orders the reads of each subagent's transcript.
	subagentLocks subagentLocks
	// progress keeps listed subagents' start and tool count in memory when
	// there is no SubagentLog.
	progressMu sync.Mutex
	progress   map[hub.SubagentKey]subagentProgress
	// listWatchers are the WatchList channels.
	listWatchMu  sync.Mutex
	listWatchers map[chan struct{}]bool
	// watchKick wakes Watch at once (a pushed chat started running).
	watchKick chan struct{}
}

// SetNotify makes the service hand each notice to f. f must not block: it
// runs while a session's lock is held.
func (s *Service) SetNotify(f func(hub.Notice)) { s.notify.Store(&f) }

func (s *Service) notice(n hub.Notice) {
	if f := s.notify.Load(); f != nil {
		(*f)(n)
	}
}

var _ hub.Service = (*Service)(nil)

// New returns a Service for the configured backends.
func New(cfgs []config.Backend, dir Directory, opts Options) *Service {
	if opts.IdleDetach == 0 {
		opts.IdleDetach = 5 * time.Minute
	}
	if opts.RingSize == 0 {
		opts.RingSize = 20000
	}
	if opts.ViewerBuffer == 0 {
		opts.ViewerBuffer = 4096
	}
	if opts.CallTimeout == 0 {
		opts.CallTimeout = 30 * time.Second
	}
	if opts.LongCallTimeout == 0 {
		opts.LongCallTimeout = 2 * time.Minute
	}
	if opts.StallAfter == 0 {
		opts.StallAfter = gateway.DefaultStallAfter
	}
	if opts.Dialer == nil {
		opts.Dialer = func(b config.Backend) Dialer {
			return gateway.NewDialer(gateway.Credentials{BaseURL: b.URL, Provider: b.Provider, Username: b.Username, Password: b.Password})
		}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.HoldTimeout == 0 {
		opts.HoldTimeout = 10 * time.Minute
	}
	if opts.HoldRetryMin == 0 {
		opts.HoldRetryMin = 250 * time.Millisecond
	}
	if opts.HoldRetryMax == 0 {
		opts.HoldRetryMax = 5 * time.Second
	}
	if opts.SteerRetry == 0 {
		opts.SteerRetry = 250 * time.Millisecond
	}
	if opts.SteerSettle == 0 {
		opts.SteerSettle = 15 * time.Second
	}
	if opts.SteerWindow == 0 {
		opts.SteerWindow = 3 * time.Second
	}
	if opts.ListFast == 0 {
		opts.ListFast = defaultListFast
	}
	if opts.ListMinGap == 0 {
		opts.ListMinGap = defaultListMinGap
	}
	if opts.ListRefreshEvery == 0 {
		opts.ListRefreshEvery = defaultListRefreshEvery
	}
	if opts.ListResync == 0 {
		opts.ListResync = defaultListResync
	}
	if opts.DeepFor == 0 {
		opts.DeepFor = defaultDeepFor
	}
	if opts.DeepRetry == 0 {
		opts.DeepRetry = defaultDeepRetry
	}
	if opts.AttachFast == 0 {
		opts.AttachFast = defaultAttachFast
	}
	if opts.AwayNotice == 0 {
		opts.AwayNotice = defaultAwayNotice
	}
	if opts.ReconnectGrace == 0 {
		opts.ReconnectGrace = defaultReconnectGrace
	}
	if opts.AwayAlarm == 0 {
		opts.AwayAlarm = defaultAwayAlarm
	}
	ctx, stop := context.WithCancel(context.Background())
	s := &Service{backends: map[string]*backend{}, dir: dir, grants: opts.Grants, opts: opts, log: opts.Logger, origin: uuid.NewString(), stop: stop, ctx: ctx,
		uploads: make(chan struct{}, maxUploads), cmds: opts.Commands, watchKick: make(chan struct{}, 1)}
	if s.cmds == nil {
		s.cmds = &memCommands{}
	}
	for _, c := range cfgs {
		b := &backend{svc: s, cfg: c, dialer: opts.Dialer(c), sessions: map[string]*live{},
			log: s.log.With("backend", c.ID), held: map[string][]*heldPrompt{}, remote: map[string][]hub.HeldInput{},
			kick: make(chan struct{}, 1), sending: map[string]*sessionGate{}, obs: newObserver(time.Now())}
		s.backends[c.ID] = b
		s.order = append(s.order, c.ID)
	}
	if opts.Relay != nil {
		s.relayOut = make(chan []byte, 256)
		go s.relay(ctx, opts.Relay)
	}
	if opts.Commands != nil {
		go s.resumeCommands(ctx)
	}
	return s
}

// Close drops every gateway connection. Sessions stay owned by the gateways.
func (s *Service) Close() {
	if s.relayOut != nil {
		s.flushRelay()
	}
	s.stop()
	for _, b := range s.backends {
		b.close()
	}
	s.savesMu.Lock()
	s.savesClosed = true
	s.savesMu.Unlock()
	s.saves.Wait()
}

var errServiceClosed = errors.New("the service is closed")

// background runs f on its own goroutine, which Close waits for. It reports false,
// and does not run f, once Close has begun.
func (s *Service) background(f func()) bool {
	s.savesMu.Lock()
	if s.savesClosed {
		s.savesMu.Unlock()
		return false
	}
	s.saves.Add(1)
	s.savesMu.Unlock()
	go func() {
		defer s.saves.Done()
		f()
	}()
	return true
}

func (s *Service) allowed(ctx context.Context, user string, b *backend) (bool, error) {
	if user == "" {
		return false, nil
	}
	if b.cfg.Everyone || slices.Contains(b.cfg.Users, user) {
		return true, nil
	}
	if s.grants != nil {
		ids, err := s.grants.Grants(ctx, user)
		if err != nil {
			return false, fmt.Errorf("look up backend grants: %w", err)
		}
		if slices.Contains(ids, b.cfg.ID) {
			return true, nil
		}
	}
	if len(b.cfg.Groups) == 0 || s.dir == nil {
		return false, nil
	}
	groups, err := s.dir.Groups(ctx, user)
	if err != nil {
		return false, fmt.Errorf("look up groups: %w", err)
	}
	for _, g := range groups {
		if slices.Contains(b.cfg.Groups, g) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) backend(ctx context.Context, user, id string) (*backend, error) {
	b, ok := s.backends[id]
	if !ok {
		return nil, hub.ErrUnknownBackend
	}
	ok, err := s.allowed(ctx, user, b)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, hub.ErrForbidden
	}
	return b, nil
}

// Allowed fails with hub.ErrUnknownBackend or hub.ErrForbidden unless user
// may use the backend.
func (s *Service) Allowed(ctx context.Context, user, backendID string) error {
	_, err := s.backend(ctx, user, backendID)
	return err
}

// Backends lists the backends user may use.
func (s *Service) Backends(ctx context.Context, user string) ([]hub.Backend, error) {
	out := []hub.Backend{}
	for _, id := range s.order {
		b := s.backends[id]
		ok, err := s.allowed(ctx, user, b)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, hub.Backend{ID: b.cfg.ID, Name: b.cfg.Name})
		}
	}
	return out, nil
}

// BackendStatus is the last connection error of each of user's backends
// ("" when the last attempt worked, or while a backend that stopped
// answering, and whose chats the hub has a copy of, has been away less than
// Options.AwayNotice).
func (s *Service) BackendStatus(ctx context.Context, user string) (map[string]string, error) {
	bs, err := s.Backends(ctx, user)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, hb := range bs {
		b := s.backends[hb.ID]
		msg := b.lastError()
		if away := b.awayFor(); away > 0 && away < s.opts.AwayNotice && b.hasListed() {
			// A restart that may end any moment, while the page shows the
			// hub's copy of the chats: not worth a word yet.
			msg = ""
		}
		out[hb.ID] = msg
	}
	return out, nil
}

// Sessions lists live and stored sessions on all of user's backends, newest
// first. When a backend cannot be listed, its last list (if the hub has a
// recent one) stands in for it and the result comes with a
// *hub.UnreachableError that names it: an empty list never stands for a
// failed one.
func (s *Service) Sessions(ctx context.Context, user string) ([]hub.Session, error) {
	bs, err := s.Backends(ctx, user)
	if err != nil {
		return nil, err
	}
	var (
		mu     sync.Mutex
		out    = []hub.Session{}
		failed *hub.UnreachableError
		wg     sync.WaitGroup
	)
	fail := func() *hub.UnreachableError {
		if failed == nil {
			failed = &hub.UnreachableError{Backends: map[string]string{}, Stale: map[string]bool{}, Pending: map[string]bool{}, Down: map[string]bool{}}
		}
		return failed
	}
	cached := hub.Cached(ctx)
	for _, hb := range bs {
		b := s.backends[hb.ID]
		wg.Go(func() {
			list, slow, err := b.listFor(ctx, cached)
			if ctx.Err() != nil {
				// This waiter left; the shared list is still in flight.
				return
			}
			list = b.overlay(list)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case slow:
				// The hub's copy, while the fresh list is on its way.
				f := fail()
				f.Stale[hb.ID] = true
				if b.noticeAway() {
					f.Backends[hb.ID] = reason(gateway.ErrStalled)
					if b.alarmAway(nil) {
						f.Down[hb.ID] = true
					}
				} else {
					f.Pending[hb.ID] = true
				}
			case err != nil:
				b.log.Warn("list sessions", "error", err.Error())
				f := fail()
				if cached {
					list = b.cachedList(ctx)
				} else {
					list = b.lastList()
				}
				if list != nil {
					f.Stale[hb.ID] = true
				}
				if list != nil && cached && !b.noticeAway() {
					f.Pending[hb.ID] = true
				} else {
					f.Backends[hb.ID] = reason(err)
					if b.alarmAway(err) {
						f.Down[hb.ID] = true
					}
				}
			}
			out = append(out, list...)
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	if failed != nil {
		return out, failed
	}
	return out, nil
}

// reason is why a backend could not be listed, in words for a person.
func reason(err error) string {
	switch {
	case gateway.ReadQueueFull(err):
		return "The agent's read queue is full"
	case errors.Is(err, gateway.ErrStalled), errors.Is(err, context.DeadlineExceeded):
		return "The agent is not answering"
	case gateway.Retryable(err):
		return awayText(err, 0)
	}
	return err.Error()
}

// listWait bounds one attempt to list a backend's sessions, so a page
// waits at most about this long for a backend that stopped answering.
const listWait = 15 * time.Second

// listFor lists the backend's sessions. With cached, a list that takes
// longer than Options.ListFast is answered with the hub's copy, when it has
// one, and slow is true; the list goes on and keeps a fresh copy.
func (b *backend) listFor(ctx context.Context, cached bool) (list []hub.Session, slow bool, err error) {
	if cached {
		// The kept list first: asking for a read here made every page's,
		// tab's and device's ask a session.list trio of its own.
		if list, ok := b.keptList(ctx); ok {
			return list, false, nil
		}
	}
	c := b.sharedList(ctx)
	if !cached {
		select {
		case <-c.done:
			return slices.Clone(c.list), false, c.err
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
	t := time.NewTimer(b.svc.opts.ListFast)
	defer t.Stop()
	select {
	case <-c.done:
		return slices.Clone(c.list), false, c.err
	case <-ctx.Done():
		return nil, false, ctx.Err()
	case <-t.C:
	}
	if list := b.cachedList(ctx); list != nil {
		b.markAway()
		return list, true, nil
	}
	select {
	case <-c.done:
		return slices.Clone(c.list), false, c.err
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

// listRetry is list, tried once more on a new connection when the first
// try ended the old one because the gateway stopped answering on it.
func (b *backend) listRetry(ctx context.Context) ([]hub.Session, error) {
	list, err := b.list(ctx)
	if errors.Is(err, gateway.ErrStalled) && ctx.Err() == nil {
		b.log.Info("gateway stopped answering, listing again on a new connection", "error", err.Error())
		list, err = b.list(ctx)
	}
	// A full queue is an answer, not a connection failure. The failed
	// read still returns its error and leaves any previous list untouched.
	if err != nil && !gateway.ReadQueueFull(err) {
		b.setListErr(reason(err))
		if gateway.Retryable(err) || errors.Is(err, gateway.ErrStalled) || errors.Is(err, context.DeadlineExceeded) {
			b.markAway()
		}
	} else {
		b.setListErr("")
		b.markBack()
	}
	return list, err
}

func (b *backend) setListErr(msg string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.listErr = msg
}

// NewSession starts a session on a backend and subscribes the hub to it.
func (s *Service) NewSession(ctx context.Context, user, backendID string) (hub.Session, error) {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return hub.Session{}, err
	}
	return b.create(ctx, b.cfg.CWD, "")
}

// NewSessionAt starts a session whose tools run in cwd on the backend's
// server and whose row records rowCWD, as for a session that runs on a
// device: cwd is the device plugin's placeholder and rowCWD the device
// directory.
func (s *Service) NewSessionAt(ctx context.Context, user, backendID, cwd, rowCWD string) (hub.Session, error) {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return hub.Session{}, err
	}
	return b.create(ctx, cwd, rowCWD)
}

// Attach streams a session's events. See hub.Service.
func (s *Service) Attach(ctx context.Context, user, backendID, sessionID string, sinceSeq int64) (<-chan hub.Event, func(), error) {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return nil, nil, err
	}
	res := make(chan attached, 1)
	if !s.background(func() {
		ls, offline, err := b.attachable(ctx, sessionID)
		res <- attached{ls: ls, offline: offline, err: err}
	}) {
		return nil, nil, errServiceClosed
	}
	var r attached
	if hub.Cached(ctx) && sinceSeq == 0 && !b.isLive(sessionID) {
		// A chat the hub does not follow now opens from Hermes: a resume
		// and a transcript, hundreds of milliseconds for a big chat. The
		// page gets the hub's copy at once and the chat as Hermes has it
		// after.
		if data := b.cachedSnapshot(ctx, sessionID); data != nil {
			ch, stop := s.attachLater(ctx, b, sinceSeq, data, res)
			return ch, stop, nil
		}
	}
	if hub.Cached(ctx) && sinceSeq == 0 {
		// A page that opens the chat: while the backend is slow to answer
		// it shows the hub's copy, and the chat as it is when it answers.
		t := time.NewTimer(s.opts.AttachFast)
		select {
		case r = <-res:
		case <-t.C:
			b.markAway()
			if known := b.known(sessionID); known != nil {
				go release(res)
				r = attached{ls: known, offline: true}
			} else if data := b.cachedSnapshot(ctx, sessionID); data != nil {
				ch, stop := s.attachLater(ctx, b, sinceSeq, data, res)
				return ch, stop, nil
			} else {
				r = <-res
			}
		}
		t.Stop()
	} else {
		r = <-res
	}
	ls, offline, err := r.ls, r.offline, r.err
	if err != nil {
		return nil, nil, refusal(err)
	}
	var ch <-chan hub.Event
	var cancel func()
	resumed := false
	if from := hub.ResumeFrom(ctx); sinceSeq == 0 && !from.IsZero() && !offline {
		ch, cancel, resumed = ls.attachAfter(from)
	}
	if !resumed {
		ch, cancel = ls.attach(sinceSeq, hub.Parked(ctx))
	}
	if offline {
		// Tell the viewer only once the backend has been away a while; a
		// restart that ends sooner goes unseen.
		if b.noticeAway() {
			ls.status(false)
		}
		b.retry()
	}
	ls.unpin()
	go func() {
		<-ctx.Done()
		cancel()
	}()
	return ch, cancel, nil
}

// Prompt submits text as the next turn of a session. When the backend is
// restarting or cannot be reached, it holds the prompt and sends it, under
// the same submission ID, once the backend is back. A prompt behind held
// ones is held too, to keep their order. Attachments need the backend: a
// prompt with files is refused while it is away. A slash command runs
// through slash.exec (see command). With hub.WithSteer, a prompt that
// queues behind the running turn is handed to that turn (see steer). Hermes
// steers text only, so such a prompt's files are saved where the tools read
// them and named in its text, and no image goes to the model inline.
func (s *Service) Prompt(ctx context.Context, user, backendID, sessionID, text string, files ...hub.Attachment) (hub.PromptResult, error) {
	if err := hub.CheckAttachments(files); err != nil {
		return hub.PromptResult{}, err
	}
	if len(files) > 0 && strings.HasPrefix(strings.TrimSpace(text), "/") {
		return hub.PromptResult{}, fmt.Errorf("%w: Send a slash command without attachments", hub.ErrAttachment)
	}
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return hub.PromptResult{}, err
	}
	id := hub.SubmissionID(ctx)
	if id == "" {
		id = hub.NewSubmissionID()
	}
	if _, _, ok := hub.SlashCommand(text); ok {
		return s.command(ctx, b, user, sessionID, id, text)
	}
	release := b.gate(sessionID)
	res, receipt, err := s.promptLocked(ctx, b, user, sessionID, id, text, files)
	release()
	if err != nil || !hub.Steer(ctx) || res.Held || (receipt.Status != gateway.AdmissionQueued && receipt.Status != gateway.AdmissionStarted) {
		return res, err
	}
	res.Steered = b.steerOrFind(context.WithoutCancel(ctx), sessionID, receipt)
	return res, nil
}

// promptLocked is Prompt with the session's gate held. The receipt is the
// gateway's answer to a direct submit; it is empty for a held prompt.
func (s *Service) promptLocked(ctx context.Context, b *backend, user, sessionID, id, text string,
	files []hub.Attachment) (hub.PromptResult, gateway.Receipt, error) {
	if b.isDraining() {
		return hub.PromptResult{}, gateway.Receipt{}, hub.ErrShuttingDown
	}
	if b.heldCount(sessionID) > 0 {
		if len(files) == 0 {
			res, err := b.hold(user, sessionID, id, text, nil, nil, hiddenKind(ctx))
			return res, gateway.Receipt{}, err
		}
		// Files are staged on the backend, so a prompt with them cannot be
		// held: it waits for the held prompts ahead of it to go out, as it
		// waits for the backend while it restarts (stageWaiting).
		if !b.waitHeld(ctx, sessionID) {
			return hub.PromptResult{}, gateway.Receipt{}, errAway
		}
	}
	var (
		atts   []gateway.Attachment
		notice string
		err    error
	)
	// The page that sent the prompt may be gone by now, and its retry finds
	// the work done: staging and the submit run to their end whatever the
	// request does, and a retry under the same ID reuses the staging.
	ctx = context.WithoutCancel(ctx)
	if len(files) > 0 {
		digest := stagedDigest(text, files)
		if st, ok := b.staged.get(sessionID, id, digest); ok {
			text, atts, notice = st.text, st.atts, st.notice
		} else {
			text, atts, notice, err = b.stageWaiting(ctx, user, sessionID, text, files, !hub.Steer(ctx))
			if err != nil {
				return hub.PromptResult{}, gateway.Receipt{}, err
			}
			b.staged.put(sessionID, id, stagedPrompt{text: text, atts: atts, notice: notice, digest: digest})
		}
	}
	receipt, err := b.submit(ctx, sessionID, id, text, atts, hiddenKind(ctx))
	if err == nil {
		return hub.PromptResult{ID: id, Notice: notice}, receipt, nil
	}
	var pending *gateway.PendingSubmitError
	if !errors.As(err, &pending) && !gateway.Retryable(err) {
		return hub.PromptResult{}, gateway.Receipt{}, refusal(err)
	}
	b.log.Info("holding a prompt", "session", sessionID, "error", err.Error())
	res, err := b.hold(user, sessionID, id, text, atts, err, hiddenKind(ctx))
	res.Notice = notice
	return res, gateway.Receipt{}, err
}

// waitHeld waits up to readRestartWait for a session's held prompts to be
// sent, and reports whether they were.
func (b *backend) waitHeld(ctx context.Context, sessionID string) bool {
	deadline := time.Now().Add(readRestartWait)
	for b.heldCount(sessionID) > 0 {
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(250 * time.Millisecond):
		}
	}
	return true
}

type inputResumeKey struct{}

// submit sends one prompt.submit. Hermes answers a repeated submission ID
// with the admission it already has, so a retry never runs a prompt twice.
func (b *backend) submit(ctx context.Context, sessionID, id, text string, atts []gateway.Attachment, displayKind string) (gateway.Receipt, error) {
	return retryReleased(ctx, func() (gateway.Receipt, error) { return b.submitOnce(ctx, sessionID, id, text, atts, displayKind) })
}

func (b *backend) submitOnce(ctx context.Context, sessionID, id, text string, atts []gateway.Attachment, displayKind string) (gateway.Receipt, error) {
	ctx = context.WithValue(ctx, inputResumeKey{}, true)
	ls, err := b.session(ctx, sessionID)
	if err != nil {
		return gateway.Receipt{}, err
	}
	defer ls.unpin()
	c, err := b.ensure(ctx, ls)
	if err != nil {
		return gateway.Receipt{}, err
	}
	// A resume or staging may have overlapped shutdown. Do not start a
	// new submit once drain has returned the input to its owner.
	if b.isDraining() {
		return gateway.Receipt{}, hub.ErrShuttingDown
	}
	cctx, cancel := b.timeout(ctx)
	defer cancel()
	var receipt gateway.Receipt
	err = c.Submit(cctx,
		gateway.SubmitParams{SessionID: ls.id, Text: text, SubmissionID: id, Attachments: atts, DisplayKind: displayKind}, &receipt, b.kick)
	return receipt, submitError(err)
}

// submitError applies only to prompt.submit, not the preceding session
// setup. A disconnect can lose a receipt but still permits same-ID replay.
func submitError(err error) error {
	if errors.Is(err, gateway.ErrInvalidReceipt) {
		return hub.ErrDeliveryUnknown
	}
	if errors.Is(err, gateway.ErrClosed) {
		return fmt.Errorf("%w: %w", hub.ErrDeliveryUnknown, err)
	}
	return err
}

// Interrupt stops the session's running turn.
func (s *Service) Interrupt(ctx context.Context, user, backendID, sessionID string) ([]hub.Withdrawn, error) {
	return s.interrupt(ctx, user, backendID, sessionID, true)
}

// interrupt stops the turn. repair adds to the answer each queued message the
// hub knew that the gateway's answer lacks, taken off the queue here: a Stop a
// gateway forwards to the one before it (a carried turn) lists nothing and
// leaves its queue, so the message would run after the Stop and be lost to
// the user's message box.
func (s *Service) interrupt(ctx context.Context, user, backendID, sessionID string, repair bool) ([]hub.Withdrawn, error) {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return nil, err
	}
	ls, err := b.session(ctx, sessionID)
	if err != nil {
		return nil, refusal(err)
	}
	defer ls.unpin()
	ls.mu.Lock()
	gen := ls.generation
	var known []gateway.PendingAdmission
	if repair {
		for _, p := range ls.inputs {
			if p.Status == gateway.AdmissionQueued && p.Text != "" && gateway.Producer(p.InputID) == "" {
				known = append(known, p)
			}
		}
	}
	ls.mu.Unlock()
	slices.SortFunc(known, func(x, y gateway.PendingAdmission) int { return cmp.Compare(x.Sequence, y.Sequence) })
	var res gateway.StopResult
	if err := b.call(ctx, ls, gateway.MethodInterrupt, gateway.InterruptParams{SessionID: ls.id, ExecutionGeneration: gen}, &res); err != nil {
		return nil, err
	}
	out := make([]hub.Withdrawn, 0, len(res.Withdrawn))
	got := map[string]bool{}
	for _, w := range res.Withdrawn {
		out = append(out, hub.Withdrawn{Kind: w.Kind, ID: w.AdmissionID, SubmissionID: w.SubmissionID, Text: w.Text})
		got[w.AdmissionID] = true
	}
	for _, p := range known {
		if got[p.AdmissionID] {
			continue
		}
		// The gateway did not take it back: cancel it here. One that started
		// already refuses, and stays the turn's message.
		if err := b.call(ctx, ls, gateway.MethodPromptCancel, gateway.AdmissionParams{SessionID: ls.id, AdmissionID: p.AdmissionID}, nil); err != nil {
			continue
		}
		out = append(out, hub.Withdrawn{Kind: gateway.AdmissionQueued, ID: p.AdmissionID, SubmissionID: p.InputID, Text: p.Text})
	}
	return out, nil
}

// RespondApproval answers a pending approval: allow runs it once, deny
// refuses it.
func (s *Service) RespondApproval(ctx context.Context, user, backendID, sessionID, approvalID string, allow bool) error {
	choice := gateway.ChoiceDeny
	if allow {
		choice = gateway.ChoiceOnce
	}
	return s.AnswerPrompt(ctx, user, backendID, sessionID, approvalID, hub.Answer{Choice: choice})
}

// PendingPrompt returns a prompt of the session that still waits for an
// answer.
func (s *Service) PendingPrompt(ctx context.Context, user, backendID, sessionID, promptID string) (hub.PromptInfo, error) {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return hub.PromptInfo{}, err
	}
	ls, err := b.session(ctx, sessionID)
	if err != nil {
		return hub.PromptInfo{}, refusal(err)
	}
	defer ls.unpin()
	ls.mu.Lock()
	p, ok := ls.prompts[promptID]
	ls.mu.Unlock()
	if !ok {
		return hub.PromptInfo{}, hub.ErrUnknownApproval
	}
	return promptInfo(p), nil
}

// PendingPrompts lists the prompts the session waits on, as the chat list
// counts them.
func (s *Service) PendingPrompts(ctx context.Context, user, backendID, sessionID string) ([]json.RawMessage, error) {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return nil, err
	}
	ls, err := b.session(ctx, sessionID)
	if err != nil {
		return nil, refusal(err)
	}
	defer ls.unpin()
	ls.mu.Lock()
	ids := slices.Sorted(maps.Keys(ls.prompts))
	out := make([]json.RawMessage, 0, len(ids))
	for _, id := range ids {
		if raw, err := json.Marshal(ls.prompts[id]); err == nil {
			out = append(out, raw)
		}
	}
	ls.mu.Unlock()
	return out, nil
}

// refetchPrompt asks the gateway for the session's prompts and adds the
// ones the hub lacks (announced, as addPrompts does), then returns
// promptID if the hub holds it now.
func (b *backend) refetchPrompt(ctx context.Context, ls *live, promptID string) (gateway.Prompt, bool) {
	c, err := b.ensure(ctx, ls)
	if err != nil {
		return gateway.Prompt{}, false
	}
	var snap gateway.Snapshot
	if err := b.call(ctx, ls, gateway.MethodSessionResume, b.resumeParams(ctx, c, ls.id), &snap); err != nil {
		return gateway.Prompt{}, false
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.addPrompts(snap.Prompts)
	p, ok := ls.prompts[promptID]
	return p, ok
}

// maxAnswer is the longest answer the gateway takes.
const maxAnswer = 16384

// AnswerPrompt answers a pending approval with one of its choices, or a
// question with text, picked choices or a skip.
func (s *Service) AnswerPrompt(ctx context.Context, user, backendID, sessionID, promptID string, a hub.Answer) error {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return err
	}
	ls, err := b.session(ctx, sessionID)
	if err != nil {
		return refusal(err)
	}
	defer ls.unpin()
	ls.mu.Lock()
	p, ok := ls.prompts[promptID]
	title := ls.title
	ls.mu.Unlock()
	if !ok {
		// The hub may lack a prompt the gateway holds (a gateway that took
		// over a carried turn lists it later, with no event): ask the
		// gateway before refusing, and let it decide.
		p, ok = b.refetchPrompt(ctx, ls, promptID)
	}
	if !ok {
		return hub.ErrUnknownApproval
	}
	if a.Method != "" && (p.Kind != gateway.PromptApproval || p.LoginGrant == nil) {
		return fmt.Errorf("%w: only a sign-in card takes a method", hub.ErrBadValue)
	}
	var (
		method string
		params any
	)
	switch p.Kind {
	case gateway.PromptApproval:
		if !slices.Contains(p.Choices, a.Choice) {
			return fmt.Errorf("%w: this approval does not offer %q", hub.ErrBadValue, a.Choice)
		}
		if p.LoginGrant != nil {
			if err := s.answerLoginGrant(ctx, user, backendID, sessionID, title, p, a); err != nil {
				return err
			}
		}
		if p.PasskeyGrant != nil {
			if err := s.answerPasskeyGrant(ctx, user, backendID, sessionID, title, p, a); err != nil {
				return err
			}
		}
		method, params = gateway.MethodApproval, gateway.ApprovalParams{SessionID: ls.id, ExecutionGeneration: p.ExecutionGeneration,
			PromptID: p.PromptID, Choice: a.Choice}
	case gateway.PromptClarify:
		answer, err := clarifyAnswer(p, a)
		if err != nil {
			return err
		}
		method, params = gateway.MethodClarify, gateway.ClarifyParams{SessionID: ls.id, ExecutionGeneration: p.ExecutionGeneration,
			PromptID: p.PromptID, Answer: answer, Via: b.clarifyVia(ctx, ls)}
	default:
		return hub.ErrUnknownApproval
	}
	answer := hub.PromptAnswer{Choice: a.Choice, Via: hub.AnsweredVia(ctx)}
	recorded := p.Kind == gateway.PromptApproval && s.recordAnswer(ctx, backendID, promptID, answer)
	var res struct {
		Status string `json:"status"`
	}
	err = b.call(ctx, ls, method, params, &res)
	var rpcErr *gateway.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Message == gateway.ReasonStaleGeneration {
		// Hermes restarted since it asked: the prompt is dead and no answer
		// can reach it. Keeping it would keep the chat's badge for a card
		// that cannot work.
		if recorded {
			s.forgetAnswer(ctx, backendID, promptID, answer)
		}
		ls.mu.Lock()
		if _, ok := ls.prompts[promptID]; ok {
			ls.lostPrompts([]string{promptID})
		}
		ls.mu.Unlock()
		return hub.ErrUnknownApproval
	}
	resolved := err == nil && res.Status == "already_resolved"
	if (err != nil || resolved) && recorded {
		s.forgetAnswer(ctx, backendID, promptID, answer)
	}
	if resolved {
		ls.mu.Lock()
		ls.settled(promptID)
		ls.mu.Unlock()
		return hub.ErrUnknownApproval
	}
	return err
}

// answerTimeout bounds recording an answer, so a slow store does not hold
// up the answer for long.
const answerTimeout = 2 * time.Second

// recordAnswer records an answer before it goes to Hermes, so the replica
// that sees the approval settle can tell which choice answered it. It
// reports whether it recorded this one: false also when the approval
// already had an answer.
func (s *Service) recordAnswer(ctx context.Context, backendID, promptID string, a hub.PromptAnswer) bool {
	if s.opts.Answers == nil {
		return false
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
	defer cancel()
	recorded, err := s.opts.Answers.RecordAnswer(cctx, backendID, promptID, a)
	if err != nil {
		s.log.Warn("Failed to record an approval's answer", "backend", backendID, "error", err.Error())
	}
	return recorded
}

// forgetAnswer drops a recorded answer that Hermes did not take.
func (s *Service) forgetAnswer(ctx context.Context, backendID, promptID string, a hub.PromptAnswer) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
	defer cancel()
	if err := s.opts.Answers.ForgetAnswer(cctx, backendID, promptID, a); err != nil {
		s.log.Warn("Failed to forget an approval's answer", "backend", backendID, "error", err.Error())
	}
}

// clarifyVia is where an answer given with ctx comes from, for the Hermes
// that keeps it with the answer: "" for one that does not take it.
func (b *backend) clarifyVia(ctx context.Context, ls *live) string {
	c, err := b.ensure(ctx, ls)
	if err != nil || !b.capable(ctx, c, gateway.CapClarifyCard) {
		return ""
	}
	return hub.AnsweredVia(ctx)
}

// clarifyAnswer is the answer clarify.respond takes for a: "" to skip, a
// JSON array of labels for picks, or the text. A multi-select question also
// takes typed text with its picks (its Other row): the text is one more
// entry of the array.
func clarifyAnswer(p gateway.Prompt, a hub.Answer) (string, error) {
	switch {
	case a.Skip:
		return "", nil
	case len(a.Picks) > 0 && strings.TrimSpace(a.Text) != "" && p.MultiSelect:
		picks := append([]string(nil), a.Picks...)
		for _, pick := range picks {
			if !slices.Contains(p.Choices, pick) {
				return "", fmt.Errorf("%w: that is not one of the answers", hub.ErrBadValue)
			}
		}
		text := strings.TrimSpace(a.Text)
		if len(text) > maxAnswer {
			return "", fmt.Errorf("%w: the answer is too long", hub.ErrBadValue)
		}
		out, err := json.Marshal(append(picks, text))
		if err != nil {
			return "", err
		}
		return string(out), nil
	case len(a.Picks) > 0:
		if !p.MultiSelect && len(a.Picks) > 1 {
			return "", fmt.Errorf("%w: pick one answer", hub.ErrBadValue)
		}
		for _, pick := range a.Picks {
			if !slices.Contains(p.Choices, pick) {
				return "", fmt.Errorf("%w: that is not one of the answers", hub.ErrBadValue)
			}
		}
		if !p.MultiSelect {
			return a.Picks[0], nil
		}
		out, err := json.Marshal(a.Picks)
		if err != nil {
			return "", err
		}
		return string(out), nil
	}
	text := strings.TrimSpace(a.Text)
	if text == "" {
		return "", fmt.Errorf("%w: the answer is empty", hub.ErrBadValue)
	}
	if len(text) > maxAnswer {
		return "", fmt.Errorf("%w: the answer is too long", hub.ErrBadValue)
	}
	return text, nil
}

// CancelInput drops a queued input before it runs.
func (s *Service) CancelInput(ctx context.Context, user, backendID, sessionID, inputID string) error {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return err
	}
	// A slash command the hub holds for the end of the turn is taken back
	// as a message is; one that runs already stays.
	if ok, err := s.cancelCommand(ctx, b, sessionID, inputID); err != nil {
		return refusal(err)
	} else if ok {
		return nil
	}
	return s.input(ctx, user, backendID, sessionID, inputID, gateway.AdmissionQueued, func(ls *live, _ gateway.PendingAdmission) (string, any) {
		return gateway.MethodPromptCancel, gateway.AdmissionParams{SessionID: ls.id, AdmissionID: inputID}
	})
}

// DismissLost resolves an input whose turn a backend restart cut off. The
// gateway never re-runs it; the inputs queued after it then run in order.
func (s *Service) DismissLost(ctx context.Context, user, backendID, sessionID, inputID string) error {
	return s.input(ctx, user, backendID, sessionID, inputID, gateway.AdmissionUnknown, func(ls *live, p gateway.PendingAdmission) (string, any) {
		var gen int64
		if p.ExecutionGeneration != nil {
			gen = *p.ExecutionGeneration
		}
		return gateway.MethodResolveLost, gateway.ResolveLostParams{SessionID: ls.id, AdmissionID: inputID, ExecutionGeneration: gen}
	})
}

// input runs one call on a pending input in the given status, then takes a
// fresh snapshot so every viewer sees the new pending list.
func (s *Service) input(ctx context.Context, user, backendID, sessionID, inputID, status string,
	req func(*live, gateway.PendingAdmission) (string, any)) error {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return err
	}
	ls, err := b.session(ctx, sessionID)
	if err != nil {
		return refusal(err)
	}
	defer ls.unpin()
	ls.mu.Lock()
	p, ok := ls.inputs[inputID]
	ls.mu.Unlock()
	if !ok || p.Status != status {
		return hub.ErrUnknownInput
	}
	method, params := req(ls, p)
	if err := b.call(ctx, ls, method, params, nil); err != nil {
		return err
	}
	ls.mu.Lock()
	ls.resnapshotLocked()
	ls.mu.Unlock()
	return nil
}

type backend struct {
	// resumes are the backoffs of resumes Hermes did not answer in time, by
	// session. They outlive the live session, which a failed resume removes
	// from the map (resumeMu).
	resumeMu sync.Mutex
	resumes  map[string]*resumeBackoff
	svc      *Service
	cfg      config.Backend
	dialer   Dialer
	log      *slog.Logger

	dialMu             sync.Mutex
	mu                 sync.Mutex
	client             *gateway.Client
	lastErr            string
	execSuccessor      gateway.SuccessorReady
	execChanged        chan struct{}
	execSuccessorUntil time.Time
	// handed are the connections whose gateway handed over to the next
	// one (see handover): a session on one moves without a new snapshot.
	handed map[*gateway.Client]bool
	// listErr is why the last session list failed, "" when it worked.
	listErr  string
	sessions map[string]*live
	closed   bool
	retrying bool
	// awaySince is when the backend stopped answering, zero while it
	// answers (see markAway).
	awaySince time.Time

	// staged remembers the staging of prompts with attachments by submission
	// ID (see stagedCache).
	staged stagedCache

	// holdMu guards the held prompts. It is taken before ls.mu, never
	// after, and events about held prompts are sent while it is held.
	holdMu   sync.Mutex
	held     map[string][]*heldPrompt
	remote   map[string][]hub.HeldInput
	flushing bool
	draining bool
	kick     chan struct{}

	// gateMu guards sending: a gate per session that orders direct
	// submits with the check for held prompts.
	gateMu  sync.Mutex
	sending map[string]*sessionGate

	// obs keeps what the backend's usage events said.
	obs *observer

	cmdMu      sync.Mutex
	cmdCatalog gateway.CatalogResult
	cmds       []hub.Command

	// listMu guards the last session list that worked, served while the
	// backend restarts, the copy of it in the store (listSaved) and the
	// list in flight.
	listMu   sync.Mutex
	listed   []hub.Session
	listedAt time.Time
	// deep is the last deep read (see deepList), guarded by deepMu.
	deepMu    sync.Mutex
	deep      []hub.Session
	deepAt    time.Time
	deepErr   error
	deepErrAt time.Time
	deepSaved []byte
	// noIDLookup is set once Hermes refuses session.list's session_ids.
	noIDLookup atomic.Bool
	// olderFound holds the chats the last lookup by id found, olderAsked the ids it asked for (see
	// lookupByID), guarded by olderMu.
	olderMu    sync.Mutex
	olderFound map[string]hub.Session
	olderAsked map[string]bool
	olderAt    time.Time
	olderErr   error
	olderErrAt time.Time
	olderSaved []byte
	// olderRead is the lookup in flight and olderStored says the store's
	// copy was merged in, both guarded by olderMu; deepBusy is a deep read
	// in flight (closed when it ends), guarded by deepMu.
	olderRead   *olderCall
	olderStored bool
	deepRead    *deepCall
	// listTouched is when a chat's turn started or ended or its title
	// changed: a list from before it is out of date.
	listTouched time.Time
	listSaved   []byte
	listing     *listCall
	// listReadFrom is when the read that gave listed began: a touch or a
	// change of the user's after it may be missing from it. listStarted is
	// when the last read began and listArmed that a read waits for
	// Options.ListMinGap to pass since (refreshList); guarded by listMu.
	listReadFrom time.Time
	listStarted  time.Time
	listArmed    bool

	// snapMu guards snaps, the newest rows of each chat as it last opened.
	snapMu sync.Mutex
	snaps  map[string]viewCopy

	// push is what the backend's Hermes pushed about its chat list.
	push pushState
	// acts are the WatchActivity channels of its chats.
	acts actWatchers
	// paused is Hermes's switch for new subagents as last read at pausedAt.
	pausedMu sync.Mutex
	paused   bool
	pausedAt time.Time

	// capsMu guards caps, what runtime.describe listed on capsOf.
	capsMu sync.Mutex
	capsOf *gateway.Client
	caps   []string
}

// listStaleAfter bounds how old a session list may be to stand in for a
// backend that cannot be listed.
const listStaleAfter = 15 * time.Minute

// lastList is the last session list that worked when it is recent; else
// nil.
// How long the hub answers the chat list from its last one. A page asks for
// the list on every open and switch; reading it from Hermes each time made
// each of those wait for three session.list calls.
const listServeFor = 30 * time.Second

// keptList is the last list, when it is recent and the user changed
// nothing since its read began (hub.ListAfter). A list a turn or a title
// marked out of date (touchList), or older than Options.ListRefreshEvery, is
// still answered, and read again behind the answer no sooner than
// Options.ListMinGap after the last read (refreshList): one read serves every
// page that asks, and a page hears of a change through its stream
// (sessions.changed). Only a backend whose connection is up is answered so.
func (b *backend) keptList(ctx context.Context) ([]hub.Session, bool) {
	b.mu.Lock()
	up := alive(b.client) && b.awaySince.IsZero()
	b.mu.Unlock()
	if !up {
		// A backend that went away is listed as before: from Hermes, or
		// from the hub's copy marked as such.
		return nil, false
	}
	b.listMu.Lock()
	list, at, from, touched := slices.Clone(b.listed), b.listedAt, b.listReadFrom, b.listTouched
	b.listMu.Unlock()
	age := time.Since(at)
	pushed := b.pushing()
	serveFor := listServeFor
	if pushed {
		// Hermes says what moves: the list is kept up to date from its words.
		serveFor = pushServeFor
	}
	if list == nil || age >= serveFor || !from.After(hub.ListAfter(ctx)) {
		return nil, false
	}
	switch {
	case pushed && age >= b.svc.opts.ListResync:
		b.refreshList(ctx)
	case !pushed && (!from.After(touched) || age >= b.svc.opts.ListRefreshEvery):
		b.refreshList(ctx)
	}
	return list, true
}

// refreshList reads the list again behind the answers: now when the last
// read began Options.ListMinGap ago or more, else once that gap has passed.
// Nothing when a read is in flight or waits already.
func (b *backend) refreshList(ctx context.Context) {
	b.listMu.Lock()
	defer b.listMu.Unlock()
	if b.listing != nil || b.listArmed {
		return
	}
	wait := b.svc.opts.ListMinGap - time.Since(b.listStarted)
	if wait <= 0 {
		b.startListLocked(ctx)
		return
	}
	b.listArmed = true
	ctx = context.WithoutCancel(ctx)
	time.AfterFunc(wait, func() {
		closed := b.isClosed()
		b.listMu.Lock()
		defer b.listMu.Unlock()
		b.listArmed = false
		if b.listing == nil && !closed {
			b.startListLocked(ctx)
		}
	})
}

// touchList marks the last list out of date, and tells the pages it may
// have changed.
func (b *backend) touchList() {
	b.listMu.Lock()
	b.listTouched = time.Now()
	b.listMu.Unlock()
	b.svc.listChanged()
}

func (b *backend) lastList() []hub.Session {
	b.listMu.Lock()
	defer b.listMu.Unlock()
	if b.listed == nil || time.Since(b.listedAt) > listStaleAfter {
		return nil
	}
	return slices.Clone(b.listed)
}

type sessionGate struct {
	mu   sync.Mutex
	refs int
}

// gate serializes direct submits to one session, so a prompt that is held
// after a slow failure stays ahead of the prompts sent after it. The
// returned func releases the gate.
func (b *backend) gate(sessionID string) func() {
	b.gateMu.Lock()
	g := b.sending[sessionID]
	if g == nil {
		g = &sessionGate{}
		b.sending[sessionID] = g
	}
	g.refs++
	b.gateMu.Unlock()
	g.mu.Lock()
	return func() {
		g.mu.Unlock()
		b.gateMu.Lock()
		g.refs--
		if g.refs == 0 {
			delete(b.sending, sessionID)
		}
		b.gateMu.Unlock()
	}
}

func (b *backend) lastError() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.lastErr == "" {
		return b.listErr
	}
	return b.lastErr
}

func (b *backend) isClosed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed
}

func (b *backend) close() {
	b.mu.Lock()
	b.closed = true
	c := b.client
	b.client = nil
	b.mu.Unlock()
	if c != nil {
		c.Close()
	}
	b.wake()
}

// longTimeout bounds a request Hermes may take long to answer, as the resume
// of a very long chat: CallTimeout would cut it off and send it again.
func (b *backend) longTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), max(b.svc.opts.LongCallTimeout, b.svc.opts.CallTimeout))
}

// b0 is the wait an error reports, which the callers of awayText do not
// know here: the long bound.
type resumeBackoff struct {
	err   error
	retry time.Time
	fails int
}

// resumeBackoff is the error to give a viewer instead of a new resume, while
// the backoff of the session's last failed resume runs; nil when none runs.
func (b *backend) resumeBackoff(id string) error {
	b.resumeMu.Lock()
	defer b.resumeMu.Unlock()
	if r := b.resumes[id]; r != nil && r.err != nil && time.Now().Before(r.retry) {
		return r.err
	}
	return nil
}

// noteResume records how a resume went and returns the error to report: an
// answer clears the backoff, a timeout or a stall starts or doubles it (2 s up
// to 30 s) and is reported as a timeout, never as a lost connection a caller
// would retry at once.
func (b *backend) noteResume(id string, err error) error {
	b.resumeMu.Lock()
	defer b.resumeMu.Unlock()
	if err == nil {
		delete(b.resumes, id)
		return nil
	}
	if !errors.Is(err, gateway.ErrStalled) && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if b.resumes == nil {
		b.resumes = map[string]*resumeBackoff{}
	}
	r := b.resumes[id]
	if r == nil {
		r = &resumeBackoff{}
		b.resumes[id] = r
	}
	r.fails++
	r.err = fmt.Errorf("session.resume: %s: %w", awayText(err, 0), context.DeadlineExceeded)
	r.retry = time.Now().Add(min(time.Second<<min(r.fails, 5), 30*time.Second))
	return r.err
}

// awayText says why Hermes could not take a request, in words for a person.
// It names a restart only when the hub knows of one: a gateway that is not
// ready or drains, or one that closed its socket to restart. wait is how long
// the request waited, 0 when unknown.
func awayText(err error, wait time.Duration) string {
	var rerr *gateway.RPCError
	switch {
	case errors.Is(err, gateway.ErrStalled), errors.Is(err, context.DeadlineExceeded):
		if wait > 0 {
			return fmt.Sprintf("Hermes did not answer within %d s", int(wait.Round(time.Second)/time.Second))
		}
		return "Hermes did not answer in time"
	case errors.Is(err, gateway.ErrNotReady), errors.As(err, &rerr) && rerr.Message == gateway.ReasonRuntimeDraining,
		gateway.RestartClose(err):
		return "The agent is restarting"
	case errors.Is(err, gateway.ErrUnreachable):
		return "The agent cannot be reached"
	}
	return "The connection to the agent was lost"
}

func (b *backend) timeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), b.svc.opts.CallTimeout)
}

func alive(c *gateway.Client) bool {
	if c == nil {
		return false
	}
	select {
	case <-c.Done():
		return false
	default:
		return true
	}
}

var (
	errClosed  = errors.New("service closed")
	errRetired = errors.New("session retired while subscribing")
)

func (b *backend) conn(ctx context.Context) (*gateway.Client, error) {
	b.dialMu.Lock()
	defer b.dialMu.Unlock()
	b.mu.Lock()
	c, closed := b.client, b.closed
	b.mu.Unlock()
	if closed {
		return nil, errClosed
	}
	if alive(c) {
		return c, nil
	}
	dctx, cancel := b.timeout(ctx)
	defer cancel()
	onEvent, set := b.events()
	c, err := b.dialer.Dial(dctx, onEvent)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		b.lastErr = err.Error()
		return nil, err
	}
	set(c)
	if b.closed {
		c.Close()
		return nil, errClosed
	}
	c.SetStallAfter(b.svc.opts.StallAfter)
	b.client, b.lastErr = c, ""
	go b.watch(c)
	go b.checkPush(c)
	b.wake()
	return c, nil
}

func (b *backend) watch(c *gateway.Client) {
	<-c.Done()
	b.mu.Lock()
	if b.client == c {
		b.client = nil
		if c.Err() != nil && !b.closed {
			b.lastErr = c.Err().Error()
		}
	}
	sessions := make([]*live, 0, len(b.sessions))
	for _, ls := range b.sessions {
		if !slices.Contains(sessions, ls) {
			sessions = append(sessions, ls)
		}
	}
	closed, handed := b.closed, b.handed[c]
	b.mu.Unlock()
	if closed {
		return
	}
	if handed {
		// Its sessions moved to the gateway that took over; any that did
		// not are subscribed again below.
		b.log.Info("closed the connection to the gateway that handed over")
		b.retry()
		return
	}
	b.log.Warn("gateway connection lost", "error", fmt.Sprint(c.Err()))
	b.markAway()
	offline := func() {
		for _, ls := range sessions {
			if ls.on(c) {
				ls.status(false)
			}
		}
	}
	// Any lost connection, a closed one (a restart) or a cut one (a pod that
	// was killed), is usually replaced within seconds: re-subscribe first and
	// tell viewers only when that takes longer than the reconnect grace.
	time.AfterFunc(b.svc.opts.ReconnectGrace, offline)
	b.retry()
}

// retry reconnects and re-subscribes every session that has a viewer,
// with backoff, until that works or no viewer is left. It outlives any
// request.
//
//nolint:contextcheck // see above
func (b *backend) retry() {
	b.mu.Lock()
	if b.retrying || b.closed {
		b.mu.Unlock()
		return
	}
	b.retrying = true
	b.mu.Unlock()
	go func() {
		defer func() {
			b.mu.Lock()
			b.retrying = false
			b.mu.Unlock()
		}()
		delay := 500 * time.Millisecond
		for {
			b.mu.Lock()
			var watched []*live
			for _, ls := range b.sessions {
				if ls.viewerCount() > 0 && !slices.Contains(watched, ls) {
					watched = append(watched, ls)
				}
			}
			closed := b.closed
			b.mu.Unlock()
			if closed || len(watched) == 0 {
				return
			}
			failed := false
			for _, ls := range watched {
				_, err := b.ensure(context.Background(), ls)
				var rerr *gateway.RPCError
				switch {
				case errors.As(err, &rerr):
					b.log.Warn("re-subscribe refused, giving up on session", "session", ls.id, "error", err.Error())
					ls.fail(err)
				case err != nil:
					b.log.Warn("re-subscribe", "session", ls.id, "error", err.Error())
					failed = true
				case !ls.onAlive():
					failed = true
				}
			}
			if !failed {
				return
			}
			time.Sleep(delay)
			delay = min(delay*2, 30*time.Second)
		}
	}()
}

func (b *backend) list(ctx context.Context) ([]hub.Session, error) {
	from := time.Now()
	out, err := b.listN(ctx, listPage)
	if err == nil {
		b.readRunning(out, from)
		b.keepList(out)
	}
	return out, err
}

// listPage is how many of a backend's newest chats the chat list shows, and
// deepPage how many a look for chats outside that page reads.
const (
	listPage = 200
	deepPage = gateway.MaxListLimit
)

// listN reads the backend's n newest chats of each kind. It keeps nothing.
func (b *backend) listN(ctx context.Context, n int) ([]hub.Session, error) {
	if b.pushing() {
		// Its live rows carry their archived and hidden flags: one live list.
		return b.listWith(ctx, []gateway.ListParams{{Scope: gateway.ScopeStored, Limit: n, Picker: true},
			{Scope: gateway.ScopeLive, Limit: n, IncludeHidden: true, Picker: true}})
	}
	// The live list with include_hidden adds archived (and hidden)
	// sessions; the plain live list that follows clears the flag again.
	return b.listWith(ctx, []gateway.ListParams{{Scope: gateway.ScopeStored, Limit: n, Picker: true},
		{Scope: gateway.ScopeLive, Limit: n, IncludeHidden: true, Picker: true}, {Scope: gateway.ScopeLive, Limit: n, Picker: true}})
}

// listWith reads the session.list calls in lists, the later ones overriding
// the earlier for a chat they share, and adds what each chat waits for.
func (b *backend) listWith(ctx context.Context, lists []gateway.ListParams) ([]hub.Session, error) {
	return b.listRows(ctx, lists, true)
}

// listRows is listWith; withRoster adds each chat's subagents and background
// work (subagent.roster).
func (b *backend) listRows(ctx context.Context, lists []gateway.ListParams, withRoster bool) ([]hub.Session, error) {
	return retryReleased(ctx, func() ([]hub.Session, error) { return b.listRowsOnce(ctx, lists, withRoster) })
}

func (b *backend) listRowsOnce(ctx context.Context, lists []gateway.ListParams, withRoster bool) ([]hub.Session, error) {
	c, err := b.conn(ctx)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, min(b.svc.opts.CallTimeout, listWait))
	defer cancel()
	rows := map[string]hub.Session{}
	for _, lp := range lists {
		var res gateway.ListResult
		if err := c.Call(cctx, gateway.MethodSessionList, lp, &res); err != nil {
			return nil, err
		}
		for _, r := range res.Sessions {
			if hub.IsBackground(r.SessionID) {
				continue
			}
			s := hub.Session{ID: r.SessionID, BackendID: b.cfg.ID, Title: r.Title, Live: lp.Scope == gateway.ScopeLive,
				Running: r.Running, MessageCount: r.MessageCount, Archived: lp.IncludeHidden}
			if r.Archived != nil || r.Hidden != nil {
				// The row says itself whether it is archived (or hidden).
				s.Archived = deref(r.Archived) || deref(r.Hidden)
			}
			if r.Source != nil {
				s.Source = *r.Source
			}
			if r.CronJobID != nil {
				s.CronJob = *r.CronJobID
			}
			switch {
			case r.LastActiveAt != nil && realTime(*r.LastActiveAt):
				s.UpdatedAt = time.UnixMilli(int64(*r.LastActiveAt * 1000))
			case r.StartedAt != nil && realTime(*r.StartedAt):
				s.UpdatedAt = time.UnixMilli(int64(*r.StartedAt * 1000))
			}
			rows[s.ID] = s
		}
	}
	var roster gateway.Roster
	// A read of a few chats by id leaves out their activity counts: they come with the next whole read.
	if withRoster {
		if err := c.Call(cctx, gateway.MethodSubagentRoster, map[string]any{}, &roster); err != nil {
			b.log.Debug("subagent.roster", "error", err.Error())
		}
	}
	for _, r := range roster.Sessions {
		if s, ok := rows[r.SessionID]; ok {
			s.Activity = r.Subagents + r.Background
			rows[r.SessionID] = s
		}
	}
	out := make([]hub.Session, 0, len(rows))
	for _, s := range rows {
		if s.Running {
			s.Needs, s.Waiting = b.needs(s.ID)
		}
		out = append(out, s)
	}
	return out, nil
}

// needs is what the hub's subscription to a session says it waits for:
// an approval before a question, "" for neither or no subscription, and
// how many prompts wait.
func (b *backend) needs(id string) (string, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ls := b.sessions[id]
	if ls == nil {
		return "", 0
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.retired {
		return "", 0
	}
	out, n := "", 0
	for _, p := range ls.prompts {
		switch p.Kind {
		case gateway.PromptApproval:
			out = hub.NeedsApproval
			n++
		case gateway.PromptClarify:
			if out == "" {
				out = hub.NeedsQuestion
			}
			n++
		}
	}
	return out, n
}

func (b *backend) create(ctx context.Context, cwd, rowCWD string) (hub.Session, error) {
	id := uuid.NewString()
	return retryReleased(ctx, func() (hub.Session, error) { return b.createOnce(ctx, id, cwd, rowCWD) })
}

func (b *backend) createOnce(ctx context.Context, id, cwd, rowCWD string) (hub.Session, error) {
	c, err := b.conn(ctx)
	if err != nil {
		return hub.Session{}, err
	}
	cctx, cancel := b.timeout(ctx)
	defer cancel()
	var snap gateway.Snapshot
	if err := c.Call(cctx, gateway.MethodSessionCreate, gateway.CreateParams{
		RequestID: id, Source: gateway.SourceGUI, CWD: cwd, RowCWD: rowCWD, Synthetic: hub.Synthetic(ctx),
	}, &snap); err != nil {
		var rerr *gateway.RPCError
		if errors.As(err, &rerr) && rerr.Message == gateway.ReasonNoModel {
			return hub.Session{}, hub.ErrNoModel
		}
		return hub.Session{}, err
	}
	ls := newLive(b, snap.SessionID)
	ls.opMu.Lock()
	ls.pending = true
	b.mu.Lock()
	b.sessions[snap.SessionID] = ls
	b.mu.Unlock()
	b.reasoning(cctx, c, snap.SessionID)
	b.subscribed(cctx, c, ls, snap, true)
	ls.setClient(c)
	ls.opMu.Unlock()
	ls.idle()
	title := ""
	if snap.Info.Title != nil {
		title = *snap.Info.Title
	}
	return hub.Session{ID: snap.SessionID, BackendID: b.cfg.ID, Title: title, Live: true, UpdatedAt: time.Now(),
		Source: gateway.SourceGUI}, nil
}

// known pins and returns the hub's subscription to a session when it has
// a snapshot to show, so a viewer can attach while the backend is away.
// It returns nil otherwise.
// isLive is whether the hub follows the session now, with a snapshot.
func (b *backend) isLive(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	ls := b.sessions[id]
	if ls == nil {
		return false
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return !ls.retired && ls.snapshot.Seq != 0
}

func (b *backend) known(id string) *live {
	b.mu.Lock()
	defer b.mu.Unlock()
	ls := b.sessions[id]
	if ls == nil {
		return nil
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.retired || ls.snapshot.Seq == 0 {
		return nil
	}
	ls.pins++
	return ls
}

// attachRestartWait is how long opening a session the hub has not seen yet
// keeps retrying while its backend restarts, so a chat picked during a
// gateway handoff opens instead of failing.
const attachRestartWait = gateway.RestartBudget

// attachable is the session to attach a viewer to: subscribed, or, while the
// backend is away, the copy the hub already has (offline is true then). A
// session the hub has not seen is retried for up to attachRestartWait.
func (b *backend) attachable(ctx context.Context, id string) (*live, bool, error) {
	delay := 250 * time.Millisecond
	deadline := time.Now().Add(attachRestartWait)
	for {
		ls, err := b.session(ctx, id)
		if err == nil {
			return ls, false, nil
		}
		if !gateway.Retryable(err) {
			return nil, false, err
		}
		if known := b.known(id); known != nil {
			return known, true, nil
		}
		if !time.Now().Before(deadline) {
			return nil, false, err
		}
		select {
		case <-ctx.Done():
			return nil, false, err
		case <-time.After(delay):
		}
		delay = min(delay*2, 2*time.Second)
	}
}

// session returns the hub's subscription to a session, subscribing first.
func (b *backend) session(ctx context.Context, id string) (*live, error) {
	for {
		ls, err := b.sessionOnce(ctx, id)
		if !errors.Is(err, errRetired) {
			return ls, err
		}
	}
}

// sessionOnce subscribes and pins the session, so an idle detach cannot
// retire it while a caller uses it; callers unpin. It returns
// errRetired when an idle detach retired the session first.
func (b *backend) sessionOnce(ctx context.Context, id string) (*live, error) {
	b.mu.Lock()
	ls := b.sessions[id]
	if ls == nil {
		ls = newLive(b, id)
		b.sessions[id] = ls
	}
	b.mu.Unlock()
	ls.mu.Lock()
	gone := ls.gone
	ls.mu.Unlock()
	if gone != nil {
		// An idle detach is telling the gateway: resume after it, not before.
		select {
		case <-gone:
			return nil, errRetired
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if _, err := b.ensure(ctx, ls); err != nil {
		ls.opMu.Lock()
		b.mu.Lock()
		ls.mu.Lock()
		if ls.client == nil && len(ls.viewers) == 0 && b.sessions[id] == ls {
			delete(b.sessions, id)
		}
		ls.mu.Unlock()
		b.mu.Unlock()
		ls.opMu.Unlock()
		return nil, err
	}
	b.mu.Lock()
	ls.mu.Lock()
	current := b.sessions[id] == ls && !ls.retired
	if current {
		ls.pins++
	}
	ls.mu.Unlock()
	b.mu.Unlock()
	if !current {
		return nil, errRetired
	}
	return ls, nil
}

// ensure makes ls subscribed on the current connection: a first resume, or
// after a lost connection a replay through session.events.since and then a
// resume.
func (b *backend) ensure(ctx context.Context, ls *live) (*gateway.Client, error) {
	return retryReleased(ctx, func() (*gateway.Client, error) { return b.ensureOnce(ctx, ls) })
}

func (b *backend) ensureOnce(ctx context.Context, ls *live) (*gateway.Client, error) {
	if ctx.Value(inputResumeKey{}) == true {
		ls.mu.Lock()
		ls.inputWaiters++
		if ls.promoteResume != nil {
			close(ls.promoteResume)
			ls.promoteResume = nil
		}
		ls.mu.Unlock()
		defer func() {
			ls.mu.Lock()
			ls.inputWaiters--
			ls.mu.Unlock()
		}()
	}
	ls.opMu.Lock()
	defer ls.opMu.Unlock()
	c, err := b.conn(ctx)
	if err != nil {
		return nil, err
	}
	ls.mu.Lock()
	stale := ls.stale
	if ls.client == c && !stale {
		ls.mu.Unlock()
		return c, nil
	}
	from := ls.client
	ls.mu.Unlock()
	if from != nil && from != c && !stale && b.isHanded(from) {
		err := b.move(ctx, ls, from, c)
		if err == nil {
			return c, nil
		}
		b.logMoveFallback(ls.id, err)
	}
	ls.mu.Lock()
	ls.pending, ls.early, ls.stale = true, nil, false
	recovering := ls.client != nil && !stale
	epoch, last, oldSub := ls.epoch, ls.gwSeq, ls.subID
	ls.mu.Unlock()
	if err := b.resumeBackoff(ls.id); err != nil && ctx.Value(inputResumeKey{}) != true {
		// Hermes did not answer the last resume in time: do not send another
		// before the backoff ends. Every viewer shares this answer.
		ls.abort()
		return nil, err
	}
	cctx, cancel := b.timeout(ctx)
	defer func() { cancel() }()
	rctx, rcancel := b.longTimeout(ctx)
	defer rcancel()
	if stale && ls.client == c && oldSub != "" {
		_ = c.Call(cctx, gateway.MethodSessionDetach, gateway.DetachParams{SessionID: ls.id, SubscriptionID: oldSub}, nil)
	}
	var replay gateway.Cursor
	replayed := false
	if recovering {
		var r gateway.EventsSinceResult
		err := c.Call(cctx, gateway.MethodEventsSince, gateway.EventsSinceParams{SessionID: ls.id, LastSequence: last, ReplayEpoch: epoch}, &r)
		if err == nil && !r.SnapshotRequired {
			ls.mu.Lock()
			for _, ev := range r.Events {
				ls.apply(ev)
			}
			ls.mu.Unlock()
			replay = gateway.Cursor{ReplayEpoch: r.ReplayEpoch, Seq: r.LastSequence}
			replayed = true
		} else if err != nil {
			b.log.Warn("events.since failed, taking a new snapshot", "session", ls.id, "error", err.Error())
		}
	}
	var snap gateway.Snapshot
	if err := ls.resume(rctx, c, &snap); err != nil {
		err = b.noteResume(ls.id, err)
		ls.abort()
		return nil, err
	}
	_ = b.noteResume(ls.id, nil)
	// Resume can consume the initial RPC budget. Configure the subscription
	// before the optional tail read: no more RPCs should queue behind it
	// if we need to fall back to the snapshot.
	cancel()
	cctx, cancel = b.timeout(ctx)
	if snap.SessionID != "" && snap.SessionID != ls.id {
		b.mu.Lock()
		b.sessions[snap.SessionID] = ls
		b.mu.Unlock()
	}
	b.reasoning(cctx, c, snap.SessionID)
	var tail []gateway.Event
	var complete bool
	if replayed {
		tail, complete = b.recoverTail(cctx, c, ls, replay, snap)
	}
	if !complete || !ls.finishReplay(snap, tail) {
		b.subscribed(cctx, c, ls, snap, !replayed)
	}
	ls.setClient(c)
	if recovering {
		// Even if the socket actually closed during catch-up, keep the
		// snapshot above, but don't report a dead subscription as restored.
		if !alive(c) {
			return nil, c.Err()
		}
		ls.status(true)
	}
	b.markBack()
	return c, nil
}

// recoverTail verifies the interval between the initial replay and the
// resume. Hermes normally pushes that catch-up under the subscription lock,
// but does not push anything if the needed frames have since been evicted.
// The resume already has the replacement snapshot if the interval is gone.
func (b *backend) recoverTail(ctx context.Context, c *gateway.Client, ls *live, replay gateway.Cursor, snap gateway.Snapshot) ([]gateway.Event, bool) {
	if replay.ReplayEpoch != snap.ReplayEpoch || replay.Seq > snap.LastSequence {
		return nil, false
	}
	ls.mu.Lock()
	covered := replayCovers(ls.early, replay, snap.LastSequence)
	ls.mu.Unlock()
	if covered {
		return nil, true
	}
	var tail gateway.EventsSinceResult
	// The resume already succeeded. Give this optional read a short caller
	// deadline, separate from the shared socket's normal write/stall budget.
	timeout := b.svc.opts.CallTimeout
	wait, cancel := context.WithTimeout(ctx, min(time.Second, timeout/2))
	defer cancel()
	err := c.CallRead(wait, timeout, gateway.MethodEventsSince, gateway.EventsSinceParams{SessionID: snap.SessionID,
		LastSequence: replay.Seq, ReplayEpoch: replay.ReplayEpoch}, &tail)
	if err != nil {
		b.log.Warn("catch-up replay failed, using resume snapshot", "session", ls.id, "error", err.Error())
		return nil, false
	}
	return tail.Events, !tail.SnapshotRequired && tail.ReplayEpoch == snap.ReplayEpoch && tail.LastSequence >= snap.LastSequence
}

// replayCovers checks the frames themselves, not just the high sequence
// reported by events.since. The two sources can contain duplicates.
func replayCovers(events []gateway.Event, from gateway.Cursor, through int64) bool {
	for _, ev := range events {
		if from.Seq >= through {
			break
		}
		if ev.ReplayEpoch != from.ReplayEpoch || ev.Seq <= from.Seq {
			continue
		}
		if ev.Seq != from.Seq+1 {
			return false
		}
		from.Seq = ev.Seq
	}
	return from.Seq == through
}

func (ls *live) finishReplay(snap gateway.Snapshot, tail []gateway.Event) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	// Push and replay may overlap. Apply their union through the watermark
	// before announcing any snapshot-only controls. apply drops duplicates.
	events := ls.early
	if len(tail) > 0 {
		events = slices.Concat(events, tail)
		slices.SortStableFunc(events, func(a, b gateway.Event) int { return cmp.Compare(a.Seq, b.Seq) })
	}
	if ls.epoch != snap.ReplayEpoch || !replayCovers(events, gateway.Cursor{ReplayEpoch: ls.epoch, Seq: ls.gwSeq}, snap.LastSequence) {
		return false
	}
	ls.early = events
	for len(ls.early) > 0 && ls.early[0].Seq <= snap.LastSequence {
		ls.apply(ls.early[0])
		ls.early = ls.early[1:]
	}
	ls.subID = snap.SubscriptionID
	ls.generation = max(ls.generation, snap.ExecutionGeneration)
	ls.revision = max(ls.revision, snap.Revision)
	ls.setPrompts(snap.Prompts, true, listing{sameEpoch: true})
	ls.setInputs(snap.Pending)
	ls.flushEarly()
	return true
}

func (b *backend) reasoning(ctx context.Context, c *gateway.Client, id string) {
	if b.cfg.ShowReasoning != nil && !*b.cfg.ShowReasoning {
		return
	}
	err := c.Call(ctx, gateway.MethodConfigSet, gateway.ConfigSetParams{SessionID: id, Key: "show_reasoning", Value: "on"}, nil)
	if err != nil {
		b.log.Warn("turn on reasoning", "session", id, "error", err.Error())
	}
}

// machineAuthored is whether Hermes, not the user, wrote the input (its authorship says so).
func machineAuthored(p gateway.PendingAdmission) bool {
	a := hub.ParseAuthorship(p.Authorship)
	return a != nil && a.By == "hermes"
}

// resolveMachineLost settles inputs Hermes wrote whose turn a restart cut off, as the user's Dismiss would,
// and takes a fresh snapshot so every viewer sees the list without them. Hermes (newer than this hub) already
// settles them at boot; this is for one that has not.
func (b *backend) resolveMachineLost(ctx context.Context, ls *live, lost []gateway.PendingAdmission) {
	for _, p := range lost {
		var gen int64
		if p.ExecutionGeneration != nil {
			gen = *p.ExecutionGeneration
		}
		err := b.call(ctx, ls, gateway.MethodResolveLost, gateway.ResolveLostParams{SessionID: ls.id, AdmissionID: p.AdmissionID, ExecutionGeneration: gen}, nil)
		if err != nil {
			b.log.Warn("resolve a lost machine-authored input", "session", ls.id, "input", p.AdmissionID, "error", err.Error())
			continue
		}
		b.log.Info("resolved a lost machine-authored input without asking the user", "session", ls.id, "input", p.AdmissionID)
	}
	ls.mu.Lock()
	ls.resnapshotLocked()
	ls.mu.Unlock()
}

type preparedView struct {
	title        string
	data         json.RawMessage
	msgs         []json.RawMessage
	tail, before []gateway.Event
	late         bool
	machineLost  []gateway.PendingAdmission
}

func (b *backend) prepareView(ctx context.Context, c *gateway.Client, ls *live, snap gateway.Snapshot, readTurn bool) preparedView {
	var tail, before []gateway.Event
	late := false
	if snap.Running {
		var r gateway.EventsSinceResult
		// If catch-up failed, don't queue another read behind it. Use the
		// running turn from the snapshot just as for an evicted replay.
		if readTurn {
			err := c.Call(ctx, gateway.MethodEventsSince, gateway.EventsSinceParams{SessionID: snap.SessionID, ReplayEpoch: snap.ReplayEpoch}, &r)
			readTurn = err == nil && !r.SnapshotRequired
		}
		switch {
		case readTurn:
			before, tail = currentTurn(r.Events, snap.LastSequence)
		case snap.InflightTurn != nil:
			// The running turn started before what Hermes can replay; the
			// snapshot has its events so far (Talaria Hermes patch 0063).
			_, tail = currentTurn(snap.InflightTurn.Events, snap.LastSequence)
		default:
			late = true
		}
	}
	title := ""
	if snap.Info.Title != nil {
		title = *snap.Info.Title
	}
	var saved []json.RawMessage
	if log := b.svc.opts.Questions; log != nil {
		qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
		saved, _ = log.Questions(qctx, b.cfg.ID, ls.id)
		cancel()
	}
	prompts := make([]json.RawMessage, 0, len(snap.Prompts))
	for _, p := range snap.Prompts {
		raw, err := json.Marshal(p)
		if err == nil {
			prompts = append(prompts, raw)
		}
	}
	msgs := viewRows(snap.Messages)
	pending, machineLost := snapshotPending(snap.Pending)
	pending = append(pending, b.loadCommands(ctx, ls)...)
	ls.mu.Lock()
	ls.mergeQuestions(saved)
	questions := slices.Clone(ls.questions)
	ls.mu.Unlock()
	hs := hub.Snapshot{SessionID: snap.SessionID, BackendID: b.cfg.ID, Title: title,
		Running: snap.Running, Messages: msgs, Prompts: prompts, Questions: questions, Pending: pending, Info: info(snap.Info),
		ToolBackground: b.capable(ctx, c, gateway.CapToolBackground)}
	b.keepSnapshot(ls.id, hs)
	data, err := json.Marshal(hs)
	if err != nil {
		b.log.Warn("encode snapshot", "session", snap.SessionID, "error", err.Error())
		data = json.RawMessage(`{}`)
	}
	return preparedView{title: title, data: data, msgs: msgs, tail: tail, before: before, late: late, machineLost: machineLost}
}

// subscribed installs a fresh snapshot. ls.pending must be set.
func (b *backend) subscribed(ctx context.Context, c *gateway.Client, ls *live, snap gateway.Snapshot, readTurn bool) {
	view := b.prepareView(ctx, c, ls, snap, readTurn)
	machineLost := view.machineLost
	// Resolved after the snapshot is installed and every lock is released (this defer runs last).
	defer func() {
		if len(machineLost) > 0 {
			go b.resolveMachineLost(context.WithoutCancel(ctx), ls, machineLost)
		}
	}()
	b.holdMu.Lock()
	defer b.holdMu.Unlock()
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.title = view.title
	switch {
	case snap.Running && ls.turnStart.IsZero():
		ls.turnStart = time.Now()
	case !snap.Running:
		// The turn ended while the hub missed its message.complete (a dropped
		// subscription): the snapshot is the only word of it, and a turnStart
		// left set keeps the chat busy for ever, so queued commands never run.
		ls.turnStart = time.Time{}
	}
	ls.reviewSnapshot(snap.Running, snap.ExecutionGeneration)
	sameEpoch := ls.epoch == snap.ReplayEpoch
	ls.subID, ls.epoch, ls.gwSeq = snap.SubscriptionID, snap.ReplayEpoch, snap.LastSequence
	ls.generation, ls.revision = snap.ExecutionGeneration, snap.Revision
	if snap.Info.Vision != nil {
		ls.vision = snap.Info.Vision
	}
	if snap.Info.Provider != nil && *snap.Info.Provider != "" {
		ls.provider = *snap.Info.Provider
	}
	ls.setPrompts(snap.Prompts, false, listing{sameEpoch: sameEpoch, running: snap.Running, generation: snap.ExecutionGeneration})
	ls.setInputs(snap.Pending)
	ls.turnAdmission = ""
	if !snap.Running {
		ls.steered = nil
	}
	if snap.Running {
		ls.turnAdmission = runningAdmission(snap.Pending, "")
	}
	ls.showSnapshot(snap, view)
	ls.flushEarly()
	ls.kickCommandsLocked()
}

// showSnapshot emits the stored rows and then the running turn through
// the snapshot watermark. The caller owns ls and holds b.holdMu.
func (ls *live) showSnapshot(snap gateway.Snapshot, view preparedView) {
	tail, late := view.tail, view.late
	ls.subscribedUsage(snap.Running, snap.Info.Usage, view.before)
	ls.ring, ls.truncated = nil, false
	ls.seq++
	// The snapshot's cursor is the frame before the running turn's first:
	// the turn's events follow it, each with its own frame.
	at := snap.LastSequence
	if len(tail) > 0 {
		at = min(at, tail[0].Seq-1)
	}
	ls.late = late && snap.InflightReply == nil
	cur := hub.Cursor{}
	if !ls.late && snap.ReplayEpoch != "" {
		cur = hub.Cursor{Epoch: epochTag(snap.ReplayEpoch), Seq: at}
	}
	ls.lastCursor = cur
	ls.snapshot = hub.Event{Seq: ls.seq, Kind: hub.KindSnapshot, Data: view.data, Cursor: cur}
	// Viewers get the prompts the hub holds, not only the ones this
	// gateway lists: a gateway that took over a carried turn may not list
	// them yet, and a snapshot without them would clear their cards.
	ls.broadcast(ls.snapshotWithPrompts())
	ls.replayTurn(tail, view.msgs)
	ls.late, ls.lateHeld = false, false
	switch {
	case !late:
	case snap.InflightReply != nil:
		// Hermes gave the reply's text so far, current as of its sequence:
		// show it, then only the frames after that sequence (apply drops
		// the others), so the reply goes on without a gap or a repeat.
		ls.gwSeq = max(ls.gwSeq, snap.InflightReply.Sequence)
		if seed, err := json.Marshal(map[string]string{"text": snap.InflightReply.Text}); err == nil {
			ls.emitAt(hub.KindMessageDelta, seed, 0)
		}
	default:
		// An older Hermes: hold the rest of the reply back until it ends,
		// when its whole text comes. The chat shows it is working meanwhile.
		ls.late = true
	}
	ls.b.heldEventsLocked(ls, ls.id, snap.SessionID)
}

// snapshotPending sorts the inputs a snapshot lists: the ones the page shows (steering, queued and
// lost ones) and the machine-authored lost ones, which the hub settles itself.
func snapshotPending(in []gateway.PendingAdmission) (pending []hub.Pending, machineLost []gateway.PendingAdmission) {
	pending = make([]hub.Pending, 0, len(in))
	turn := runningAdmission(in, "")
	for _, p := range in {
		switch {
		case steering(p, turn):
			pending = append(pending, hub.Pending{ID: p.AdmissionID, Status: hub.PendingSteering, Text: p.Text, SubmissionID: sub(p), Authorship: hub.ParseAuthorship(p.Authorship), Read: p.Read})
		case p.Status == gateway.AdmissionQueued:
			pending = append(pending, hub.Pending{ID: p.AdmissionID, Status: hub.PendingQueued, Text: p.Text, SubmissionID: sub(p), Authorship: hub.ParseAuthorship(p.Authorship)})
		case p.Status == gateway.AdmissionUnknown && machineAuthored(p):
			// Hermes wrote it (a goal continuation, a cron wake, an agent message, a subagent result, a
			// process notice): no person can be asked to resend it and it must not hold the user's later
			// inputs, so the hub settles it itself and never lists it.
			machineLost = append(machineLost, p)
		case p.Status == gateway.AdmissionUnknown:
			pending = append(pending, hub.Pending{ID: p.AdmissionID, Status: hub.PendingLost, Text: p.Text, SubmissionID: sub(p), Authorship: hub.ParseAuthorship(p.Authorship)})
		}
	}
	return pending, machineLost
}

func info(i gateway.SnapshotInfo) hub.Info {
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	out := hub.Info{Model: str(i.Model), Provider: str(i.Provider), CWD: str(i.CWD),
		ReasoningEffort: str(i.ReasoningEffort), Usage: i.Usage}
	if i.ContextLength != nil {
		out.ContextLength = *i.ContextLength
	}
	return out
}

// currentTurn splits the frames up to the snapshot's sequence at the
// last message.complete: the frames before the running turn, up to that
// turn end, and the frames of the running turn.
func currentTurn(evs []gateway.Event, last int64) (before, turn []gateway.Event) {
	start := 0
	for i, ev := range evs {
		if ev.Type == hub.KindMessageComplete && ev.Seq <= last {
			start = i + 1
		}
	}
	for _, ev := range evs[start:] {
		if ev.Seq <= last {
			turn = append(turn, ev)
		}
	}
	return evs[:start], turn
}

func (b *backend) call(ctx context.Context, ls *live, method string, params, out any) error {
	return b.callWithin(ctx, ls, 0, method, params, out)
}

// callWithin is call with its own bound: d, or CallTimeout for 0.
func (b *backend) callWithin(ctx context.Context, ls *live, d time.Duration, method string, params, out any) error {
	_, err := retryReleased(ctx, func() (struct{}, error) { return struct{}{}, b.callWithinOnce(ctx, ls, d, method, params, out) })
	return err
}

func (b *backend) callWithinOnce(ctx context.Context, ls *live, d time.Duration, method string, params, out any) error {
	c, err := b.ensure(ctx, ls)
	if err != nil {
		return err
	}
	if d == 0 {
		d = b.svc.opts.CallTimeout
	}
	switch method {
	case gateway.MethodTranscript, gateway.MethodSubagentList, gateway.MethodProcessList, gateway.MethodSessionTodos:
		// The last viewer leaving cancels its activity producer. Stop waiting
		// and don't queue the rest of its reads behind newer viewers' work.
		// CallRead keeps the shared socket's write deadline independent.
		return c.CallRead(ctx, d, method, params, out)
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d)
	defer cancel()
	return c.Call(cctx, method, params, out)
}

// readRestartWait bounds how long a read-only call is tried again while
// its backend restarts: on the next connection, whose dial a stopping
// gateway may hold for the whole restart budget.
const readRestartWait = gateway.RestartBudget

// read is call for a method that changes nothing: while the backend is
// restarting (gateway.Retryable: a closed socket, a refusal while it drains)
// it is sent again on the next connection, with backoff, within ctx and
// readRestartWait, so a page that polls it sees a slower answer instead of
// an error.
func (b *backend) read(ctx context.Context, ls *live, method string, params, out any) error {
	return retryRead(ctx, func() error { return b.call(ctx, ls, method, params, out) })
}

// readConn is read for a call that needs no session: each try takes the
// backend's current connection.
func (b *backend) readConn(ctx context.Context, method string, params, out any) error {
	return retryRead(ctx, func() error {
		c, err := b.conn(ctx)
		if err != nil {
			return err
		}
		return c.CallRead(ctx, b.svc.opts.CallTimeout, method, params, out)
	})
}

func retryRead(ctx context.Context, try func() error) error {
	deadline := time.Now().Add(readRestartWait)
	delay := 250 * time.Millisecond
	for {
		err := try()
		if err == nil || !gateway.Retryable(err) || ctx.Err() != nil || !time.Now().Add(delay).Before(deadline) {
			return err
		}
		ready := gateway.Released(err)
		wait := delay
		if ready != nil {
			wait = time.Until(deadline)
		}
		select {
		case <-ctx.Done():
			return err
		case <-ready:
		case <-time.After(wait):
			if ready != nil {
				return err
			}
		}
		delay = min(delay*2, 2*time.Second)
	}
}

// detachWait bounds the session.detach of an idle detach.
const detachWait = 3 * time.Second

// detachIdle runs from a timer, with no request behind it.
//
//nolint:contextcheck // see above
func (b *backend) detachIdle(ls *live) {
	ls.opMu.Lock()
	defer ls.opMu.Unlock()
	b.mu.Lock()
	ls.mu.Lock()
	if len(ls.viewers) > 0 || ls.pending || ls.pins > 0 || ls.watched || len(ls.cmds) > 0 {
		ls.mu.Unlock()
		b.mu.Unlock()
		return
	}
	c, sub := ls.client, ls.subID
	ls.client, ls.cur, ls.retired = nil, nil, true
	ls.gone = make(chan struct{})
	ls.mu.Unlock()
	b.mu.Unlock()
	// The session stays in the map, retired, until the gateway has been told:
	// Hermes answers a second session.resume of this connection with the
	// subscription it has, so a viewer that resumed the session while this
	// detach was on its way would have its subscription ended by it, and
	// would show the snapshot it got for ever. sessionOnce waits for gone.
	defer func() {
		b.mu.Lock()
		for id, other := range b.sessions {
			if other == ls {
				delete(b.sessions, id)
			}
		}
		b.mu.Unlock()
		close(ls.gone)
	}()
	if h := b.svc.beforeDetach; h != nil {
		h()
	}
	if !alive(c) || sub == "" {
		return
	}
	// Best effort, and bounded: viewers of the session wait for it.
	ctx, cancel := context.WithTimeout(context.Background(), min(b.svc.opts.CallTimeout, detachWait))
	defer cancel()
	if err := c.Call(ctx, gateway.MethodSessionDetach, gateway.DetachParams{SessionID: ls.id, SubscriptionID: sub}, nil); err != nil {
		b.log.Debug("detach", "session", ls.id, "error", err.Error())
	}
}

// Watch keeps each running session of every backend subscribed while it
// runs, checking every interval, so the hub sees the approvals and
// questions of chats nobody has open, such as scheduled jobs. Run it on
// one replica. It returns when ctx ends.
func (s *Service) Watch(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		for _, id := range s.order {
			s.backends[id].watchRunning(ctx)
		}
		select {
		case <-ctx.Done():
			for _, b := range s.backends {
				b.unwatch(func(string) bool { return true })
			}
			return
		case <-t.C:
		case <-s.watchKick:
		}
	}
}

func (b *backend) watchRunning(ctx context.Context) {
	ids, err := b.runningIDs(ctx)
	if err != nil {
		b.log.Debug("watch: list sessions", "error", err.Error())
		return
	}
	running := map[string]bool{}
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		running[id] = true
		ls, err := b.session(ctx, id)
		if err != nil {
			b.log.Debug("watch: subscribe", "session", id, "error", err.Error())
			continue
		}
		ls.mu.Lock()
		ls.watched = true
		ls.mu.Unlock()
		ls.unpin()
	}
	b.unwatch(func(id string) bool { return !running[id] })
}

// runningIDs is the backend's running sessions: as its Hermes last pushed
// them, else from a live list.
func (b *backend) runningIDs(ctx context.Context) ([]string, error) {
	if set, ok := b.pushedRunning(); ok {
		ids := make([]string, 0, len(set))
		for id := range set {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		return ids, nil
	}
	c, err := b.conn(ctx)
	if err != nil {
		return nil, err
	}
	cctx, cancel := b.timeout(ctx)
	defer cancel()
	var res gateway.ListResult
	if err := c.Call(cctx, gateway.MethodSessionList, gateway.ListParams{Scope: gateway.ScopeLive, Limit: 200}, &res); err != nil {
		return nil, err
	}
	var ids []string
	for _, r := range res.Sessions {
		if r.Running {
			ids = append(ids, r.SessionID)
		}
	}
	return ids, nil
}

// kickWatch runs Watch's next look at once.
func (s *Service) kickWatch() {
	select {
	case s.watchKick <- struct{}{}:
	default:
	}
}

// unwatch lets the watched sessions that done picks detach when idle.
func (b *backend) unwatch(done func(id string) bool) {
	b.mu.Lock()
	var idle []*live
	for _, ls := range b.sessions {
		ls.mu.Lock()
		if ls.watched && done(ls.id) {
			ls.watched = false
			idle = append(idle, ls)
		}
		ls.mu.Unlock()
	}
	b.mu.Unlock()
	for _, ls := range idle {
		ls.idle()
	}
}

// realTime is whether a time in Unix seconds from the backend is one: a
// zero or tiny value means it did not say, and is kept as the zero time
// so no page shows the age of the epoch.
func realTime(sec float64) bool { return sec > 0 }
