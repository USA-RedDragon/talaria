package telegram_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/notify"
	"github.com/USA-RedDragon/talaria/hub/internal/telegram"
)

const (
	kCommand    = "command"
	kKind       = "kind"
	kQuestion   = "question"
	chatGroup   = "group"
	kPromptID   = "prompt_id"
	kChoices    = "choices"
	beName      = "Cluster"
	mMarkup     = "editMessageReplyMarkup"
	kCallback   = "callback_data"
	msgNotYours = "You are not allowed to answer this request."
	msgGone     = "This request is no longer pending."
)

func data(b map[string]any) string {
	s, _ := b[kCallback].(string)
	return s
}

func labels(c tgCall) []string {
	btns := c.buttons()
	out := make([]string, 0, len(btns))
	for _, b := range btns {
		s, _ := b[kText].(string)
		out = append(out, s)
	}
	return out
}

// waitAnswerText waits for a callback answer with text.
func (f *fakeTelegram) waitAnswerText(text string) {
	f.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, c := range f.snapshot() {
			if c.Method == mAnswer && c.Params[kText] == text {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatalf("no callback answer %q; calls: %+v", text, f.snapshot())
}

func (h *fakeHub) waitAnswer(t *testing.T) answerCall {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := h.answersCopy(); len(got) >= 1 {
			return got[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no answer, got %+v", h.answersCopy())
	return answerCall{}
}

func TestApprovalOffersEveryChoice(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindApprovalRequest, map[string]any{kPromptID: "a1", kKind: "approval", kCommand: "ls",
		kChoices: []string{hub.ChoiceOnce, hub.ChoiceDeny, "session", "always"}})
	req := h.tg.wait(mSend, "Needs you")
	if got := labels(req); !slices.Equal(got, []string{lblOnce, lblDeny, lblChat, lblAlways}) {
		t.Fatalf("labels = %v", got)
	}
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(req.buttons()[3]))
	h.tg.wait(mEdit, "<b>Always approved</b>")
	if got := h.hub.waitAnswer(t); got.Answer.Choice != hub.ChoiceAlways || got.PromptID != "a1" || got.Via != hub.AnsweredInTelegram {
		t.Fatalf("answer = %+v", got)
	}
}

func TestMultiSelectQuestion(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindClarifyRequest, map[string]any{kPromptID: "q1", kKind: hub.PromptClarify, kQuestion: "Which <envs>?",
		kChoices: []string{envStaging, envProd, envDev}, keyMulti: true})
	req := h.tg.wait(mSend, "Which &lt;envs&gt;?")
	if got := labels(req); !slices.Equal(got, []string{envStaging, envProd, envDev, "Send", "Other (type your own)", "Skip"}) {
		t.Fatalf("labels = %v", got)
	}
	btns := req.buttons()
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(btns[3]))
	h.tg.waitAnswerText("Pick at least one answer first.")
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(btns[0]))
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(btns[2]))
	marks := h.tg.waitN(mMarkup, "", 2)
	if got := labels(marks[1]); got[0] != "✓ staging" || got[2] != "✓ dev" || got[1] != "prod" {
		t.Fatalf("toggled labels = %v", got)
	}
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(btns[3]))
	// The card keeps every choice with the picks checked, and says when and where.
	done := h.tg.wait(mEdit, "Answered at ")
	for _, want := range []string{"☑ staging", "☐ prod", "☑ dev", "☐ Other (type your own)", "(on Telegram)"} {
		if !strings.Contains(done.text(), want) {
			t.Fatalf("card %q lacks %q", done.text(), want)
		}
	}
	if got := h.hub.waitAnswer(t); !slices.Equal(got.Answer.Picks, []string{envStaging, "dev"}) {
		t.Fatalf("answer = %+v", got)
	}
}

