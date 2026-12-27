package alertauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"strings"
	"sync"
	"time"
)

const (
	cacheTTL = 10 * time.Second
	cacheCap = 256
)

type approvalCache struct {
	mu      sync.Mutex
	entries map[[sha256.Size]byte]approval
}

type approval struct {
	validUntil time.Time
	jwtExpiry  time.Time
}

func (a approval) valid(now time.Time) bool {
	return now.Before(a.validUntil) && now.Before(a.jwtExpiry)
}

func (c *approvalCache) approved(key [sha256.Size]byte, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[key]; ok {
		if entry.valid(now) {
			return true
		}
		delete(c.entries, key)
	}
	return false
}

func (c *approvalCache) remember(key [sha256.Size]byte, entry approval, now time.Time) {
	if !entry.valid(now) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[[sha256.Size]byte]approval)
	}
	if _, ok := c.entries[key]; !ok && len(c.entries) >= cacheCap {
		for previous := range c.entries {
			delete(c.entries, previous)
			break
		}
	}
	c.entries[key] = entry
}

func cacheTokenExpiry(token string) time.Time {
	header, rest, _ := strings.Cut(token, ".")
	payload, signature, _ := strings.Cut(rest, ".")
	if header == "" || signature == "" || strings.Contains(signature, ".") {
		return time.Time{}
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return time.Time{}
	}
	var claims struct {
		Expiry int64 `json:"exp"`
	}
	if err := json.Unmarshal(data, &claims); err != nil || claims.Expiry <= 0 {
		return time.Time{}
	}
	return time.Unix(claims.Expiry, 0)
}
