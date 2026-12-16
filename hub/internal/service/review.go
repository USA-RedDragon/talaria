package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/google/uuid"
)

// The Leftovers page's "Tidy up" asks a chat's agent to review its leftovers
// in one short turn. The text comes from the plugin; the hub submits it as
// an injected kind, so the row is Hermes' and never the user's message. A
// chat that runs a turn (or is restarting) is not an error: the review waits
// in the command queue, invisible in the chat, and goes out when the turn
// ends. The Leftovers page reads where it is from ReviewState.

// reviewPrefix starts the ID of a queued review in the command queue.
const reviewPrefix = "hermes-hub-review-"

func isReview(id string) bool { return strings.HasPrefix(id, reviewPrefix) }

var _ hub.LeftoverReviews = (*Service)(nil)

// ReviewLeftovers submits text, a leftovers review of the given injected
// kind, to the session: now when the chat is idle, else when its turn ends.
// It answers hub.ReviewRunning or hub.ReviewQueued. A review that waits
// already is not queued twice.
func (s *Service) ReviewLeftovers(ctx context.Context, user, backendID, sessionID, kind, text string) (hub.ReviewState, error) {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return hub.ReviewState{}, err
	}
	if kind == "" || strings.TrimSpace(text) == "" {
		return hub.ReviewState{}, errors.New("the review is empty")
	}
	id := reviewPrefix + uuid.NewString()
	ls, err := b.session(ctx, sessionID)
	if err != nil {
		if gateway.Retryable(err) {
			return hub.ReviewState{}, b.commandAway(err)
		}
		return hub.ReviewState{}, refusal(err)
	}
	defer ls.unpin()
	if queued, err := s.cmds.Commands(ctx, b.cfg.ID, ls.id); err == nil {
		for _, c := range queued {
			if isReview(c.ID) {
				return hub.ReviewState{State: hub.ReviewQueued}, nil
			}
		}
	}
	ls.mu.Lock()
	running := ls.review != "" && (ls.busyLocked() || time.Since(ls.reviewAt) < reviewStartWait)
	ls.mu.Unlock()
	if running {
		// A review goes through the chat's turn already: ask no second one.
		return hub.ReviewState{State: hub.ReviewRunning}, nil
	}
	if b.heldCount(sessionID) > 0 || ls.busy() {
		if _, err := s.deferCommand(ctx, b, ls, id, text); err != nil {
			return hub.ReviewState{}, err
		}
		return hub.ReviewState{State: hub.ReviewQueued}, nil
	}
	ls.markReview(id)
	receipt, err := s.submitAgent(ctx, b, ls.id, id, text, kind)
	if err != nil {
		ls.clearReview(id)
		if gateway.Retryable(err) {
			// The backend went away just now: wait for it like a busy chat.
			if _, derr := s.deferCommand(ctx, b, ls, id, text); derr != nil {
				return hub.ReviewState{}, derr
			}
			return hub.ReviewState{State: hub.ReviewQueued}, nil
		}
		return hub.ReviewState{}, refusal(err)
	}
	ls.reviewAdmitted(id, receipt)
	return hub.ReviewState{State: hub.ReviewRunning}, nil
}

// ReviewState says where the session's leftovers review is: queued behind a
// turn, running, failed (Message says why), or not there at all.
func (s *Service) ReviewState(ctx context.Context, user, backendID, sessionID string) (hub.ReviewState, error) {
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return hub.ReviewState{}, err
	}
	ls, err := b.session(ctx, sessionID)
	if err != nil {
		return hub.ReviewState{}, refusal(err)
	}
	defer ls.unpin()
	if queued, err := s.cmds.Commands(ctx, b.cfg.ID, ls.id); err == nil {
		for _, c := range queued {
			if isReview(c.ID) {
				return hub.ReviewState{State: hub.ReviewQueued}, nil
			}
		}
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	switch {
	case ls.reviewErr != "":
		return hub.ReviewState{State: hub.ReviewFailed, Message: ls.reviewErr}, nil
	case ls.review != "" && (ls.busyLocked() || time.Since(ls.reviewAt) < reviewStartWait):
		return hub.ReviewState{State: hub.ReviewRunning}, nil
	}
	ls.review = ""
	return hub.ReviewState{State: hub.ReviewIdle}, nil
}

// reviewStartWait is how long after sending a review the hub takes the chat
// to run it though no turn shows yet.
const reviewStartWait = 2 * time.Minute

// markReview records that the review id goes out now. ls.mu is not held.
func (ls *live) markReview(id string) {
	ls.mu.Lock()
	ls.review, ls.reviewErr, ls.reviewAt, ls.reviewGen = id, "", time.Now(), 0
	ls.mu.Unlock()
}

// reviewAdmitted records the execution generation Hermes admitted the
// review id in, from its receipt. ls.mu is not held.
func (ls *live) reviewAdmitted(id string, r gateway.Receipt) {
	ls.mu.Lock()
	if ls.review == id && r.ExecutionGeneration != nil {
		ls.reviewGen = *r.ExecutionGeneration
	}
	ls.mu.Unlock()
}

// reviewEnded clears the review when a turn ends. ls.mu is held.
func (ls *live) reviewEnded() {
	ls.review, ls.reviewGen = "", 0
}

// reviewSnapshot ends the review when a snapshot shows the chat idle at or
// after the generation the review was admitted in: the hub missed the end
// of its turn (a dropped subscription), and without this the review would
// count as running until reviewStartWait is over. A review not yet admitted
// is left alone: the snapshot may predate its turn. ls.mu is held.
func (ls *live) reviewSnapshot(running bool, generation int64) {
	if !running && ls.review != "" && ls.reviewGen > 0 && generation >= ls.reviewGen {
		ls.reviewEnded()
	}
}

// runReview sends a queued review once its chat is idle. A chat that is busy
// or away again keeps it queued; a refusal is kept for ReviewState.
func (b *backend) runReview(ctx context.Context, ls *live, c hub.QueuedCommand) (requeue bool) {
	rctx, cancel := context.WithTimeout(ctx, cmdEventTimeout)
	defer cancel()
	b.cmdEvent(ls.id, hub.KindCommandStarted, hub.HeldInput{ID: c.ID, Text: c.Text})
	ls.markReview(c.ID)
	receipt, err := b.svc.submitAgent(rctx, b, ls.id, c.ID, c.Text, reviewKind)
	switch {
	case err == nil:
		ls.reviewAdmitted(c.ID, receipt)
	case gateway.Retryable(err), errors.Is(err, hub.ErrBusy), errors.Is(err, errAgentHeld):
		ls.clearReview(c.ID)
		return true
	default:
		b.log.Warn("send a leftovers review", "session", ls.id, "error", err.Error())
		ls.mu.Lock()
		ls.review, ls.reviewErr = "", "The chat did not accept the review: "+err.Error()
		ls.mu.Unlock()
	}
	b.cmdEvent(ls.id, hub.KindCommandDone, hub.HeldInput{ID: c.ID})
	return false
}

// reviewKind is the injected kind of the Tidy up turn (Talaria Hermes
// patch 0210).
const reviewKind = "leftovers_review"

// clearReview forgets the review id when it did not go out.
func (ls *live) clearReview(id string) {
	ls.mu.Lock()
	if ls.review == id {
		ls.review = ""
	}
	ls.mu.Unlock()
}
