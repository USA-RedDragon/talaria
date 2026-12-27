package alerts

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	statusFiring   = "firing"
	statusResolved = "resolved"
)

type Group struct {
	Version           string            `json:"version"`
	GroupKey          string            `json:"groupKey"`
	TruncatedAlerts   uint64            `json:"truncatedAlerts"`
	Status            string            `json:"status"`
	Receiver          string            `json:"receiver"`
	GroupLabels       map[string]string `json:"groupLabels"`
	CommonLabels      map[string]string `json:"commonLabels"`
	CommonAnnotations map[string]string `json:"commonAnnotations"`
	ExternalURL       string            `json:"externalURL"`
	Alerts            []Alert           `json:"alerts"`
}

type Alert struct {
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	Fingerprint  string            `json:"fingerprint"`
	Status       string            `json:"status"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL"`
}

func Decode(r io.Reader) (Group, error) {
	decoder := json.NewDecoder(r)
	var group Group
	if err := decoder.Decode(&group); err != nil {
		return Group{}, fmt.Errorf("decode Alertmanager webhook: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err == nil {
		return Group{}, fmt.Errorf("unexpected second JSON value after Alertmanager webhook")
	} else if !errors.Is(err, io.EOF) {
		return Group{}, fmt.Errorf("invalid data after Alertmanager webhook: %w", err)
	}
	if err := group.validate(); err != nil {
		return Group{}, err
	}
	return group, nil
}

func (g Group) validate() error {
	if g.Version != "4" {
		return fmt.Errorf("expected Alertmanager webhook version 4")
	}
	if !validAlertStatus(g.Status) {
		return fmt.Errorf("expected firing or resolved group status")
	}
	if len(g.Alerts) == 0 {
		return fmt.Errorf("expected at least one alert")
	}
	for index, alert := range g.Alerts {
		if err := alert.validate(); err != nil {
			return fmt.Errorf("invalid alert %d: %w", index+1, err)
		}
	}
	return nil
}

func (a Alert) validate() error {
	switch {
	case !validAlertStatus(a.Status):
		return fmt.Errorf("expected firing or resolved status")
	case a.Labels == nil:
		return fmt.Errorf("expected labels object")
	case strings.TrimSpace(a.Fingerprint) == "":
		return fmt.Errorf("expected fingerprint")
	case a.StartsAt.IsZero():
		return fmt.Errorf("expected startsAt timestamp")
	default:
		return nil
	}
}

func validAlertStatus(status string) bool {
	return status == statusFiring || status == statusResolved
}
