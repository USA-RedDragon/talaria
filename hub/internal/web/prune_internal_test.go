package web

import (
	"errors"
	"testing"
	"time"
)

// A marked chat Hermes says still exists is not asked about again for hours: asking
// every 5 minutes about each of a user's ~140 older marked chats was most of the
// gateway's session.info calls. One the hub could not ask about is asked again soon.
func TestPruneAsksAgainLateAboutChatsThatExist(t *testing.T) {
	t.Parallel()
	now := time.Now()
	if got := nextPruneAsk(now, true, nil); got.Sub(now) < 6*time.Hour {
		t.Fatalf("an existing chat is asked about again after %s", got.Sub(now))
	}
	if got := nextPruneAsk(now, false, errors.New("down")); got.Sub(now) > 10*time.Minute {
		t.Fatalf("a chat the hub could not ask about waits %s", got.Sub(now))
	}
}