func TestReplyAnswersQuestion(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindClarifyRequest, map[string]any{kPromptID: "q2", kKind: hub.PromptClarify, kQuestion: "Name it", kChoices: []string{}})
	req := h.tg.wait(mSend, "Name it")
	markup, _ := req.Params["reply_markup"].(map[string]any)
	if markup["force_reply"] != true || len(req.buttons()) != 0 {
		t.Fatalf("a question without choices should ask for a reply: %+v", req.Params)
	}
	h.tg.say(dm(aliceTG), aliceTG, "not an answer")
	h.hub.waitPrompt(t, 2)
	h.tg.replyTo(dm(aliceTG), aliceTG, req.ResultID, "Bluebird")
	edit := h.tg.wait(mEdit, "☑ Other: Bluebird")
	if edit.messageID() != req.ResultID || !strings.Contains(edit.text(), "Name it") || !strings.Contains(edit.text(), "(on Telegram)") {
		t.Fatalf("edit = %+v", edit)
	}
	if got := h.hub.waitAnswer(t); got.Answer.Text != "Bluebird" || got.PromptID != "q2" {
		t.Fatalf("answer = %+v", got)
	}
	if p := h.hub.promptsCopy(); len(p) != 2 || p[1].Text != "not an answer" {
		t.Fatalf("prompts = %+v", p)
	}
	h.tg.replyTo(dm(aliceTG), aliceTG, req.ResultID, "again")
	h.hub.waitPrompt(t, 3)
	if n := len(h.hub.answersCopy()); n != 1 {
		t.Fatalf("a reply to an answered question answered it again: %d answers", n)
	}
}

func TestOtherAnswerAsksForReply(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindClarifyRequest, map[string]any{kPromptID: "q3", kKind: hub.PromptClarify, kQuestion: "Branch?",
		kChoices: []string{"main", branchFixCI}})
	req := h.tg.wait(mSend, "Branch?")
	if got := labels(req); !slices.Equal(got, []string{"main", branchFixCI, "Other (type your own)", "Skip"}) {
		t.Fatalf("labels = %v", got)
	}
	if !strings.Contains(req.text(), "Or reply to this message") {
		t.Fatalf("question = %q", req.text())
	}
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(req.buttons()[2]))
	ask := h.tg.wait(mSend, "Reply to this message with your answer to")
	if markup, _ := ask.Params["reply_markup"].(map[string]any); markup["force_reply"] != true {
		t.Fatalf("ask = %+v", ask.Params)
	}
	h.tg.replyTo(dm(aliceTG), bobTG, ask.ResultID, "bobs-branch")
	h.tg.wait(mSend, msgNotYours)
	h.tg.replyTo(dm(aliceTG), aliceTG, ask.ResultID, "fix-ci-2")
	edit := h.tg.wait(mEdit, "☑ Other: fix-ci-2")
	if edit.messageID() != req.ResultID {
		t.Fatalf("edited %d, the question is %d", edit.messageID(), req.ResultID)
	}
	// The choices that were offered stay, none of them checked.
	for _, want := range []string{"☐ main", "☐ " + branchFixCI} {
		if !strings.Contains(edit.text(), want) {
			t.Fatalf("card %q lacks %q", edit.text(), want)
		}
	}
	if got := h.hub.waitAnswer(t); got.Answer.Text != "fix-ci-2" {
		t.Fatalf("answer = %+v", got)
	}
}

func TestPromptSettledElsewhere(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindApprovalRequest, map[string]any{kPromptID: "a2", kCommand: "ls"})
	req := h.tg.wait(mSend, "Needs you")
	h.hub.emit(t, sid, "approval.settled", map[string]any{kPromptID: "a2"})
	edit := h.tg.wait(mEdit, "<b>Answered elsewhere</b>")
	if edit.messageID() != req.ResultID || edit.Params["reply_markup"] != nil || !strings.Contains(edit.text(), "<pre>ls</pre>") {
		t.Fatalf("edit = %+v", edit)
	}
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(req.buttons()[0]))
	h.tg.waitAnswerText(msgGone)
	h.hub.emit(t, sid, hub.KindApprovalRequest, map[string]any{kPromptID: "a4", kCommand: "make deploy"})
	h.hub.emit(t, sid, "approval.cancelled", map[string]any{"request_ids": []string{"a4"}})
	h.tg.wait(mEdit, "<b>Cancelled</b>")
}

func TestSnapshotShowsPendingPrompts(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.mu.Lock()
	h.hub.pending = map[string]bool{"a9": true}
	h.hub.mu.Unlock()
	h.hub.emit(t, sid, hub.KindSnapshot, hub.Snapshot{SessionID: sid, Prompts: []json.RawMessage{
		json.RawMessage(`{"kind":"approval","prompt_id":"old","command":"stale step","choices":["once","deny"]}`),
		json.RawMessage(`{"kind":"approval","prompt_id":"a9","command":"open example.com","choices":["once","deny","session","always"]}`),
	}})
	req := h.tg.wait(mSend, "open example.com")
	if got := labels(req); !slices.Equal(got, []string{lblOnce, lblDeny, lblChat, lblAlways}) {
		t.Fatalf("labels = %v", got)
	}
	time.Sleep(50 * time.Millisecond)
	if got := h.tg.find(mSend, "stale step"); len(got) != 0 {
		t.Fatalf("a settled prompt of the snapshot was shown: %+v", got)
	}
}

