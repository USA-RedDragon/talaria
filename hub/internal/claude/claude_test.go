package claude_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/claude"
	"github.com/USA-RedDragon/talaria/hub/internal/claude/claudetest"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

const (
	alice       = "alice"
	bob         = "bob"
	backendMain = "main"
	other       = "other"
	solo        = "solo"
	account     = "account1"
	aliceEmail  = "alice@example.com"
	provider1   = "claude-account1"
	currentWeek = "Current week"
	keys1       = "claude-api-account1"
	caam        = "caam"
	keysCaam    = "claude-api-caam"
	opus        = "claude-opus-5-5"
)

// access lets alice and bob use backendMain, and only bob use other.
type access struct{}

func (access) Allowed(_ context.Context, user, id string) error {
	if id == backendMain && (user == alice || user == bob) || (id == other || id == solo) && user == bob {
		return nil
	}
	return hub.ErrForbidden
}

type recorder struct {
	mu        sync.Mutex
	notices   []hub.Notice
	announced []hub.ClaudeSignInNotice
	sessions  []string
}

func (r *recorder) notify(n hub.Notice) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notices = append(r.notices, n)
}

func (r *recorder) announce(_, sessionID, kind string, data any) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if kind == hub.KindClaudeSignIn {
		n, _ := data.(hub.ClaudeSignInNotice)
		r.announced = append(r.announced, n)
		r.sessions = append(r.sessions, sessionID)
	}
	return true
}

type env struct {
	plugin *claudetest.Plugin
	// chatgpt is backendMain's model options; soloGPT is those of solo,
	// a Hermes with a ChatGPT plan and no plugin.
	chatgpt, soloGPT *claudetest.ChatGPT
	svc              *claude.Service
	rec              *recorder
	logs             *bytes.Buffer
	now              time.Time
}

// newEnv runs a fake plugin on backendMain; other has a Hermes without it.
func newEnv(t *testing.T) *env {
	t.Helper()
	return newEnvAdmins(t, map[string][]string{backendMain: {alice}})
}

