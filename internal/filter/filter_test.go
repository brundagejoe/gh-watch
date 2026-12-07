package filter

import (
	"testing"

	"github.com/brundagejoe/gh-watch/internal/record"
)

func TestMatch(t *testing.T) {
	rec := record.Record{
		Type: record.PRReviewRequested, Repo: "acme/widgets", PR: 7,
		Author: "priya-dev", Reviewers: []string{"dana-reviewer", "lee-oncall"},
	}
	cases := []struct {
		on    string
		where []string
		want  bool
	}{
		{"", nil, true},
		{"pr.*", nil, true},
		{"check, pr.review_requested", nil, true},
		{"check", nil, false},
		{"check:failed,pr.review_requested", nil, true},
		{"pr.review_requested:approved", nil, false},
		{"", []string{"reviewers=me"}, true},
		{"", []string{"reviewers=Lee-OnCall", "pr=7"}, true},
		{"", []string{"reviewers=me", "author=me"}, false},
		{"", []string{"outcome=failed"}, false},
	}
	for _, c := range cases {
		f, err := Parse(c.on, c.where)
		if err != nil {
			t.Fatalf("Parse(%q, %v): %v", c.on, c.where, err)
		}
		f.ResolveMe("dana-reviewer")
		if got := f.Match(rec); got != c.want {
			t.Errorf("on=%q where=%v: got %v, want %v", c.on, c.where, got, c.want)
		}
	}
}

func TestParseRejectsWhatItDoesNotKnow(t *testing.T) {
	for _, c := range []struct {
		on    string
		where []string
	}{
		{"pr.exploded", nil},
		{"pr.exploded:failed", nil},
		{"check:", nil},
		{"", []string{"colour=red"}},
		{"", []string{"author"}},
		{"", []string{"author="}},
	} {
		if _, err := Parse(c.on, c.where); err == nil {
			t.Errorf("Parse(%q, %v) should fail", c.on, c.where)
		}
	}
}