func TestPromptExpires(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindApprovalRequest, map[string]any{kPromptID: "a5", kCommand: "migrate", "timeout_s": 0.05})
	req := h.tg.wait(mSend, "Needs you")
	edit := h.tg.wait(mEdit, "<b>Expired</b>")
	if edit.messageID() != req.ResultID || edit.Params["reply_markup"] != nil || !strings.Contains(edit.text(), "migrate") {
		t.Fatalf("edit = %+v", edit)
	}
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(req.buttons()[0]))
	h.tg.waitAnswerText(msgGone)
}

type fakeNotices struct {
	mu   sync.Mutex
	recs map[string]hub.NoticeRecord
	msgs map[string][]hub.NoticeMessage
}

// fakeAnswers is a fakeNotices that also has the answers the hub
// recorded, by prompt ID.
type fakeAnswers struct {
	fakeNotices
	answers map[string]hub.PromptAnswer
	claimed map[string]hub.ApprovalOutcome
}

func (f *fakeAnswers) ClaimedOutcome(_ context.Context, _, promptID string) (hub.ApprovalOutcome, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.claimed[promptID]
	return o, ok, nil
}

func (f *fakeAnswers) PromptAnswer(_ context.Context, _, promptID string) (hub.PromptAnswer, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.answers[promptID]
	return a, ok, nil
}

func (f *fakeNotices) Notice(_ context.Context, id string) (hub.NoticeRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.recs[id]
	return r, ok, nil
}

func (f *fakeNotices) NoticeMessages(_ context.Context, id string) ([]hub.NoticeMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.msgs[id]), nil
}

func (f *fakeNotices) NoticeForMessage(_ context.Context, chatID, messageID int64) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, msgs := range f.msgs {
		for _, m := range msgs {
			if m.ChatID == chatID && m.MessageID == messageID {
				return id, true, nil
			}
		}
	}
	return "", false, nil
}

func TestReplyToStoredNoticeAnswersIt(t *testing.T) {
	t.Parallel()
	rec := hub.NoticeRecord{ID: "nQ", User: userAlice, Kind: hub.NoticeQuestion, BackendID: beCluster, SessionID: "s4",
		PromptID: "q4", Prompt: &hub.PromptInfo{ID: "q4", Kind: hub.PromptClarify, Question: "Which branch?"}}
	notices := &fakeNotices{recs: map[string]hub.NoticeRecord{rec.ID: rec},
		msgs: map[string][]hub.NoticeMessage{rec.ID: {{ChatID: aliceTG, MessageID: 4242}}}}
	h := startBotNotices(t, nil, newFakeState(), nil, notices)
	h.tg.replyTo(dm(aliceTG), aliceTG, 4242, "/stop")
	h.tg.wait(mSend, "No session is attached.")
	h.tg.replyTo(dm(aliceTG), aliceTG, 4242, branchFixCI)
	if got := h.hub.waitAnswer(t); got.Answer.Text != branchFixCI || got.PromptID != "q4" || got.SessionID != "s4" {
		t.Fatalf("answer = %+v", got)
	}
	if edit := h.tg.wait(mEdit, "☑ Other: fix-ci"); edit.messageID() != 4242 {
		t.Fatalf("edit = %+v", edit)
	}
	if n := len(h.hub.promptsCopy()); n != 0 {
		t.Fatalf("the reply also went in as a prompt: %d", n)
	}
}

