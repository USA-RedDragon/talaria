package gateway

const CapTranscriptSeek = "transcript-seek-v1"

type TranscriptKey struct {
	RowID int64  `json:"row_id"`
	Hash  string `json:"hash"`
}

type TranscriptSeek struct {
	Keys    []TranscriptKey `json:"keys,omitempty"`
	SinceMS *int64          `json:"since_ms,omitempty"`
	Anchor  *TranscriptKey  `json:"anchor,omitempty"`
	Before  *int            `json:"before,omitempty"`
	After   *int            `json:"after,omitempty"`
}

type TranscriptSeekResult struct {
	TranscriptResult
	SessionID string         `json:"session_id"`
	Revision  string         `json:"revision"`
	Matched   *int           `json:"matched"`
	Next      *TranscriptKey `json:"next"`
	HasBefore bool           `json:"has_before"`
	HasAfter  bool           `json:"has_after"`
}

func (r TranscriptSeekResult) Valid(sessionID string, q TranscriptSeek) bool {
	maxMatch := len(q.Keys)
	if q.Anchor != nil {
		maxMatch = 1
	}
	return r.SessionID == sessionID && r.Revision != "" && r.Reset && r.NextCursor == nil &&
		r.Matched != nil && *r.Matched >= -1 && *r.Matched < maxMatch &&
		(r.Next == nil || r.Next.RowID > 0 && r.Next.Hash != "" && len(r.Next.Hash) <= 64)
}
