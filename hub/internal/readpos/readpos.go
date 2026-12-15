// Package readpos works out where a user left off reading a chat: it checks
// the saved read key against the live transcript and finds the first unread
// reply after it.
package readpos

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// Row is what the resolver needs of a transcript row.
type Row struct {
	ID   int64
	Hash string
	// Reply is a finished assistant message: only these count as unread.
	Reply bool
	At    time.Time
}

// Source reads a transcript with bounded, cursor-based reads.
type Source interface {
	// Get returns the row with that ID, if it exists.
	Get(ctx context.Context, id int64) (Row, bool, error)
	// FirstReplyAfter returns the first reply after row id (0: the first).
	FirstReplyAfter(ctx context.Context, id int64) (Row, bool, error)
	// FirstReplyAfterTime returns the first reply written after t.
	FirstReplyAfterTime(ctx context.Context, t time.Time) (Row, bool, error)
}

// State says how a position was found.
type State string

// States of a resolved position.
const (
	None     State = "none"     // nothing known: open at the bottom
	Saved    State = "saved"    // the saved key still names its row
	History  State = "history"  // the key's row changed: resumed from a shared row
	Baseline State = "baseline" // no key: the read time or account baseline
)

// Position is a resolved position. Key is the verified read row (zero when
// none). Next is the first unread reply (zero ID when caught up).
type Position struct {
	State State
	Key   hub.ReadKey
	Next  Row
}

// Hash is the verifier of a row from its role, text and ID.
func Hash(role, text string, id int64) string {
	h := sha256.Sum256([]byte(role + "\x00" + text + "\x00" + strconv.FormatInt(id, 10)))
	return hex.EncodeToString(h[:6])
}

// Verify reports whether k still names the same row.
func Verify(ctx context.Context, src Source, k hub.ReadKey) (bool, error) {
	if k.RowID <= 0 {
		return false, nil
	}
	r, ok, err := src.Get(ctx, k.RowID)
	if err != nil || !ok {
		return false, err
	}
	return r.Hash == k.Hash, nil
}

// Resolve finds where the user resumes. baseline is the account's read
// baseline, used once for a chat without a key or read time.
func Resolve(ctx context.Context, src Source, m hub.ChatMark, baseline time.Time) (Position, error) {
	if !m.ReadKey.IsZero() {
		cands := []hub.ReadKey{m.ReadKey}
		for i := len(m.ReadTrail) - 1; i >= 0; i-- {
			cands = append(cands, m.ReadTrail[i])
		}
		for i, k := range cands {
			ok, err := Verify(ctx, src, k)
			if err != nil {
				return Position{}, err
			}
			if !ok {
				continue
			}
			next, _, err := src.FirstReplyAfter(ctx, k.RowID)
			if err != nil {
				return Position{}, err
			}
			st := Saved
			if i > 0 {
				st = History
			}
			return Position{State: st, Key: k, Next: next}, nil
		}
		// Nothing shared survives: resume from the earliest surviving reply.
		next, _, err := src.FirstReplyAfter(ctx, 0)
		if err != nil {
			return Position{}, err
		}
		return Position{State: History, Next: next}, nil
	}
	at := m.SeenAt
	if at.IsZero() {
		at = baseline
	}
	if at.IsZero() {
		return Position{State: None}, nil
	}
	next, _, err := src.FirstReplyAfterTime(ctx, at)
	if err != nil {
		return Position{}, err
	}
	return Position{State: Baseline, Next: next}, nil
}