func TestNoticeButtonsAnswerOnlyForTheirPerson(t *testing.T) {
	t.Parallel()
	q := "Ship it?"
	rec := hub.NoticeRecord{ID: "nAbc", User: userAlice, Kind: hub.NoticeQuestion, BackendID: beCluster, SessionID: "s9",
		PromptID: "q9", Prompt: &hub.PromptInfo{ID: "q9", Kind: hub.PromptClarify, Question: q, Choices: []string{"yes", "no"}}}
	notices := &fakeNotices{recs: map[string]hub.NoticeRecord{rec.ID: rec}, msgs: map[string][]hub.NoticeMessage{}}
	h := startBotNotices(t, nil, newFakeState(), nil, notices)
	id, err := h.bot.SendNotice(context.Background(), aliceTG, notify.Message{Record: rec, Title: "Deploy <prod>", Backend: beName,
		URL: "https://hub.example/#/s/cluster/s9"})
	if err != nil || id == 0 {
		t.Fatalf("send = %d, %v", id, err)
	}
	notices.mu.Lock()
	notices.msgs[rec.ID] = []hub.NoticeMessage{{ChatID: aliceTG, MessageID: id}}
	notices.mu.Unlock()
	sent := h.tg.wait(mSend, "A question needs your answer")
	for _, want := range []string{"Deploy &lt;prod&gt;", "Cluster", "Ship it?", `href="https://hub.example/#/s/cluster/s9"`} {
		if !strings.Contains(sent.text(), want) {
			t.Fatalf("notice %q lacks %q", sent.text(), want)
		}
	}
	yes := data(sent.buttons()[0])
	if !strings.HasPrefix(yes, "nq:nAbc:") {
		t.Fatalf("callback = %q", yes)
	}
	h.tg.press(dm(bobTG), bobTG, id, yes)
	h.tg.waitAnswerText(msgNotYours)
	h.tg.press(dm(aliceTG), aliceTG, id+1, yes)
	h.tg.waitAnswerText(msgGone)
	h.tg.press(dm(aliceTG), aliceTG, id, "nq:forged:0")
	if len(h.hub.answersCopy()) != 0 {
		t.Fatalf("answered: %+v", h.hub.answersCopy())
	}
	h.tg.press(dm(aliceTG), aliceTG, id, yes)
	got := h.hub.waitAnswer(t)
	if all := h.hub.answersCopy(); len(all) != 1 || got.User != userAlice || got.SessionID != "s9" || !slices.Equal(got.Answer.Picks, []string{"yes"}) {
		t.Fatalf("answers = %+v", all)
	}
}

func TestSettledShowsNoticeOutcome(t *testing.T) {
	t.Parallel()
	h := startBotNotices(t, nil, newFakeState(), nil, &fakeNotices{})
	h.bot.Settled(context.Background(), hub.NoticeRecord{ID: "n0"}, false, []hub.NoticeMessage{{ChatID: aliceTG, MessageID: 77}})
	c := h.tg.wait(mMarkup, "")
	if c.messageID() != 77 || c.Params["reply_markup"] != nil {
		t.Fatalf("markup edit = %+v", c)
	}
	rec := hub.NoticeRecord{ID: "n1", User: userAlice, Kind: hub.NoticeApproval, BackendID: beCluster, SessionID: "s1",
		PromptID: "a1", Prompt: &hub.PromptInfo{ID: "a1", Kind: hub.PromptApproval, Command: "rm -rf build", Choices: []string{hub.ChoiceOnce, hub.ChoiceDeny}},
		CreatedAt: time.Now()}
	id, err := h.bot.SendNotice(context.Background(), aliceTG, notify.Message{Record: rec, Backend: beName})
	if err != nil {
		t.Fatal(err)
	}
	h.bot.Settled(context.Background(), rec, false, []hub.NoticeMessage{{ChatID: aliceTG, MessageID: id}})
	edit := h.tg.wait(mEdit, "Answered elsewhere")
	if edit.messageID() != id || edit.Params["reply_markup"] != nil || !strings.Contains(edit.text(), "rm -rf build") {
		t.Fatalf("edit = %+v", edit)
	}
	h.bot.Settled(context.Background(), rec, true, []hub.NoticeMessage{{ChatID: aliceTG, MessageID: 90}})
	h.tg.wait(mEdit, "Cancelled")
	rec.Prompt.Timeout, rec.CreatedAt = 60, time.Now().Add(-2*time.Minute)
	h.bot.Settled(context.Background(), rec, false, []hub.NoticeMessage{{ChatID: aliceTG, MessageID: 91}})
	h.tg.wait(mEdit, "No answer in 1m")
}

