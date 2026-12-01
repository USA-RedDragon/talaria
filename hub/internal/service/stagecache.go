package service

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// stagedPrompt is what staging a prompt's attachments made: the text with
// its file notes, the images for the model and the notice for the user.
type stagedPrompt struct {
	text   string
	atts   []gateway.Attachment
	notice string
	// digest is of the words and the files the staging was made from, so
	// an id reused for another message stages again.
	digest string
	at     time.Time
}

// Staged prompts are kept for the time a page may keep trying one send
// (hub send.js tries for 10 minutes), and at most stagedMax of them.
const (
	stagedTTL = 30 * time.Minute
	stagedMax = 64
)

// stagedCache remembers the staging of each prompt with attachments by its
// submission ID. A page that did not get the answer sends the same prompt
// again under the same ID; staging it again would save every file once more
// under a new name, give Hermes other text under the same ID
// (admission_conflict) and leave the earlier copies orphaned.
type stagedCache struct {
	mu sync.Mutex
	m  map[string]stagedPrompt
}

func stagedKey(sessionID, id string) string { return sessionID + "\x00" + id }

func stagedDigest(text string, files []hub.Attachment) string {
	h := sha256.New()
	write := func(b []byte) {
		var n [8]byte
		for i, v := 0, uint64(len(b)); i < 8; i, v = i+1, v>>8 {
			n[i] = byte(v)
		}
		h.Write(n[:])
		h.Write(b)
	}
	write([]byte(text))
	for _, f := range files {
		write([]byte(hub.CleanName(f.Name)))
		write(f.Data)
		write([]byte{byte(f.From), byte(f.From >> 8), byte(f.To), byte(f.To >> 8)})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (c *stagedCache) get(sessionID, id, digest string) (stagedPrompt, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[stagedKey(sessionID, id)]
	if !ok || e.digest != digest || time.Since(e.at) > stagedTTL {
		return stagedPrompt{}, false
	}
	return e, true
}

func (c *stagedCache) put(sessionID, id string, e stagedPrompt) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]stagedPrompt{}
	}
	now := time.Now()
	e.at = now
	for k, v := range c.m {
		if now.Sub(v.at) > stagedTTL {
			delete(c.m, k)
		}
	}
	for len(c.m) >= stagedMax {
		oldest, at := "", now
		for k, v := range c.m {
			if v.at.Before(at) || oldest == "" {
				oldest, at = k, v.at
			}
		}
		delete(c.m, oldest)
	}
	c.m[stagedKey(sessionID, id)] = e
}