func newEnvAdmins(t *testing.T, admins map[string][]string) *env {
	t.Helper()
	gw := gatewaytest.New("hub", "pw")
	t.Cleanup(gw.Close)
	bare := gatewaytest.New("hub", "pw")
	t.Cleanup(bare.Close)
	sgw := gatewaytest.New("hub", "pw")
	t.Cleanup(sgw.Close)
	e := &env{plugin: claudetest.New(gw), chatgpt: claudetest.NewChatGPT(gw), soloGPT: claudetest.NewChatGPT(sgw), rec: &recorder{}, logs: &bytes.Buffer{},
		now: time.Date(2026, 11, 11, 15, 0, 0, 0, time.UTC)}
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	creds := func(u string) device.Requester {
		return gateway.NewDialer(gateway.Credentials{BaseURL: u, Provider: "basic", Username: "hub", Password: "pw"})
	}
	e.svc = claude.New(claude.Options{Access: access{}, Admins: admins, Names: map[string]string{backendMain: "Main PC"}, Location: loc,
		Requesters: map[string]device.Requester{backendMain: creds(gw.URL()), other: creds(bare.URL()), solo: creds(sgw.URL())},
		UsageRetry: 10 * time.Millisecond,
		Notify:     e.rec.notify, Announce: e.rec.announce, Now: func() time.Time { return e.now },
		Logger: slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	return e
}

func pct(f float64) *float64 { return &f }

func TestAccountsAndUsage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.plugin.SetLoggedIn(account, true, aliceEmail)
	e.plugin.Lock()
	e.plugin.Usages[account] = claude.Usage{Windows: []claude.Window{
		{Kind: "session", Label: "Current session", UsedPercent: pct(12), ResetsAt: time.Date(2026, 11, 11, 21, 40, 0, 0, time.UTC)},
		{Kind: "weekly_all", Label: currentWeek, UsedPercent: pct(40), ResetsAt: time.Date(2026, 11, 13, 15, 0, 0, 0, time.UTC)},
		{Kind: "weekly_opus", Label: "Opus week"}}}
	e.plugin.Unlock()

	got, err := e.svc.ClaudeAccounts(ctx, bob, backendMain, true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Admin || len(got.Accounts) != 2 || got.TimeZone != "America/Chicago" {
		t.Fatalf("accounts = %+v", got)
	}
	a := got.Accounts[0]
	if !a.SignedIn || a.Email != aliceEmail || a.Provider != provider1 || a.Usage == nil || len(a.Usage.Windows) != 2 {
		t.Fatalf("account = %+v", a)
	}
	if w := a.Usage.Windows[0]; w.ResetsText != "3:40 PM CST" || *w.UsedPercent != 12 {
		t.Errorf("session window = %+v", w)
	}
	if w := a.Usage.Windows[1]; w.ResetsText != "Fri 9:00 AM CST" {
		t.Errorf("weekly window = %+v", w)
	}
	for _, w := range a.Usage.Windows {
		if w.Kind == "weekly_opus" {
			t.Errorf("a window the CLI reports no share of is shown: %+v", w)
		}
	}

	if _, err := e.svc.ClaudeAccounts(ctx, alice, backendMain, true); err != nil {
		t.Fatal(err)
	}
	if n := e.plugin.CallCount("GET /accounts"); n != 1 {
		t.Errorf("plugin got %d account lists, want 1 (cached)", n)
	}
	if _, err := e.svc.ClaudeUsage(ctx, alice, backendMain, account, false); err != nil {
		t.Fatal(err)
	}
	if n := e.plugin.CallCount("GET /accounts/account1/usage"); n != 0 {
		t.Errorf("usage read %d times, want the cached one", n)
	}
	e.now = e.now.Add(20 * time.Second)
	if _, err := e.svc.ClaudeUsage(ctx, alice, backendMain, account, true); err != nil {
		t.Fatal(err)
	}
	if n := e.plugin.CallCount("GET /accounts/account1/usage"); n != 1 {
		t.Errorf("fresh usage read %d times, want 1", n)
	}
	if _, err := e.svc.ClaudeUsage(ctx, alice, backendMain, "nope", true); !errors.Is(err, hub.ErrUnknownAccount) {
		t.Errorf("unknown account: %v", err)
	}
	if _, err := e.svc.ClaudeAccounts(ctx, alice, other, false); !errors.Is(err, hub.ErrForbidden) {
		t.Errorf("alice on other: %v", err)
	}
	if _, err := e.svc.ClaudeAccounts(ctx, bob, other, false); !errors.Is(err, hub.ErrNoClaude) {
		t.Errorf("backend without plugin: %v", err)
	}
}

func codexRow(session, week float64) *claude.ProviderRow {
	yes := true
	return &claude.ProviderRow{Slug: claude.ChatGPTProvider, Authenticated: &yes, Usage: &claude.ProviderUsage{Windows: []claude.ProviderWindow{
		{Label: "Session", UsedPercent: pct(session), ResetsAt: time.Date(2026, 11, 11, 21, 40, 0, 0, time.UTC)},
		{Label: "Weekly", UsedPercent: pct(week), ResetsAt: time.Date(2026, 11, 13, 15, 0, 0, 0, time.UTC)}}}}
}

func TestChatGPTUsage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.chatgpt.Lock()
	e.chatgpt.Row, e.chatgpt.Cold = codexRow(12, 2), 1
	e.chatgpt.Unlock()

	got, err := e.svc.ClaudeAccounts(ctx, alice, backendMain, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Accounts) != 3 {
		t.Fatalf("accounts = %+v, want the two Claude accounts and ChatGPT", got.Accounts)
	}
	a := got.Accounts[2]
	if a.ID != claude.ChatGPTAccount || a.Label != "ChatGPT" || a.Provider != "openai-codex" || !a.SignedIn || !a.NoSignIn || a.SignIn != nil ||
		a.Usage == nil || a.Usage.Unavailable != "" || len(a.Usage.Windows) != 2 {
		t.Fatalf("ChatGPT account = %+v", a)
	}
	if w := a.Usage.Windows[0]; w.Kind != hub.ClaudeWindowSession || w.Label != "Current session" || *w.UsedPercent != 12 || w.ResetsText != "3:40 PM CST" {
		t.Errorf("session window = %+v", w)
	}
	if w := a.Usage.Windows[1]; w.Kind != hub.ClaudeWindowWeekly || w.Label != currentWeek || *w.UsedPercent != 2 || w.ResetsText != "Fri 9:00 AM CST" {
		t.Errorf("weekly window = %+v", w)
	}
	if n := e.chatgpt.CallCount(); n != 2 {
		t.Errorf("model options read %d times, want 2 (once more after the cold answer)", n)
	}

	e.chatgpt.Lock()
	e.chatgpt.Row = codexRow(30, 5)
	e.chatgpt.Unlock()
	u, err := e.svc.ClaudeUsage(ctx, bob, backendMain, claude.ChatGPTAccount, false)
	if err != nil || *u.Windows[0].UsedPercent != 12 {
		t.Fatalf("cached usage = %+v %v", u, err)
	}
	e.now = e.now.Add(20 * time.Second)
	u, err = e.svc.ClaudeUsage(ctx, bob, backendMain, claude.ChatGPTAccount, true)
	if err != nil || *u.Windows[0].UsedPercent != 30 || e.chatgpt.CallCount() != 3 {
		t.Fatalf("fresh usage = %+v %v after %d reads", u, err, e.chatgpt.CallCount())
	}
	if _, err := e.svc.StartSignIn(ctx, alice, backendMain, claude.ChatGPTAccount); !errors.Is(err, hub.ErrUnknownAccount) {
		t.Errorf("ChatGPT sign-in: %v", err)
	}
}

func TestChatGPTWithoutPlugin(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.soloGPT.Lock()
	e.soloGPT.Row, e.soloGPT.Cold = codexRow(50, 60), 5
	e.soloGPT.Unlock()
	got, err := e.svc.ClaudeAccounts(ctx, bob, solo, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Accounts) != 1 || got.Accounts[0].Usage == nil || got.Accounts[0].Usage.Unavailable == "" || len(got.Accounts[0].Usage.Windows) != 0 {
		t.Fatalf("Hermes without the plugin and a ChatGPT plan not read yet = %+v", got.Accounts)
	}
	if _, err := e.svc.ClaudeUsage(ctx, bob, other, claude.ChatGPTAccount, false); !errors.Is(err, hub.ErrUnknownAccount) {
		t.Errorf("ChatGPT usage on a Hermes without model options: %v", err)
	}
	if _, err := e.svc.ClaudeAccounts(ctx, bob, other, true); !errors.Is(err, hub.ErrNoClaude) {
		t.Errorf("Hermes without the plugin or ChatGPT: %v", err)
	}
}

func TestSignInOnlyForAdmins(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	for name, f := range map[string]func() error{
		"start": func() error { _, err := e.svc.StartSignIn(ctx, bob, backendMain, account); return err },
		"state": func() error { _, err := e.svc.SignInState(ctx, bob, backendMain, account); return err },
		"code": func() error {
			_, err := e.svc.SendSignInCode(ctx, bob, backendMain, account, "si1", claudetest.GoodCode)
			return err
		},
		"cancel": func() error { _, err := e.svc.CancelSignIn(ctx, bob, backendMain, account); return err },
	} {
		if err := f(); !errors.Is(err, hub.ErrForbidden) {
			t.Errorf("%s by a non-admin: %v", name, err)
		}
	}
	if n := e.plugin.CallCount("POST"); n != 0 {
		t.Errorf("plugin got %d POSTs from a non-admin", n)
	}
	got, err := e.svc.ClaudeAccounts(ctx, bob, backendMain, false)
	if err != nil || got.Admin {
		t.Fatalf("bob: %+v %v", got, err)
	}
}

func TestSignInFlow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.svc.SignInState(ctx, alice, backendMain, account); !errors.Is(err, hub.ErrNoSignIn) {
		t.Fatalf("no sign-in yet: %v", err)
	}
	si, err := e.svc.StartSignIn(ctx, alice, backendMain, account)
	if err != nil {
		t.Fatal(err)
	}
	if si.State != hub.SignInWaiting || !strings.HasPrefix(si.URL, "https://claude.com/") || si.Label != "Claude (account1)" || si.Reason != hub.SignInFirst {
		t.Fatalf("sign-in = %+v", si)
	}
	again, err := e.svc.StartSignIn(ctx, alice, backendMain, account)
	if err != nil || again.ID != si.ID {
		t.Fatalf("second start = %+v %v, want the running one", again, err)
	}
	list, err := e.svc.ClaudeAccounts(ctx, alice, backendMain, false)
	if err != nil || !list.Admin || list.Accounts[0].SignIn == nil || list.Accounts[0].SignIn.URL != "" {
		t.Fatalf("admin list = %+v %v, want the sign-in without its URL", list, err)
	}

	if _, err := e.svc.SendSignInCode(ctx, alice, backendMain, account, si.ID, "has space#x"); !errors.Is(err, hub.ErrBadCode) {
		t.Errorf("code with a space: %v", err)
	}
	if _, err := e.svc.SendSignInCode(ctx, alice, backendMain, account, "stale", claudetest.GoodCode); !errors.Is(err, hub.ErrWrongSignIn) {
		t.Errorf("stale sign-in: %v", err)
	}
	if _, err := e.svc.SendSignInCode(ctx, alice, backendMain, account, si.ID, "nohash"); !errors.Is(err, hub.ErrBadCode) {
		t.Errorf("plugin bad_code: %v", err)
	}
	done, err := e.svc.SendSignInCode(ctx, alice, backendMain, account, si.ID, "  "+claudetest.GoodCode+"\n")
	if err != nil {
		t.Fatal(err)
	}
	if done.State != hub.SignInSucceeded || done.Email != aliceEmail {
		t.Fatalf("after the code: %+v", done)
	}
	e.plugin.Lock()
	sent := e.plugin.Codes[si.ID]
	e.plugin.Unlock()
	if sent != claudetest.GoodCode {
		t.Errorf("plugin got code %q", sent)
	}
	list, err = e.svc.ClaudeAccounts(ctx, alice, backendMain, false)
	if err != nil || !list.Accounts[0].SignedIn || list.Accounts[0].Plan != "Max" {
		t.Errorf("after sign-in = %+v %v (want a fresh read)", list, err)
	}

	logs := e.logs.String()
	for _, secret := range []string{claudetest.GoodCode, "good-code", "nohash", "oauth/authorize"} {
		if strings.Contains(logs, secret) {
			t.Errorf("logs hold %q:\n%s", secret, logs)
		}
	}
}

