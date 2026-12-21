package models

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"

	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

var _ hub.HostRules = (*Service)(nil)

type hostPair struct {
	ConnectionID string `json:"connection_id"`
	Model        string `json:"model"`
}

type hostTarget struct {
	hostPair
	Selector *string `json:"selector"`
}

type hostRule struct {
	Targets  []hostTarget `json:"targets"`
	TryNext  bool         `json:"try_next"`
	Formats  []string     `json:"formats"`
	Bindings []hostPair   `json:"bindings,omitempty"`
}

type catalogHost struct {
	Selector       *string `json:"selector"`
	Format         *string `json:"reported_format"`
	InputPerToken  *string `json:"input_per_token"`
	OutputPerToken *string `json:"output_per_token"`
}

type hostCapability struct {
	hostPair
	Surface       string        `json:"surface"`
	SelectorScope string        `json:"selector_scope"`
	WeightFormats bool          `json:"weight_formats"`
	OrderedGroup  bool          `json:"ordered_group"`
	CatalogSource *string       `json:"catalog_source"`
	CatalogStatus string        `json:"catalog_status"`
	ObservedAt    *float64      `json:"observed_at"`
	Hosts         []catalogHost `json:"hosts"`
}

type hostRuleDocument struct {
	Version      int                 `json:"version"`
	Revision     *uint64             `json:"revision"`
	Rules        map[string]hostRule `json:"rules"`
	Capabilities *[]hostCapability   `json:"capabilities,omitempty"`
}

func (s *Service) HostRules(ctx context.Context, user, backendID string, call hub.HostRuleCall) (json.RawMessage, error) {
	r, err := s.requester(ctx, user, backendID)
	if err != nil {
		return nil, err
	}
	resp, err := s.requestHostRules(ctx, r, call)
	if err != nil {
		return nil, &hub.ModelSetupError{Status: http.StatusBadGateway, Message: unreachable}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil || len(data) > maxAnswer {
		return nil, &hub.ModelSetupError{Status: http.StatusBadGateway, Message: notUnderstood}
	}
	if resp.StatusCode/100 != 2 {
		return nil, hostRuleRefusal(resp.StatusCode, data)
	}
	var doc hostRuleDocument
	if json.Unmarshal(data, &doc) != nil {
		return nil, &hub.ModelSetupError{Status: http.StatusBadGateway, Message: notUnderstood}
	}
	if doc.Version != 1 {
		return nil, hostRulesUnsupported()
	}
	if doc.Revision == nil || doc.Rules == nil || (call.Body == nil && doc.Capabilities == nil) {
		return nil, &hub.ModelSetupError{Status: http.StatusBadGateway, Message: notUnderstood}
	}
	return json.Marshal(doc)
}

func (s *Service) requestHostRules(ctx context.Context, r device.Requester, call hub.HostRuleCall) (*http.Response, error) {
	const base = "/api/model/host-rules"
	if call.Body != nil {
		return r.Request(ctx, http.MethodPut, base, call.Body)
	}
	q := url.Values{}
	if call.ConnectionID != "" {
		q.Set("connection_id", call.ConnectionID)
		q.Set("model", call.Model)
	}
	if call.Refresh {
		q.Set("refresh", "true")
	}
	path := base
	if len(q) != 0 {
		path += "?" + q.Encode()
	}
	if sr, ok := r.(slowRequester); ok && call.Refresh {
		return sr.RequestSlow(ctx, http.MethodGet, path, nil)
	}
	return r.Request(ctx, http.MethodGet, path, nil)
}

func hostRulesUnsupported() error {
	return &hub.HostRuleError{Status: http.StatusNotFound, Code: "host_rules_unsupported", Message: "This agent does not support allowed hosts."}
}

func hostRuleRefusal(status int, body []byte) error {
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		return hostRulesUnsupported()
	}
	e := &hub.HostRuleError{Status: status}
	if json.Unmarshal(body, e) == nil {
		switch e.Code {
		case "revision_conflict", "no_eligible_host", "invalid_host_rule", "permission_denied", "host_rules_unavailable":
			return e
		}
	}
	return refusal(status, body)
}