func TestApprovalOutcomeInAttachedChat(t *testing.T) {
	t.Parallel()
	answers := &fakeAnswers{answers: map[string]hub.PromptAnswer{"a2": {Choice: hub.ChoiceAlways, Via: hub.AnsweredInHub}}}
	h := startBotNotices(t, nil, newFakeState(), nil, answers)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindApprovalRequest, map[string]any{kPromptID: "a2", kCommand: "ls"})
	req := h.tg.wait(mSend, "Needs you")
	h.hub.emit(t, sid, "approval.settled", map[string]any{kPromptID: "a2"})
	edit := h.tg.wait(mEdit, "<b>Allowed always (in the hub)</b>")
	if edit.messageID() != req.ResultID || edit.Params["reply_markup"] != nil || !strings.Contains(edit.text(), "<pre>ls</pre>") {
		t.Fatalf("edit = %+v", edit)
	}
	h.hub.emit(t, sid, hub.KindApprovalRequest, map[string]any{kPromptID: "a3", kCommand: "make deploy"})
	req = h.tg.wait(mSend, "make deploy")
	h.hub.emit(t, sid, "approval.settled", map[string]any{kPromptID: "a3"})
	if edit := h.tg.wait(mEdit, "Answered in another app."); edit.messageID() != req.ResultID {
		t.Fatalf("edit = %+v", edit)
	}
	h.hub.emit(t, sid, hub.KindApprovalOutcome, hub.ApprovalOutcome{PromptID: "a9", Allowed: true, Via: hub.AnsweredElsewhere})
	h.hub.emit(t, sid, hub.KindApprovalOutcome, hub.ApprovalOutcome{PromptID: "a3", Allowed: false, Via: hub.AnsweredElsewhere})
	edit = h.tg.wait(mEdit, "<b>Denied (in another app)</b>")
	if edit.messageID() != req.ResultID || !strings.Contains(edit.text(), "make deploy") || strings.Contains(edit.text(), "Answered") {
		t.Fatalf("edit = %+v", edit)
	}
	h.hub.emit(t, sid, hub.KindApprovalRequest, map[string]any{kPromptID: "a4", kCommand: "make clean"})
	h.tg.wait(mSend, "make clean")
	h.hub.emit(t, sid, "approval.cancelled", map[string]any{"request_ids": []string{"a4"}})
	h.tg.wait(mEdit, "<b>Cancelled</b>")
	h.hub.emit(t, sid, hub.KindApprovalOutcome, hub.ApprovalOutcome{PromptID: "a4", Allowed: true, Via: hub.AnsweredElsewhere})
	h.hub.emit(t, sid, hub.KindApprovalOutcome, hub.ApprovalOutcome{PromptID: "a3", Allowed: true, Via: hub.AnsweredElsewhere})
	h.hub.emit(t, sid, hub.KindApprovalRequest, map[string]any{kPromptID: "a5", kCommand: "sync"})
	h.tg.wait(mSend, "sync")
	if n := len(h.tg.find(mEdit, "")); n != 4 {
		t.Fatalf("%d edits, want 4", n)
	}
}

func TestNoticeApprovalOutcome(t *testing.T) {
	t.Parallel()
	answers := &fakeAnswers{answers: map[string]hub.PromptAnswer{
		"a1": {Choice: hub.ChoiceDeny, Via: hub.AnsweredInTelegram},
		"a2": {Choice: hub.ChoiceOnce, Via: hub.AnsweredOnDevice, Device: "laptop"},
		"a3": {Choice: hub.ChoiceSession, Via: hub.AnsweredInHub},
	}}
	h := startBotNotices(t, nil, newFakeState(), nil, answers)
	ctx := context.Background()
	notice := func(id string) (hub.NoticeRecord, []hub.NoticeMessage) {
		rec := hub.NoticeRecord{ID: "n-" + id, User: userAlice, Kind: hub.NoticeApproval, BackendID: beCluster, SessionID: "s1",
			PromptID: id, Prompt: &hub.PromptInfo{ID: id, Kind: hub.PromptApproval, Command: "rm " + id, Choices: []string{hub.ChoiceOnce, hub.ChoiceDeny}},
			CreatedAt: time.Now()}
		msg, err := h.bot.SendNotice(ctx, aliceTG, notify.Message{Record: rec, Backend: beName})
		if err != nil {
			t.Fatal(err)
		}
		return rec, []hub.NoticeMessage{{ChatID: aliceTG, MessageID: msg}}
	}
	for id, head := range map[string]string{"a1": "Denied (in Telegram)", "a2": "Allowed once (on laptop)", "a3": "Allowed for this chat (in the hub)"} {
		rec, msgs := notice(id)
		h.bot.Settled(ctx, rec, false, msgs)
		if edit := h.tg.wait(mEdit, "<b>"+head+"</b>"); edit.messageID() != msgs[0].MessageID || !strings.Contains(edit.text(), "rm "+id) {
			t.Fatalf("edit = %+v", edit)
		}
	}
	rec, msgs := notice("a4")
	h.bot.Settled(ctx, rec, false, msgs)
	h.tg.wait(mEdit, "Answered in another app.")
	h.bot.Outcome(ctx, rec, hub.ApprovalOutcome{PromptID: "a4", Allowed: true, Via: hub.AnsweredElsewhere}, msgs)
	edit := h.tg.wait(mEdit, "<b>Allowed (in another app)</b>")
	if edit.messageID() != msgs[0].MessageID || !strings.Contains(edit.text(), "rm a4") || !strings.Contains(edit.text(), beName) {
		t.Fatalf("edit = %+v", edit)
	}
	rec.Prompt.Timeout, rec.CreatedAt = 60, time.Now().Add(-2*time.Minute)
	h.bot.Settled(ctx, rec, false, []hub.NoticeMessage{{ChatID: aliceTG, MessageID: 991}})
	h.tg.wait(mEdit, "No answer in 1m")
	rec, _ = notice("a1")
	rec.Prompt.Timeout, rec.CreatedAt = 60, time.Now().Add(-2*time.Minute)
	h.bot.Settled(ctx, rec, false, []hub.NoticeMessage{{ChatID: aliceTG, MessageID: 992}})
	if edits := h.tg.find(mEdit, "Denied (in Telegram)"); len(edits) != 2 || edits[1].messageID() != 992 {
		t.Fatalf("an answer at the deadline shows as expired: %+v", edits)
	}
	answers.mu.Lock()
	answers.claimed = map[string]hub.ApprovalOutcome{"a6": {PromptID: "a6", Allowed: false, Via: hub.AnsweredElsewhere}}
	answers.mu.Unlock()
	rec, msgs = notice("a6")
	h.bot.Settled(ctx, rec, false, msgs)
	edits := h.tg.waitN(mEdit, "rm a6", 2)
	if !strings.Contains(edits[0].text(), "Answered in another app.") || !strings.Contains(edits[1].text(), "<b>Denied (in another app)</b>") {
		t.Fatalf("edits = %+v", edits)
	}
}

