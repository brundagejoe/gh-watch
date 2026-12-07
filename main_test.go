package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/brundagejoe/gh-watch/internal/ghfake"
	"github.com/brundagejoe/gh-watch/internal/record"
)

type result struct {
	code   int
	stdout string
	stderr string
}

func (r result) records(t *testing.T) []record.Record {
	t.Helper()
	var recs []record.Record
	for _, line := range strings.Split(strings.TrimSpace(r.stdout), "\n") {
		if line == "" {
			continue
		}
		var rec record.Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("stdout line is not a record: %q: %v", line, err)
		}
		recs = append(recs, rec)
	}
	return recs
}

func watch(t *testing.T, srv *ghfake.Server, args ...string) result {
	t.Helper()
	minInterval = 10 * time.Millisecond
	var stdout, stderr bytes.Buffer
	apiURL := "http://127.0.0.1:1"
	if srv != nil {
		apiURL = srv.URL
	}
	code := run(context.Background(), args, deps{
		stdout: &stdout,
		stderr: &stderr,
		apiURL: apiURL,
		token:  func(context.Context) (string, error) { return "token", nil },
	})
	return result{code, stdout.String(), stderr.String()}
}

func fake(t *testing.T) *ghfake.Server {
	t.Helper()
	srv := ghfake.New()
	t.Cleanup(srv.Close)
	return srv
}

func approvalBy(login string) ghfake.M {
	return ghfake.M{
		"id": 99, "state": "APPROVED", "body": "", "commit_id": "sha1",
		"submitted_at": ghfake.Stamp(time.Second),
		"html_url":     ghfake.PullURL + "#pullrequestreview-99",
		"user":         ghfake.M{"login": login},
	}
}

func after(d time.Duration, srv *ghfake.Server, fn func(s *ghfake.Server)) {
	go func() {
		time.Sleep(d)
		srv.Edit(fn)
	}()
}

const where = "url=" + ghfake.PullURL

func TestBadInvocationsExitTwoWithoutCallingGitHub(t *testing.T) {
	cases := map[string][]string{
		"no url":         {"--on", "check"},
		"not a pr url":   {"--where", "url=https://github.com/acme/widgets"},
		"unknown type":   {"--where", where, "--on", "pr.exploded"},
		"unknown field":  {"--where", where, "--where", "colour=red"},
		"short interval": {"--where", where, "--interval", "1ms"},
		"bad since":      {"--where", where, "--since", "yesterday"},
		"stray argument": {"--where", where, "extra"},
		"unknown flag":   {"--where", where, "--pr", "7"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			srv := fake(t)
			got := watch(t, srv, args...)
			if got.code != exitUsage || got.stderr == "" || got.stdout != "" {
				t.Fatalf("got %+v", got)
			}
			if requests, _ := srv.Counts(); requests != 0 {
				t.Fatalf("made %d requests before rejecting the flags", requests)
			}
		})
	}
}

func TestHelpPrintsUsage(t *testing.T) {
	got := watch(t, nil, "--help")
	if got.code != exitOK || !strings.Contains(got.stdout, "--where KEY=VALUE") {
		t.Fatalf("got %+v", got)
	}
}

func TestOnceExitsZeroOnTheFirstMatch(t *testing.T) {
	srv := fake(t)
	after(50*time.Millisecond, srv, func(s *ghfake.Server) {
		s.Statuses["sha1"] = []ghfake.M{{
			"context": "ci", "state": "success", "description": "ok", "target_url": "https://ci.example/1",
			"updated_at": ghfake.Stamp(time.Second), "creator": ghfake.M{"login": "ci-bot"},
		}}
		s.Reviews = []ghfake.M{approvalBy("dana-reviewer")}
	})
	got := watch(t, srv, "--where", where, "--on", "pr.review_submitted", "--where", "outcome=approved",
		"--where", "author=me", "--once", "--interval", "10ms", "--timeout", "5s")
	recs := got.records(t)
	if got.code != exitOK || len(recs) != 1 || recs[0].Type != record.PRReviewSubmitted || recs[0].Actor != "dana-reviewer" {
		t.Fatalf("got %+v", got)
	}
}

func TestTimeoutExits124(t *testing.T) {
	got := watch(t, fake(t), "--where", where, "--interval", "10ms", "--timeout", "150ms")
	if got.code != exitTimeout || got.stdout != "" {
		t.Fatalf("got %+v", got)
	}
}

func TestOwnEventsAreDroppedUnlessAsked(t *testing.T) {
	srv := fake(t)
	srv.Edit(func(s *ghfake.Server) { s.Login = "dana-reviewer" })
	after(40*time.Millisecond, srv, func(s *ghfake.Server) { s.Reviews = []ghfake.M{approvalBy("dana-reviewer")} })
	got := watch(t, srv, "--where", where, "--interval", "10ms", "--timeout", "300ms")
	if got.code != exitTimeout || got.stdout != "" {
		t.Fatalf("own review should not be printed: %+v", got)
	}

	srv = fake(t)
	srv.Edit(func(s *ghfake.Server) { s.Login = "dana-reviewer" })
	after(40*time.Millisecond, srv, func(s *ghfake.Server) { s.Reviews = []ghfake.M{approvalBy("dana-reviewer")} })
	got = watch(t, srv, "--where", where, "--include-self", "--once", "--interval", "10ms", "--timeout", "5s")
	if got.code != exitOK || len(got.records(t)) != 1 {
		t.Fatalf("--include-self should print it: %+v", got)
	}
}

func TestSinceReplaysThenOnceExits(t *testing.T) {
	srv := fake(t)
	srv.Edit(func(s *ghfake.Server) {
		r := approvalBy("dana-reviewer")
		r["submitted_at"] = ghfake.Stamp(-2 * time.Minute)
		s.Reviews = []ghfake.M{r}
	})
	got := watch(t, srv, "--where", where, "--since", "5m", "--once", "--timeout", "5s")
	if got.code != exitOK || len(got.records(t)) != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestFailuresMapToExitCodes(t *testing.T) {
	srv := fake(t)
	srv.Edit(func(s *ghfake.Server) { s.Status = 401 })
	if got := watch(t, srv, "--where", where); got.code != exitUsage || !strings.Contains(got.stderr, "gh auth login") {
		t.Fatalf("a rejected token: %+v", got)
	}

	missing := "url=https://github.com/acme/widgets/pull/8"
	if got := watch(t, fake(t), "--where", missing); got.code != exitUsage {
		t.Fatalf("a pull request that cannot be read: %+v", got)
	}

	if got := watch(t, nil, "--where", where); got.code != exitUnreachable {
		t.Fatalf("GitHub unreachable: %+v", got)
	}
}

func TestABlipMidWatchIsRetried(t *testing.T) {
	srv := fake(t)
	after(40*time.Millisecond, srv, func(s *ghfake.Server) {
		s.FailPaths["/reviews"] = 2
		s.Reviews = []ghfake.M{approvalBy("dana-reviewer")}
	})
	got := watch(t, srv, "--where", where, "--once", "--interval", "10ms", "--timeout", "5s")
	if got.code != exitOK || len(got.records(t)) != 1 || !strings.Contains(got.stderr, "retrying") {
		t.Fatalf("got %+v", got)
	}
}