func TestCancelSignIn(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.svc.StartSignIn(ctx, alice, backendMain, account); err != nil {
		t.Fatal(err)
	}
	si, err := e.svc.CancelSignIn(ctx, alice, backendMain, account)
	if err != nil || si.State != hub.SignInCancelled {
		t.Fatalf("cancel = %+v %v", si, err)
	}
}

func TestTurnFailedLoggedOut(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.plugin.SetLoggedIn(account, true, aliceEmail)
	e.plugin.SetLoggedIn(account, false, "")
	text := "Error: " + claude.LoggedOutHint + " (native: no; cli: no; login: /opt/data/hermes/claude/account1)"
	e.svc.TurnFailed(service.TurnError{BackendID: backendMain, SessionID: "s1", Title: "Plans", Provider: "", Text: text})
	e.svc.TurnFailed(service.TurnError{BackendID: backendMain, SessionID: "s1", Title: "Plans", Provider: "", Text: text})
	e.rec.mu.Lock()
	defer e.rec.mu.Unlock()
	if len(e.rec.announced) != 1 || len(e.rec.notices) != 1 {
		t.Fatalf("announced %d, notified %d, want 1 each", len(e.rec.announced), len(e.rec.notices))
	}
	a := e.rec.announced[0]
	if a.Account != account || a.EmailHint != aliceEmail || a.Reason != hub.SignInExpired || e.rec.sessions[0] != "s1" {
		t.Errorf("announced %+v", a)
	}
	n := e.rec.notices[0]
	if n.Kind != hub.NoticeClaudeSignIn || len(n.Users) != 1 || n.Users[0] != alice || n.SessionID != "s1" ||
		n.Detail != "Claude (account1) (last signed in as alice@example.com) needs a sign-in: the login expired or was revoked. Open the hub to sign in." {
		t.Errorf("notice %+v", n)
	}
	if strings.Contains(n.Detail, "http") {
		t.Errorf("notice holds a link: %q", n.Detail)
	}
}

