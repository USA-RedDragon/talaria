package alerts_test

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/alerts"
)

const (
	firing   = "firing"
	resolved = "resolved"
	warning  = "warning"
	critical = "critical"
)

func TestDecodeAlertmanagerGroup(t *testing.T) {
	t.Parallel()
	body := `{
		"version":"4", "groupKey":"{}:{alertname=\"DiskPressure\"}", "truncatedAlerts":2,
		"status":"firing", "receiver":"hub", "groupLabels":{"alertname":"DiskPressure"},
		"commonLabels":{"job":"node"}, "commonAnnotations":{"runbook":"drain"},
		"externalURL":"https://alerts.example.invalid/", "unknown":"compatible",
		"alerts":[{
			"status":"firing", "labels":{"alertname":"DiskPressure","severity":"critical"},
			"annotations":{"summary":"Disk is filling","description":"Less than 10% free"},
			"startsAt":"2026-04-01T08:31:45.123Z", "endsAt":"0001-01-01T00:00:00Z",
			"fingerprint":"aabbccdd01234567", "generatorURL":"https://metrics.example.invalid/"
		},{
			"status":"resolved", "labels":{"alertname":"DiskPressure","severity":"warning"},
			"annotations":{}, "startsAt":"2026-04-01T08:08:00Z", "endsAt":"2026-04-01T08:10:00Z",
			"fingerprint":"01234567aabbccdd"
		}]
	}`
	group, err := alerts.Decode(strings.NewReader(body + "\n\t"))
	if err != nil {
		t.Fatal(err)
	}
	if group.Version != "4" || group.GroupKey != `{}:{alertname="DiskPressure"}` ||
		group.Status != firing || group.Receiver != "hub" || group.TruncatedAlerts != 2 ||
		group.ExternalURL != "https://alerts.example.invalid/" || group.GroupLabels[alertNameLabel] != "DiskPressure" ||
		group.CommonLabels["job"] != "node" || group.CommonAnnotations["runbook"] != "drain" {
		t.Fatalf("unexpected group metadata: %+v", group)
	}
	if len(group.Alerts) != 2 {
		t.Fatalf("got %d alerts, want 2", len(group.Alerts))
	}
	first, second := group.Alerts[0], group.Alerts[1]
	if first.Status != firing || first.Fingerprint != "aabbccdd01234567" || first.Labels[severityLabel] != critical ||
		first.Annotations["summary"] != "Disk is filling" || first.Annotations["description"] != "Less than 10% free" ||
		first.GeneratorURL != "https://metrics.example.invalid/" || !first.EndsAt.IsZero() ||
		!first.StartsAt.Equal(time.Date(2026, time.April, 1, 8, 31, 45, 123000000, time.UTC)) {
		t.Errorf("unexpected firing alert: %+v", first)
	}
	if second.Status != resolved || second.Fingerprint != "01234567aabbccdd" || second.Labels[severityLabel] != warning ||
		!second.EndsAt.Equal(time.Date(2026, time.April, 1, 8, 10, 0, 0, time.UTC)) {
		t.Errorf("unexpected resolved alert: %+v", second)
	}
}

func TestDecodeRejectsInvalidWebhook(t *testing.T) {
	t.Parallel()
	const valid = `{"version":"4","status":"firing","alerts":[{"status":"firing","labels":{"alertname":"Down"},"startsAt":"2026-04-01T08:10:00Z","fingerprint":"aabbccdd01234567"}]}`
	const firingStatus = `"status":"firing"`
	const invalidStatus = `"status":"pending"`
	tests := map[string]string{
		"empty body":             "",
		"top-level null":         `null`,
		"top-level array":        `[]`,
		"unclosed object":        `{`,
		"missing version":        strings.Replace(valid, `"version":"4",`, "", 1),
		"wrong version":          strings.Replace(valid, `"4"`, `"3"`, 1),
		"numeric version":        strings.Replace(valid, `"4"`, `4`, 1),
		"invalid group status":   strings.Replace(valid, firingStatus, invalidStatus, 1),
		"invalid alert status":   strings.Replace(valid, `[{`+firingStatus, `[{`+invalidStatus, 1),
		"empty alerts":           `{"version":"4","status":"firing","alerts":[]}`,
		"missing alerts":         `{"version":"4","status":"firing"}`,
		"null alert":             `{"version":"4","status":"firing","alerts":[null]}`,
		"null labels":            strings.Replace(valid, `{"alertname":"Down"}`, `null`, 1),
		"incorrect label type":   strings.Replace(valid, `"Down"`, `true`, 1),
		"incorrect time format":  strings.Replace(valid, "2026-04-01T08:10:00Z", "yesterday", 1),
		"missing startsAt":       strings.Replace(valid, `"startsAt":"2026-04-01T08:10:00Z",`, "", 1),
		"missing fingerprint":    strings.Replace(valid, `,"fingerprint":"aabbccdd01234567"`, "", 1),
		"second JSON document":   valid + ` {}`,
		"trailing null document": valid + ` null`,
		"trailing garbage":       valid + ` stray`,
	}

	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if group, err := alerts.Decode(strings.NewReader(body)); err == nil || len(group.Alerts) != 0 {
				t.Errorf("Decode = (%+v, %v); want empty group and error", group, err)
			}
		})
	}
}

func TestDecodePreservesReadError(t *testing.T) {
	t.Parallel()
	if _, err := alerts.Decode(iotest.ErrReader(io.ErrUnexpectedEOF)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("Decode error = %v; want wrapped read error", err)
	}
}