var _ notify.Telegram = (*telegram.Bot)(nil)

func TestAttachedButtonsOnlyWorkOnTheirMessage(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindApprovalRequest, map[string]any{kPromptID: "a3", kCommand: "ls", kChoices: []string{hub.ChoiceOnce, hub.ChoiceDeny}})
	req := h.tg.wait(mSend, "Needs you")
	allow := data(req.buttons()[0])
	if !strings.HasPrefix(allow, "pa:") {
		t.Fatalf("callback = %q", allow)
	}
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID+1, allow)
	h.tg.waitAnswerText(msgGone)
	key := strings.Split(allow, ":")[1]
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, "ap:"+key+":0")
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, "ap:1:0")
	time.Sleep(100 * time.Millisecond)
	if got := h.hub.answersCopy(); len(got) != 0 {
		t.Fatalf("answered through a stale or old-format button: %+v", got)
	}
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, allow)
	if got := h.hub.waitAnswer(t); got.Answer.Choice != hub.ChoiceOnce {
		t.Fatalf("answer = %+v", got)
	}
}

func TestGroupMemberWithoutAccessCannotToggle(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	group := telegram.Chat{ID: -500, Type: chatGroup}
	h.tg.say(group, aliceTG, "hello")
	sid := h.hub.waitPrompt(t, 1)[0].SessionID
	h.hub.emit(t, sid, hub.KindClarifyRequest, map[string]any{kPromptID: "q5", kKind: hub.PromptClarify, kQuestion: "Which?",
		kChoices: []string{"a", "b"}, keyMulti: true})
	req := h.tg.wait(mSend, "Which?")
	h.tg.press(group, bobTG, req.ResultID, data(req.buttons()[0]))
	h.tg.waitAnswerText(msgNotYours)
	h.tg.press(group, bobTG, req.ResultID, data(req.buttons()[3]))
	h.tg.waitAnswerText(msgNotYours)
}

// Every question has the Other row, whatever the agent sent: a question with
// choices has the button, one without has the reply as its only input, and
// the Other text of a multi-select question goes with the picks.
func TestOtherRowOfEveryQuestion(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindClarifyRequest, map[string]any{kPromptID: "qm", kKind: hub.PromptClarify, kQuestion: "Layouts?",
		kChoices: []string{"Switch", "Game Boy", "NDS"}, keyMulti: true})
	req := h.tg.wait(mSend, "Layouts?")
	btns := req.buttons()
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(btns[0]))
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(btns[2]))
	h.tg.waitN(mMarkup, "", 2)
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(btns[4])) // Other (type your own)
	ask := h.tg.wait(mSend, "Reply to this message with your answer to")
	h.tg.replyTo(dm(aliceTG), aliceTG, ask.ResultID, "SNES")
	card := h.tg.wait(mEdit, "☑ Other: SNES")
	for _, want := range []string{"☑ Switch", "☐ Game Boy", "☑ NDS", "(on Telegram)"} {
		if !strings.Contains(card.text(), want) {
			t.Fatalf("card %q lacks %q", card.text(), want)
		}
	}
	if got := h.hub.waitAnswer(t); !slices.Equal(got.Answer.Picks, []string{"Switch", "NDS"}) || got.Answer.Text != "SNES" {
		t.Fatalf("the Other text did not go with the picks: %+v", got)
	}
}

