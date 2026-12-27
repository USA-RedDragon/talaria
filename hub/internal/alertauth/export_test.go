package alertauth

import (
	"net/http"
	"os"
	"time"
)

func NewTestInClusterReviewer(identities []string, host, port, dir string) *Reviewer {
	return newReviewer(identities, inClusterClient(host, port, os.DirFS(dir)))
}

func NewTestReviewer(identities []string, client *http.Client, endpoint, credentialsDir string) *Reviewer {
	return newReviewer(identities, tokenReviewClient{httpClient: client, endpoint: endpoint, credentials: os.DirFS(credentialsDir)})
}

func SetTestClock(reviewer *Reviewer, now func() time.Time) {
	reviewer.now = now
}