func TestTurnFailedIgnored(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.plugin.SetLoggedIn("account2", true, "bob@example.com")
	for _, te := range []service.TurnError{
		{BackendID: backendMain, SessionID: "s", Provider: "claude-account2", Text: "upstream status 401"},
		{BackendID: backendMain, SessionID: "s", Provider: "ollama", Text: "status 401"},
		{BackendID: backendMain, SessionID: "s", Provider: provider1, Text: "context too long"},
		{BackendID: other, SessionID: "s", Provider: provider1, Text: claude.LoggedOutHint},
	} {
		e.svc.TurnFailed(te)
	}
	if len(e.rec.announced)+len(e.rec.notices) != 0 {
		t.Errorf("announced %+v, notified %+v", e.rec.announced, e.rec.notices)
	}
	e.svc.TurnFailed(service.TurnError{BackendID: backendMain, SessionID: "s", Provider: provider1, Text: `{"type":"authentication_failed"}`})
	if len(e.rec.announced) != 1 || e.rec.announced[0].Reason != hub.SignInFirst {
		t.Errorf("revoked token: announced %+v", e.rec.announced)
	}
}

func TestResetText(t *testing.T) {
	t.Parallel()
	loc, _ := time.LoadLocation("America/Chicago")
	now := time.Date(2026, 7, 1, 17, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 7, 1, 20, 40, 0, 0, time.UTC), "3:40 PM CDT"},
		{time.Date(2026, 7, 2, 4, 0, 0, 0, time.UTC), "11:00 PM CDT"},
		{time.Date(2026, 7, 2, 6, 0, 0, 0, time.UTC), "Thu 1:00 AM CDT"},
		{time.Date(2026, 7, 20, 6, 0, 0, 0, time.UTC), "Jul 20, 1:00 AM CDT"},
	} {
		if got := claude.ResetText(c.at, now, loc); got != c.want {
			t.Errorf("ResetText(%v) = %q, want %q", c.at, got, c.want)
		}
	}
}

