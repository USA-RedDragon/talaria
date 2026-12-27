package alertauth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"io"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	audience       = "talaria-hub"
	maxTokenBytes  = 16 * 1024
	maxReviewBytes = 64 * 1024
)

type Reviewer struct {
	identities map[string]struct{}
	client     tokenReviewClient
	now        func() time.Time
	cache      approvalCache
}

type tokenReviewClient struct {
	httpClient  *http.Client
	endpoint    string
	credentials fs.FS
}

type reviewRequest struct {
	APIVersion string     `json:"apiVersion"`
	Kind       string     `json:"kind"`
	Spec       reviewSpec `json:"spec"`
}

type reviewSpec struct {
	Token     string   `json:"token"`
	Audiences []string `json:"audiences"`
}

type reviewResponse struct {
	Status *reviewStatus `json:"status"`
}

type reviewStatus struct {
	Authenticated bool     `json:"authenticated"`
	Audiences     []string `json:"audiences"`
	Error         string   `json:"error"`
	User          struct {
		Username string `json:"username"`
	} `json:"user"`
}

func newReviewer(identities []string, client tokenReviewClient) *Reviewer {
	allowed := make(map[string]struct{}, len(identities))
	for _, identity := range identities {
		if identity != "" {
			allowed[identity] = struct{}{}
		}
	}
	return &Reviewer{identities: allowed, client: client, now: time.Now}
}

func (a *Reviewer) Check(r *http.Request) int {
	token := bearerToken(r.Header)
	if token == "" {
		return http.StatusUnauthorized
	}
	if a.client.httpClient == nil {
		return http.StatusServiceUnavailable
	}
	key := sha256.Sum256([]byte(token))
	started := a.now()
	if a.cache.approved(key, started) {
		return 0
	}
	status := a.client.review(r.Context(), token)
	if status == nil || status.Error != "" {
		return http.StatusServiceUnavailable
	}
	if !status.Authenticated || !slices.Contains(status.Audiences, audience) {
		return http.StatusUnauthorized
	}
	if _, ok := a.identities[status.User.Username]; !ok {
		return http.StatusForbidden
	}
	a.cache.remember(key, approval{validUntil: started.Add(cacheTTL), jwtExpiry: cacheTokenExpiry(token)}, a.now())
	return 0
}

func bearerToken(header http.Header) string {
	values := header.Values("Authorization")
	if len(values) != 1 {
		return ""
	}
	scheme, value, found := strings.Cut(values[0], " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	token := strings.TrimLeft(value, " ")
	if !validToken(token) {
		return ""
	}
	return token
}

func validToken(token string) bool {
	if len(token) > maxTokenBytes {
		return false
	}
	value := strings.TrimRight(token, "=")
	for _, ch := range value {
		switch {
		case ch >= 'A' && ch <= 'Z', ch >= 'a' && ch <= 'z', ch >= '0' && ch <= '9', strings.ContainsRune("-._~+/", ch):
		default:
			return false
		}
	}
	return value != ""
}

func (c tokenReviewClient) review(ctx context.Context, token string) *reviewStatus {
	credential, err := fs.ReadFile(c.credentials, "token")
	bearer := strings.TrimSpace(string(credential))
	if err != nil || !validToken(bearer) {
		return nil
	}
	body, err := json.Marshal(reviewRequest{
		APIVersion: "authentication.k8s.io/v1",
		Kind:       "TokenReview",
		Spec:       reviewSpec{Token: token, Audiences: []string{audience}},
	})
	if err != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.httpClient.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return nil
	}
	response, err := io.ReadAll(io.LimitReader(res.Body, maxReviewBytes+1))
	var review reviewResponse
	if err != nil || len(response) > maxReviewBytes || json.Unmarshal(response, &review) != nil {
		return nil
	}
	return review.Status
}
