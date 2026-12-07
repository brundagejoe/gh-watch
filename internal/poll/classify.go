package poll

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/brundagejoe/gh-watch/internal/record"
)

func reviewOutcome(state string) string {
	switch strings.ToUpper(state) {
	case "APPROVED":
		return record.OutcomeApproved
	case "CHANGES_REQUESTED":
		return record.OutcomeChangesRequested
	case "COMMENTED":
		return record.OutcomeCommented
	}
	return ""
}

func checkRunOutcome(status, conclusion string) string {
	if status != "completed" {
		if status == "waiting" {
			return record.OutcomeWaiting
		}
		return record.OutcomeRunning
	}
	switch conclusion {
	case "success", "neutral", "skipped":
		return record.OutcomePassed
	case "action_required":
		return record.OutcomeWaiting
	}
	return record.OutcomeFailed
}

// A commit status has no state for "blocked on a person", so tools that need
// one report "pending" and say so in the description. Each entry recognizes
// one such tool.
var humanWaits = []struct {
	host        string
	description *regexp.Regexp
}{
	{"chromatic.com", regexp.MustCompile(`(?i)^\d+ changes? must be (accepted|reviewed)\b`)},
}

func statusOutcome(state, description, targetURL string) string {
	switch state {
	case "success":
		return record.OutcomePassed
	case "failure", "error":
		return record.OutcomeFailed
	}
	host := hostOf(targetURL)
	for _, w := range humanWaits {
		if (host == w.host || strings.HasSuffix(host, "."+w.host)) && w.description.MatchString(description) {
			return record.OutcomeWaiting
		}
	}
	return record.OutcomeRunning
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

var mentionRE = regexp.MustCompile(`(^|[^A-Za-z0-9_/.-])@([A-Za-z0-9][A-Za-z0-9-]{0,38})(/[A-Za-z0-9._-]+)?`)

// mentions returns the user logins @-mentioned in text. Team mentions such as
// @org/team are skipped because they are not logins.
func mentions(text string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, m := range mentionRE.FindAllStringSubmatch(text, -1) {
		login := m[2]
		if m[3] != "" || seen[strings.ToLower(login)] {
			continue
		}
		seen[strings.ToLower(login)] = true
		out = append(out, login)
	}
	return out
}