func TestDescribe(t *testing.T) {
	t.Parallel()
	if got := claude.Describe("Claude (account2)", "", hub.SignInFirst); got != "Claude (account2) needs a sign-in: this is its first sign-in." {
		t.Errorf("first: %q", got)
	}
}

func TestSignInEndedLaterRefreshesTheList(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.svc.StartSignIn(ctx, alice, backendMain, account); err != nil {
		t.Fatal(err)
	}
	if list, err := e.svc.ClaudeAccounts(ctx, alice, backendMain, false); err != nil || list.Accounts[0].SignedIn {
		t.Fatalf("before = %+v %v", list, err)
	}
	e.plugin.Lock()
	e.plugin.SignIns[account].State = hub.SignInSucceeded
	e.plugin.Unlock()
	e.plugin.SetLoggedIn(account, true, aliceEmail)
	if si, err := e.svc.SignInState(ctx, alice, backendMain, account); err != nil || si.State != hub.SignInSucceeded {
		t.Fatalf("state = %+v %v", si, err)
	}
	if list, err := e.svc.ClaudeAccounts(ctx, alice, backendMain, false); err != nil || !list.Accounts[0].SignedIn {
		t.Fatalf("after a sign-in that ended later = %+v %v (want a fresh read)", list, err)
	}
}

func TestPool(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.plugin.Lock()
	e.plugin.Pools["s1"] = claude.Pool{Account: "account2", Label: "Claude (account2)", Provider: "claude-account2", Pinned: true,
		WeeklyResetsAt: time.Date(2026, 11, 16, 6, 0, 0, 0, time.UTC)}
	e.plugin.Pool = claude.Pool{Message: "All Claude accounts are at their limit; the first resets Mon 12:00 AM CST"}
	e.plugin.Unlock()

	got, err := e.svc.ClaudePool(ctx, bob, backendMain, "s1", "claude-opus-5-5[1m]")
	if err != nil {
		t.Fatal(err)
	}
	if got.Account != "account2" || !got.Pinned || got.ResetsText != "Mon 12:00 AM CST" || got.Message != "" {
		t.Fatalf("pool = %+v", got)
	}
	if n := e.plugin.CallCount("GET /pool?model=claude-opus-5-5%5B1m%5D&session=s1"); n != 1 {
		t.Errorf("plugin calls = %v", e.plugin.Calls)
	}
	got, err = e.svc.ClaudePool(ctx, bob, backendMain, "s2", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Account != "" || !strings.Contains(got.Message, "first resets Mon 12:00 AM CST") {
		t.Fatalf("exhausted pool = %+v", got)
	}
	if _, err := e.svc.ClaudePool(ctx, alice, other, "s1", ""); !errors.Is(err, hub.ErrForbidden) {
		t.Errorf("other backend for alice: %v", err)
	}
	if _, err := e.svc.ClaudePool(ctx, bob, other, "s1", ""); !errors.Is(err, hub.ErrNoClaude) {
		t.Errorf("backend without the plugin: %v", err)
	}
}

func TestAccountsCredits(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	e.plugin.Lock()
	e.plugin.Credits[account] = &claude.Credits{Provider: keys1, MonthlyUSD: pct(100), SpentUSD: pct(27.4),
		LeftUSD: pct(72.6), Since: time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC), ResetsAt: time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC),
		UnpricedCalls: 2}
	e.plugin.Unlock()

	got, err := e.svc.ClaudeAccounts(ctx, bob, backendMain, true)
	if err != nil {
		t.Fatal(err)
	}
	c := got.Accounts[0].Credits
	if c == nil || *c.LeftUSD != 72.6 || *c.MonthlyUSD != 100 || c.ResetsText != "Dec 1" || c.Unpriced != 2 || c.Provider != keys1 {
		t.Fatalf("credits = %+v", c)
	}
	if got.Accounts[1].Credits != nil {
		t.Errorf("an account without a key has credits: %+v", got.Accounts[1].Credits)
	}
}

