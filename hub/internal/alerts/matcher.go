package alerts

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	labelAlertName = "alertname"
	labelSeverity  = "severity"
)

type Matcher struct {
	parts       []labelMatcher
	minSeverity int
}

type labelMatcher struct {
	name    string
	value   string
	pattern *regexp.Regexp
	negated bool
}

func Parse(matchers, minSeverity string) (Matcher, error) {
	minimum := severityRank(minSeverity)
	if minSeverity != "" && minimum == 0 {
		return Matcher{}, fmt.Errorf("invalid minimum severity %q", minSeverity)
	}
	result := Matcher{minSeverity: minimum}
	input := strings.TrimSpace(matchers)
	if !utf8.ValidString(input) {
		return Matcher{}, fmt.Errorf("matchers must be valid UTF-8")
	}
	if strings.HasPrefix(input, "{") {
		if !strings.HasSuffix(input, "}") {
			return Matcher{}, fmt.Errorf("matchers are missing a closing brace")
		}
		input = strings.TrimSpace(input[1 : len(input)-1])
	}
	for input != "" {
		part, rest, err := parseLabelMatcher(input)
		if err != nil {
			return Matcher{}, err
		}
		result.parts = append(result.parts, part)
		if rest == "" {
			break
		}
		afterComma, found := strings.CutPrefix(rest, ",")
		if !found {
			return Matcher{}, fmt.Errorf("expected comma after matcher for %q", part.name)
		}
		input = strings.TrimSpace(afterComma)
	}
	if len(result.parts) == 1 && result.parts[0].isAlertnameCatchall() {
		result.parts = nil
	}
	return result, nil
}

func (m Matcher) Matches(labels map[string]string) bool {
	if severityRank(labels[labelSeverity]) < m.minSeverity {
		return false
	}
	for _, part := range m.parts {
		value := labels[part.name]
		matched := value == part.value
		if part.pattern != nil {
			matched = part.pattern.MatchString(value)
		}
		if matched == part.negated {
			return false
		}
	}
	return true
}

func severityRank(severity string) int {
	switch severity {
	case "info":
		return 1
	case "warning":
		return 2
	case "critical":
		return 3
	default:
		return 0
	}
}

func (m labelMatcher) isAlertnameCatchall() bool {
	return m.name == labelAlertName && m.pattern != nil && !m.negated && m.value == ".+"
}

func parseLabelMatcher(input string) (labelMatcher, string, error) {
	name, rest, err := matcherToken(input, false)
	if err != nil {
		return labelMatcher{}, "", err
	}
	if name == "" {
		return labelMatcher{}, "", fmt.Errorf("expected matcher label name")
	}
	op, rest, err := matcherOperator(rest)
	if err != nil {
		return labelMatcher{}, "", fmt.Errorf("matcher for %q: %w", name, err)
	}
	value, rest, err := matcherToken(rest, true)
	if err != nil {
		return labelMatcher{}, "", fmt.Errorf("matcher for %q: %w", name, err)
	}
	part := labelMatcher{name: name, value: value, negated: op[0] == '!'}
	if strings.HasSuffix(op, "~") {
		part.pattern, err = regexp.Compile("^(?:" + value + ")$")
		if err != nil {
			return labelMatcher{}, "", fmt.Errorf("matcher regexp for %q: %w", name, err)
		}
	}
	return part, rest, nil
}

func matcherOperator(input string) (string, string, error) {
	for _, op := range []string{"!=", "!~", "=~", "="} {
		if rest, found := strings.CutPrefix(input, op); found {
			return op, strings.TrimSpace(rest), nil
		}
	}
	return "", "", fmt.Errorf("expected matcher operator")
}

func matcherToken(input string, value bool) (string, string, error) {
	if rest, quoted := strings.CutPrefix(input, `"`); quoted {
		return quotedMatcherToken(rest)
	}
	end := unquotedMatcherEnd(input, value)
	token := input[:end]
	if value {
		token = unescapeMatcherToken(token)
	}
	return token, strings.TrimSpace(input[end:]), nil
}

func unquotedMatcherEnd(input string, value bool) int {
	escaped := false
	for i, r := range input {
		if r == '"' && escaped && value {
			escaped = false
			continue
		}
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(`,{}=!~"`, r) {
			return i
		}
		escaped = r == '\\' && !escaped
	}
	return len(input)
}

func quotedMatcherToken(input string) (string, string, error) {
	escaped := false
	for i, r := range input {
		if r == '"' && !escaped {
			return unescapeMatcherToken(input[:i]), strings.TrimSpace(input[i+1:]), nil
		}
		escaped = r == '\\' && !escaped
	}
	return "", "", fmt.Errorf("unterminated quoted matcher token")
}

func unescapeMatcherToken(value string) string {
	if !strings.ContainsRune(value, '\\') {
		return value
	}
	return strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\n`, "\n").Replace(value)
}
