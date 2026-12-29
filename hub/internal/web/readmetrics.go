package web

import (
	"errors"
	"net/http"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const readOutcomeError = "read_error"

type readObservation struct {
	marker, outcome string
	pages           int
}

func newReadMetrics(reg prometheus.Registerer) *prometheus.HistogramVec {
	if reg == nil {
		return nil
	}
	pages := promauto.With(reg).NewHistogramVec(prometheus.HistogramOpts{
		Name:    "hermes_hub_read_pages",
		Help:    "Logical transcript reads (page fetches and seeks) per read-position or anchored history request.",
		Buckets: prometheus.LinearBuckets(0, 1, maxReadPages+2),
	}, []string{"method", "marker", "outcome"})
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		pages.WithLabelValues(method, "key", string(readpos.Saved))
	}
	pages.WithLabelValues(http.MethodGet, historyMarker, historyFound)
	return pages
}

func (s *Server) observeRead(method string, o *readObservation) {
	if s.readMetrics != nil {
		s.readMetrics.WithLabelValues(method, o.marker, o.outcome).Observe(float64(o.pages))
	}
}

func (o *readObservation) mark(m hub.ChatMark, baseline time.Time) {
	switch {
	case !m.ReadKey.IsZero():
		o.marker = "key"
	case !m.SeenAt.IsZero():
		o.marker = "time"
	case !baseline.IsZero():
		o.marker = "baseline"
	}
}

func (o *readObservation) resolved(pos readpos.Position, err error) {
	switch {
	case errors.Is(err, readpos.ErrTooFar):
		o.outcome = "budget"
	case err != nil:
		o.outcome = readOutcomeError
	default:
		o.outcome = string(pos.State)
	}
}
