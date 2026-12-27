package alertauth

import (
	"crypto/tls"
	"crypto/x509"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"
	tokenReviewPath   = "/apis/authentication.k8s.io/v1/tokenreviews"
	reviewTimeout     = 3 * time.Second
)

func New(identities []string) *Reviewer {
	return newReviewer(identities, inClusterClient(
		os.Getenv("KUBERNETES_SERVICE_HOST"),
		os.Getenv("KUBERNETES_SERVICE_PORT"),
		os.DirFS(serviceAccountDir),
	))
}

func inClusterClient(host, port string, credentials fs.FS) tokenReviewClient {
	portNumber, err := strconv.ParseUint(port, 10, 16)
	if err != nil || portNumber == 0 || host == "" || strings.ContainsAny(host, "/?#@\\[] \t\r\n%") || (strings.Contains(host, ":") && net.ParseIP(host) == nil) {
		return tokenReviewClient{}
	}
	pem, err := fs.ReadFile(credentials, "ca.crt")
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		return tokenReviewClient{}
	}
	endpoint := url.URL{Scheme: "https", Host: net.JoinHostPort(host, port), Path: tokenReviewPath}
	return tokenReviewClient{
		endpoint:    endpoint.String(),
		credentials: credentials,
		httpClient: &http.Client{
			Transport: &http.Transport{
				TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
				ForceAttemptHTTP2:   true,
				MaxIdleConnsPerHost: 4,
				IdleConnTimeout:     30 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       reviewTimeout,
		},
	}
}
