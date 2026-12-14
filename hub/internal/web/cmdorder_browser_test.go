package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

const (
	orderBusy   = "busy"
	orderOther  = "other"
	orderTitle  = "Busy chat"
	orderEarly  = "earlier"
	orderAnswer = "earlier answer"
)

// addBusyAndOther adds a chat whose turn runs and a second chat to leave it
// for. lastStamp is the time (Unix seconds) of the busy chat's last row.
func addBusyAndOther(e *hubEnv, lastStamp float64) {
	e.gw.AddSession(&gatewaytest.Session{ID: orderBusy, Title: orderTitle, Live: true, Running: true, StartedAt: 900, Messages: []map[string]any{
		{kRole: roleUser, kText: orderEarly, kTimestamp: 1764540000.0},
		{kRole: roleAssistant, kText: orderAnswer, kTimestamp: lastStamp}}})
	e.gw.AddSession(&gatewaytest.Session{ID: orderOther, Title: titleOther, Live: true, StartedAt: 800, Messages: []map[string]any{
		{kRole: roleUser, kText: textHello, kTimestamp: 1764540000.0}, {kRole: roleAssistant, kText: "other answer", kTimestamp: 1764540001.0}}})
}

// Slash commands sent in a quick row while a turn runs, and their results,
// stay in send order: live, and when the page draws the chat again from a
// snapshot. testdata/cmdorder/run.js drives the real page in headless Chrome.
func TestQuickSlashCommandsKeepSendOrder(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	e := setup(t)
	// The running turn has stored a row stamped after the commands are sent, as
	// a turn does while it works: a command belongs above it.
	addBusyAndOther(e, float64(time.Now().Add(time.Hour).Unix()))
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "cmdorder", "run.js"), bin, e.url, t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// /goal commands sent while a turn runs, with their replies, show once, in
// send order and as received (not dimmed as unsent), live, after the reader
// leaves the chat and comes back, and after a reload, from the rows Hermes
// stored. testdata/goalrows/run.js drives the real page in headless Chrome.
func TestGoalCommandsShowAckedAfterComingBack(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	e := setup(t)
	e.gw.RecordsCommands = true
	e.gw.QueueWhileRunning = true
	addBusyAndOther(e, 1764540001.0)
	e.gw.AddSession(&gatewaytest.Session{ID: "goalbusy", Title: "Goal chat", Live: true, Running: true, StartedAt: 950, Goal: "ship it", Messages: []map[string]any{
		{kRole: roleUser, kText: orderEarly, kTimestamp: 1764540000.0},
		{kRole: roleAssistant, kText: orderAnswer, kTimestamp: 1764540001.0}}})
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "goalrows", "run.js"), bin, e.url, t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