// TestAccountsPooledCredits: the pooled credits summary and the per-key hold
// and pooled spend reach the Usage JSON; a plugin that sends none of it
// gives none.
func TestAccountsPooledCredits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	old, err := newEnv(t).svc.ClaudeAccounts(ctx, bob, backendMain, true)
	if err != nil || old.Credits != nil {
		t.Fatalf("old plugin: credits = %+v, %v", old.Credits, err)
	}
	e := newEnv(t)

	until := time.Date(2026, 11, 20, 21, 40, 0, 0, time.UTC)
	yes, no := true, false
	e.plugin.Lock()
	e.plugin.Pooled = &claude.PooledCredits{Provider: hub.ClaudeCreditsProvider, Keys: 2, TotalLeftUSD: pct(62.5), TotalMonthlyUSD: pct(200),
		TotalSpentUSD: pct(137.5), PooledSpentUSD: pct(40), Next: account}
	e.plugin.Credits[account] = &claude.Credits{Provider: keys1, MonthlyUSD: pct(100), SpentUSD: pct(27.4), LeftUSD: pct(72.6),
		PooledSpentUSD: pct(12), HeldUntil: until, HeldReason: "rate_limit", Available: &no}
	e.plugin.Credits["account2"] = &claude.Credits{Provider: "claude-api-account2", Available: &yes}
	e.plugin.Unlock()
	got, err := e.svc.ClaudeAccounts(ctx, bob, backendMain, true)
	if err != nil {
		t.Fatal(err)
	}
	c := got.Credits
	if c == nil || c.Provider != hub.ClaudeCreditsProvider || c.Keys != 2 || *c.TotalLeftUSD != 62.5 || *c.TotalMonthlyUSD != 200 ||
		*c.TotalSpentUSD != 137.5 || *c.PooledSpentUSD != 40 || c.Next != account || c.NextLabel != "Claude (account1)" {
		t.Fatalf("pooled credits = %+v", c)
	}
	a := got.Accounts[0].Credits
	if a == nil || *a.PooledSpentUSD != 12 || !a.HeldUntil.Equal(until) || a.HeldReason != "rate_limit" || a.HeldText == "" ||
		a.Available == nil || *a.Available {
		t.Fatalf("held key = %+v", a)
	}
	b := got.Accounts[1].Credits
	if b == nil || !b.HeldUntil.IsZero() || b.HeldReason != "" || b.HeldText != "" || b.PooledSpentUSD != nil || b.Available == nil || !*b.Available {
		t.Fatalf("free key = %+v", b)
	}
	// Without usage the summary is not shown.
	e2 := newEnv(t)
	e2.plugin.Lock()
	e2.plugin.Pooled = e.plugin.Pooled
	e2.plugin.Unlock()
	if got, err = e2.svc.ClaudeAccounts(ctx, bob, backendMain, false); err != nil || got.Credits != nil {
		t.Fatalf("no usage: credits = %+v, %v", got.Credits, err)
	}
}