// A question that ended where the bot could not see it keeps its choices:
// Hermes says how it ended with clarify.settled, a timeout or a withdrawal
// says so, and a subagent's question names the subagent.
const (
	keyMulti     = "multi_select"
	keyOutcome   = "outcome"
	rowDoubleTap = "☐ Double-tap the stick"
)

func TestQuestionCardsOfEndedQuestions(t *testing.T) {
	t.Parallel()
	choices := []string{"Double-tap the stick", "Separate buttons"}
	for name, c := range map[string]struct {
		settled map[string]any
		want    []string
		not     []string
	}{
		"answered in the hub": {map[string]any{keyOutcome: "answered", "answer": "Separate buttons", "answered_at": 1763228160.0, "answered_via": "hub"},
			[]string{rowDoubleTap, "☑ Separate buttons", "Answered at ", "(in the hub)", "<b>Subagent:</b> relift lane"}, nil},
		"typed in the hub": {map[string]any{keyOutcome: "answered", "answer": "Both", "answered_at": 1763228160.0, "answered_via": "hub"},
			[]string{rowDoubleTap, "☑ Other: Both"}, []string{"☑ Separate"}},
		"timed out": {map[string]any{keyOutcome: "timed_out"}, []string{rowDoubleTap, "No answer: timed out after 30m"}, []string{"☑"}},
		"withdrawn": {map[string]any{keyOutcome: "cancelled"}, []string{"Withdrawn"}, []string{"☑"}},
		"unknown":   {map[string]any{}, []string{"☐ Separate buttons", "Answered in the hub or another app"}, []string{"☑"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := startBot(t, nil)
			sid := h.startTurn(t)
			h.hub.emit(t, sid, hub.KindClarifyRequest, map[string]any{kPromptID: "qs", kKind: hub.PromptClarify, kQuestion: "Stick clicks?",
				kChoices: choices, "subagent": "relift lane", "timeout_s": 1800.0})
			h.tg.wait(mSend, "Stick clicks?")
			c.settled[kPromptID] = "qs"
			h.hub.emit(t, sid, "clarify.settled", c.settled)
			card := h.tg.wait(mEdit, c.want[0])
			for _, want := range c.want {
				if !strings.Contains(card.text(), want) {
					t.Errorf("card %q lacks %q", card.text(), want)
				}
			}
			for _, no := range c.not {
				if strings.Contains(card.text(), no) {
					t.Errorf("card %q has %q", card.text(), no)
				}
			}
			if card.Params["reply_markup"] != nil {
				t.Errorf("the buttons stay: %+v", card.Params["reply_markup"])
			}
		})
	}
}

func loginCard(methods ...string) map[string]any {
	return map[string]any{kPromptID: "lg1", kKind: "approval", kCommand: "browser_login", "description": "pod text that is not shown",
		kChoices:      []string{hub.ChoiceOnce, hub.ChoiceDevice, hub.ChoiceDeny},
		"login_grant": map[string]any{"device_id": "d1", "device_name": "upstairs-pc", "host": "portal.example.com", "saved_logins": 3, "methods": methods}}
}

// A sign-in card says the site, the computer and how many saved logins
// Firefox has, with three buttons; Allow once sends the choice with no method.
func TestLoginGrantCard(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindApprovalRequest, loginCard())
	req := h.tg.wait(mSend, "Sign in with the saved login on portal.example.com?")
	for _, want := range []string{"upstairs-pc", "Firefox has 3 saved logins for this site and fills none of them"} {
		if !strings.Contains(req.text(), want) {
			t.Fatalf("card %q lacks %q", req.text(), want)
		}
	}
	if strings.Contains(req.text(), "pod text") {
		t.Fatalf("card shows the pod's text: %q", req.text())
	}
	if got := labels(req); !slices.Equal(got, []string{"Allow once", "Allow on upstairs-pc", "Deny"}) {
		t.Fatalf("labels = %v", got)
	}
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(req.buttons()[0]))
	got := h.hub.waitAnswer(t)
	if got.Answer.Choice != hub.ChoiceOnce || got.Answer.Method != "" || got.Via != hub.AnsweredInTelegram {
		t.Fatalf("answer = %+v", got)
	}
}

