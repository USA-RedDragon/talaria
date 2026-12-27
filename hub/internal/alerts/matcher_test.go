package alerts_test

import (
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/alerts"
)

const (
	alertNameLabel = "alertname"
	teamLabel      = "team"
	severityLabel  = "severity"
	opsTeam        = "ops"
)

func TestMatcherExpressions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		expr   string
		labels map[string]string
		want   bool
	}{
		{name: "empty", want: true},
		{name: "empty braces", expr: " { } ", want: true},
		{name: "alertname catchall", expr: `alertname=~".+"`, want: true},
		{name: "quoted punctuation", expr: ` { team = "alpha,\"beta\" }", zone!=west, alertname =~ "Down|Slow", instance !~ "test.*", } `,
			labels: map[string]string{teamLabel: `alpha,"beta" }`, alertNameLabel: "Slow", "instance": "main"}, want: true},
		{name: "conjunction", expr: `team=ops,zone!=west`, labels: map[string]string{teamLabel: opsTeam, "zone": "west"}},
		{name: "equality is exact", expr: `team=Ops`, labels: map[string]string{teamLabel: opsTeam}},
		{name: "regex is anchored", expr: `alertname=~"Down|Slow"`, labels: map[string]string{alertNameLabel: "NotDown"}},
		{name: "negated regex", expr: `alertname!~"Down|Slow"`, labels: map[string]string{alertNameLabel: "Down"}},
		{name: "missing empty", expr: `team=""`, want: true},
		{name: "missing negated regex", expr: `team!~".+"`, want: true},
		{name: "missing wildcard regex", expr: `team!~".*"`},
		{name: "preserve regex escapes", expr: `code=~"node\d+\.v2"`, labels: map[string]string{"code": "node7.v2"}, want: true},
		{name: "decode newline escape", expr: `note="first\nsecond"`, labels: map[string]string{"note": "first\nsecond"}, want: true},
		{name: "decode unquoted escapes", expr: `note=first\nsecond\"third`, labels: map[string]string{"note": "first\nsecond\"third"}, want: true},
		{name: "quoted utf8", expr: `"team-name"="métrique"`, labels: map[string]string{"team-name": "métrique"}, want: true},
		{name: "compatibility empty operand", expr: `zone=`, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			matcher, err := alerts.Parse(tt.expr, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := matcher.Matches(tt.labels); got != tt.want {
				t.Errorf("Matches(%v) for %q = %t; want %t", tt.labels, tt.expr, got, tt.want)
			}
		})
	}
}

func TestMatcherRejectsMalformedExpressions(t *testing.T) {
	t.Parallel()
	for _, expr := range []string{
		`{`, `}`, `{{job="a"}}`, `{job="a"} tail`, `job:"a"`, `job=="a"`, `job~~"a"`,
		`=x`, `""=x`, `job`, `job="unterminated`, `job="a\`, `job="a" zone=b`, `job=a zone=b`,
		`,job=a`, `job=a,,zone=b`, `job=~"("`, `job!~"["`,
	} {
		t.Run(expr, func(t *testing.T) {
			t.Parallel()
			if _, err := alerts.Parse(expr, ""); err == nil {
				t.Errorf("alerts.Parse(%q) accepted malformed matchers", expr)
			}
		})
	}
}

func TestMatcherMinimumSeverity(t *testing.T) {
	t.Parallel()
	severities := []string{"", "info", warning, critical}
	for index, minimum := range severities {
		t.Run(minimum, func(t *testing.T) {
			t.Parallel()
			matcher, err := alerts.Parse(`team=ops`, minimum)
			if err != nil {
				t.Fatal(err)
			}
			for rank, severity := range severities {
				labels := map[string]string{teamLabel: opsTeam}
				if severity != "" {
					labels[severityLabel] = severity
				}
				if got, want := matcher.Matches(labels), rank >= index; got != want {
					t.Errorf("Matches(%v) with threshold %q = %t; want %t", labels, minimum, got, want)
				}
			}
			if got := matcher.Matches(map[string]string{teamLabel: opsTeam, severityLabel: "page"}); got != (minimum == "") {
				t.Errorf("unknown severity with threshold %q = %t", minimum, got)
			}
			if matcher.Matches(map[string]string{teamLabel: "other", severityLabel: critical}) {
				t.Error("severity threshold bypassed a label matcher")
			}
		})
	}
	if _, err := alerts.Parse("", "page"); err == nil {
		t.Error("Parse accepted invalid minimum severity")
	}
}