// TestClaudePoolCredits: fallback and ran_on_credits pass through, and a
// fallback keeps the empty account without the default message.
func TestClaudePoolCredits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	at := time.Date(2026, 11, 20, 15, 0, 0, 0, time.UTC)
	e.plugin.Lock()
	e.plugin.Pools["fall"] = claude.Pool{Fallback: &claude.Fallback{Provider: hub.ClaudeCreditsProvider, Account: caam, Label: caam,
		APIProvider: keysCaam, LeftUSD: pct(62), Message: "All accounts are at their limit."}}
	e.plugin.Pools["ran"] = claude.Pool{Account: account, RanOnCredits: &claude.RanOnCredits{Account: caam, Label: caam,
		APIProvider: keysCaam, At: at, Model: opus, LeftUSD: pct(62)}}
	e.plugin.Unlock()

	got, err := e.svc.ClaudePool(ctx, bob, backendMain, "fall", "")
	f := got.Fallback
	if err != nil || got.Account != "" || got.Message != "" || f == nil || f.Account != caam || f.APIProvider != keysCaam ||
		*f.LeftUSD != 62 || f.Message == "" {
		t.Fatalf("fallback pool = %+v, %v", got, err)
	}
	got, err = e.svc.ClaudePool(ctx, bob, backendMain, "ran", "")
	r := got.RanOnCredits
	if err != nil || got.Account != account || got.Fallback != nil || r == nil || r.Account != caam || !r.At.Equal(at) ||
		r.Model != opus || *r.LeftUSD != 62 {
		t.Fatalf("ran pool = %+v, %v", got, err)
	}
	// An old plugin's empty answer keeps the default line.
	got, err = e.svc.ClaudePool(ctx, bob, backendMain, "none", "")
	if err != nil || got.Fallback != nil || got.RanOnCredits != nil || got.Message == "" {
		t.Fatalf("plain pool = %+v, %v", got, err)
	}
}

func TestNewChatModels(t *testing.T) {
	const (
		sonnet = "claude-sonnet-5-5[1m]"
		newer  = "claude-sonnet-5-6[1m]"
		gone   = "claude-sonnet-5-4[1m]"
	)
	t.Parallel()
	e := newEnv(t)
	yes, no := true, false
	e.chatgpt.Lock()
	e.chatgpt.Model, e.chatgpt.Provider, e.chatgpt.ContextLength = sonnet, hub.ClaudePoolProvider, 1000000
	e.chatgpt.Rows = []claude.ProviderRow{
		{Slug: hub.ClaudePoolProvider, Name: "Claude", Authenticated: &yes, Models: []string{sonnet, opus, gone, newer},
			UnavailableModels: []string{gone}, Capabilities: map[string]claude.ModelCapabilities{opus: {Reasoning: true}}},
		{Slug: "cloud", Authenticated: &no, Models: []string{"remote"}},
	}
	e.chatgpt.Unlock()

	got, err := e.svc.NewChatModels(context.Background(), alice, backendMain)
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != sonnet || got.Provider != hub.ClaudePoolProvider || got.ContextLength != 1000000 {
		t.Fatalf("default = %+v", got)
	}
	var pool *hub.ModelProvider
	for i, p := range got.Providers {
		if p.ID == "cloud" {
			t.Errorf("an unauthenticated provider is offered: %+v", p)
		}
		if p.ID == hub.ClaudePoolProvider {
			pool = &got.Providers[i]
		}
	}
	if pool == nil || len(pool.Models) != 3 || pool.Models[0].ID != opus ||
		pool.Models[1].ID != newer || pool.Models[2].ID != sonnet {
		t.Fatalf("pool = %+v", pool)
	}
	if _, err := e.svc.NewChatModels(context.Background(), bob, other); !errors.Is(err, hub.ErrNoClaude) {
		t.Errorf("a backend without the dashboard route = %v", err)
	}
	if _, err := e.svc.NewChatModels(context.Background(), alice, solo); !errors.Is(err, hub.ErrForbidden) {
		t.Errorf("a backend alice cannot use = %v", err)
	}
}

func TestPresent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	creds := func(u string) device.Requester {
		return gateway.NewDialer(gateway.Credentials{BaseURL: u, Provider: "basic", Username: "hub", Password: "pw"})
	}
	bare := gatewaytest.New("hub", "pw")
	t.Cleanup(bare.Close)
	with := gatewaytest.New("hub", "pw")
	t.Cleanup(with.Close)
	claudetest.New(with)
	svc := func(r map[string]device.Requester) *claude.Service {
		return claude.New(claude.Options{Access: access{}, Requesters: r})
	}
	if svc(map[string]device.Requester{other: creds(bare.URL())}).Present(ctx, bob) {
		t.Error("a Hermes without the plugin is present")
	}
	if svc(nil).Present(ctx, bob) {
		t.Error("no backends is present")
	}
	both := svc(map[string]device.Requester{other: creds(bare.URL()), backendMain: creds(with.URL())})
	if !both.Present(ctx, bob) {
		t.Error("a Hermes with the plugin is not present")
	}
	if both.Present(ctx, "carol") {
		t.Error("a user without access sees accounts")
	}
	if both.Present(ctx, alice) != true {
		t.Error("alice uses the backend with the plugin")
	}
	if svc(map[string]device.Requester{other: creds(bare.URL())}).Present(ctx, alice) {
		t.Error("alice has no access to other")
	}
}