// A scheduled job's sign-in card offers the job where other cards offer the
// chat.
func TestLoginGrantCardForAScheduledJob(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	card := loginCard()
	card[kChoices] = []string{hub.ChoiceOnce, hub.ChoiceSession, hub.ChoiceDevice, hub.ChoiceDeny}
	lg, _ := card["login_grant"].(map[string]any)
	lg["job_id"] = "9f2c1ab07d3e"
	h.hub.emit(t, sid, hub.KindApprovalRequest, card)
	req := h.tg.wait(mSend, "Sign in with the saved login on portal.example.com?")
	if got := labels(req); !slices.Equal(got, []string{"Allow once", "Allow for this scheduled job", "Allow on upstairs-pc", "Deny"}) {
		t.Fatalf("labels = %v", got)
	}
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(req.buttons()[1]))
	if got := h.hub.waitAnswer(t); got.Answer.Choice != hub.ChoiceSession {
		t.Fatalf("answer = %+v", got)
	}
}

// A card with post hosts names them.
func TestLoginGrantCardPostHosts(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	card := loginCard()
	lg, _ := card["login_grant"].(map[string]any)
	lg["post_hosts"] = []string{"portal-api.example.com", "b.example.net"}
	h.hub.emit(t, sid, hub.KindApprovalRequest, card)
	req := h.tg.wait(mSend, "Sign in with the saved login on portal.example.com?")
	if want := "<b>Also sends the login to:</b> portal-api.example.com, b.example.net"; !strings.Contains(req.text(), want) {
		t.Fatalf("card %q lacks %q", req.text(), want)
	}
}

// With methods on the card, an allowing button asks which method first, and
// the answer carries the one picked. Deny asks nothing.
func TestLoginGrantMethodPicker(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindApprovalRequest, loginCard("Password", "Email link"))
	req := h.tg.wait(mSend, "Sign in with the saved login")
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(req.buttons()[1]))
	marks := h.tg.wait(mMarkup, "")
	if got := labels(marks); !slices.Equal(got, []string{"No preference", "Password", "Email link"}) {
		t.Fatalf("method labels = %v", got)
	}
	if got := h.hub.answersCopy(); len(got) != 0 {
		t.Fatalf("answered before the method: %+v", got)
	}
	h.tg.press(dm(aliceTG), aliceTG, req.ResultID, data(marks.buttons()[2]))
	got := h.hub.waitAnswer(t)
	if got.Answer.Choice != hub.ChoiceDevice || got.Answer.Method != "Email link" {
		t.Fatalf("answer = %+v", got)
	}
}

func passkeyCard() map[string]any {
	return map[string]any{kPromptID: "pk", kKind: kindApproval, kChoices: []string{hub.ChoiceOnce, hub.ChoiceSession, hub.ChoiceDevice, hub.ChoiceDeny},
		"passkey_grant": map[string]any{"device_id": "d1", "device_name": pcLabel, "rp_id": "login.example.com",
			"origin": "https://login.example.com", "account": "Jacob"}}
}

// A passkey card in Telegram carries the mockup's choices, and says plainly
// that an answer here is unverified: it never claims the sign-ins tell the
// site the person verified.
func TestPasskeyGrantCardIsUnverifiedInTelegram(t *testing.T) {
	t.Parallel()
	h := startBot(t, nil)
	sid := h.startTurn(t)
	h.hub.emit(t, sid, hub.KindApprovalRequest, passkeyCard())
	req := h.tg.wait(mSend, "Let Talaria sign in to login.example.com")
	for _, want := range []string{pcLabel, "Jacob", "Sites that use login.example.com may then be able to sign you in.",
		"Without a fresh sign-in, the approval is unverified. Sites that require verification may refuse to sign you in."} {
		if !strings.Contains(req.text(), want) {
			t.Fatalf("card %q lacks %q", req.text(), want)
		}
	}
	if strings.Contains(req.text(), "tell the site you verified it") {
		t.Fatalf("an unverified card claims verification: %q", req.text())
	}
	if got := labels(req); !slices.Equal(got, []string{"Once", "This chat", "Always for this site", lblDeny}) {
		t.Fatalf("labels = %v", got)
	}
}

const pcLabel = "upstairs-pc"
const kindApproval = "approval"