// The page writes reset times in the viewer's zone, so the API carries each
// as an ISO 8601 time in UTC next to the text.
func TestUsageJSONHasISOTimes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.plugin.SetLoggedIn(account, true, aliceEmail)
	e.plugin.Lock()
	e.plugin.Usages[account] = claude.Usage{Windows: []claude.Window{
		{Kind: "weekly_all", Label: currentWeek, UsedPercent: pct(40), ResetsAt: time.Date(2026, 11, 16, 14, 0, 0, 0, time.UTC)}}}
	e.plugin.Unlock()
	got, err := e.svc.ClaudeAccounts(context.Background(), bob, backendMain, true)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"resets_at":"2026-11-16T14:00:00Z"`) {
		t.Errorf("resets_at is not an ISO time: %s", raw)
	}
}

// carol is a Claude admin of backendMain without access to it: she gets its
// Claude accounts, their usage and the sign-in, and nothing else of it.
func TestAdminWithoutAccess(t *testing.T) {
	t.Parallel()
	const carol = "carol"
	e := newEnvAdmins(t, map[string][]string{backendMain: {alice, carol}, other: {carol}})
	ctx := context.Background()
	e.plugin.SetLoggedIn(account, true, aliceEmail)
	e.chatgpt.Lock()
	e.chatgpt.Row, e.chatgpt.Cold = codexRow(12, 2), 1
	e.chatgpt.Unlock()

	got, err := e.svc.ClaudeAccounts(ctx, carol, backendMain, true)
	if err != nil || !got.Admin || len(got.Accounts) != 2 {
		t.Fatalf("accounts = %+v %v, want the two Claude accounts and no ChatGPT", got, err)
	}
	for _, a := range got.Accounts {
		if a.ID == claude.ChatGPTAccount {
			t.Fatalf("ChatGPT plan shown to an admin without access: %+v", a)
		}
	}
	if _, err := e.svc.ClaudeUsage(ctx, carol, backendMain, account, true); err != nil {
		t.Errorf("usage: %v", err)
	}
	if _, err := e.svc.ClaudeUsage(ctx, carol, backendMain, claude.ChatGPTAccount, true); !errors.Is(err, hub.ErrForbidden) {
		t.Errorf("ChatGPT usage: %v", err)
	}
	if _, err := e.svc.StartSignIn(ctx, carol, backendMain, account); err != nil {
		t.Errorf("start: %v", err)
	}
	if _, err := e.svc.SignInState(ctx, carol, backendMain, account); err != nil {
		t.Errorf("state: %v", err)
	}
	if _, err := e.svc.CancelSignIn(ctx, carol, backendMain, account); err != nil {
		t.Errorf("cancel: %v", err)
	}
	// What is not the accounts stays closed.
	if _, err := e.svc.ClaudePool(ctx, carol, backendMain, "s1", "m"); !errors.Is(err, hub.ErrForbidden) {
		t.Errorf("pool: %v", err)
	}
	// Not an admin of solo: refused as before. Admin of other, which has
	// no plugin: no Claude.
	if _, err := e.svc.ClaudeAccounts(ctx, carol, solo, false); !errors.Is(err, hub.ErrForbidden) {
		t.Errorf("solo: %v", err)
	}
	if _, err := e.svc.StartSignIn(ctx, "mallory", backendMain, account); !errors.Is(err, hub.ErrForbidden) {
		t.Errorf("mallory: %v", err)
	}
	if _, err := e.svc.ClaudeAccounts(ctx, "mallory", backendMain, false); !errors.Is(err, hub.ErrForbidden) {
		t.Errorf("mallory accounts: %v", err)
	}
	if bs := e.svc.AdminBackends(ctx, carol); len(bs) != 2 || bs[0] != (hub.Backend{ID: backendMain, Name: "Main PC"}) || bs[1].ID != other || bs[1].Name != other {
		t.Errorf("carol's admin backends = %+v", bs)
	}
	if bs := e.svc.AdminBackends(ctx, alice); len(bs) != 0 {
		t.Errorf("alice uses the backend, admin backends = %+v", bs)
	}
	if bs := e.svc.AdminBackends(ctx, "mallory"); len(bs) != 0 {
		t.Errorf("mallory's admin backends = %+v", bs)
	}
	if !e.svc.Present(ctx, carol) {
		t.Error("an admin without access does not see the Claude pages")
	}
}
