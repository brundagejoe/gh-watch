package poll

import (
	"context"
	"testing"
	"time"

	"github.com/brundagejoe/gh-watch/internal/ghfake"
	"github.com/brundagejoe/gh-watch/internal/github"
	"github.com/brundagejoe/gh-watch/internal/record"
)

type M = ghfake.M

func setup(t *testing.T, since time.Time) (*ghfake.Server, *Poller) {
	t.Helper()
	srv := ghfake.New()
	t.Cleanup(srv.Close)
	target, err := ParseURL(ghfake.PullURL)
	if err != nil {
		t.Fatal(err)
	}
	return srv, New(github.New(srv.URL, "token"), target, since)
}

func sweep(t *testing.T, p *Poller) []record.Record {
	t.Helper()
	recs, err := p.Sweep(context.Background())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return recs
}

func only(t *testing.T, recs []record.Record) record.Record {
	t.Helper()
	if len(recs) != 1 {
		t.Fatalf("want 1 record, got %d: %+v", len(recs), recs)
	}
	return recs[0]
}

func review(id int, login, state string, at string) M {
	return M{
		"id": id, "state": state, "body": "", "commit_id": "sha1", "submitted_at": at,
		"html_url": ghfake.PullURL + "#pullrequestreview-1", "user": M{"login": login},
	}
}

func chromatic(state, description string) M {
	return M{
		"context": "UI Tests: widgets Storybook", "state": state, "description": description,
		"target_url": "https://www.chromatic.com/build?appId=abc&number=9",
		"updated_at": ghfake.Stamp(time.Second), "creator": M{"login": "chromatic-com[bot]"},
	}
}

func TestParseURL(t *testing.T) {
	for _, raw := range []string{
		"https://github.com/acme/widgets/pull/7",
		"https://github.com/acme/widgets/pull/7/files",
		"https://github.com/acme/widgets/pull/7#issuecomment-1",
	} {
		target, err := ParseURL(raw)
		if err != nil || target.URL() != ghfake.PullURL {
			t.Errorf("ParseURL(%q) = %+v, %v", raw, target, err)
		}
	}
	for _, raw := range []string{"", "acme/widgets#7", "https://github.com/acme/widgets/issues/7"} {
		if _, err := ParseURL(raw); err == nil {
			t.Errorf("ParseURL(%q) should fail", raw)
		}
	}
}

func TestFirstSweepIsSilentThenNewReviewIsReported(t *testing.T) {
	srv, p := setup(t, time.Time{})
	srv.Edit(func(s *ghfake.Server) {
		s.Reviews = []M{review(1, "dana-reviewer", "COMMENTED", ghfake.Stamp(-time.Hour))}
	})
	if recs := sweep(t, p); len(recs) != 0 {
		t.Fatalf("first sweep should report nothing, got %+v", recs)
	}

	srv.Edit(func(s *ghfake.Server) {
		s.Reviews = append(s.Reviews, review(2, "dana-reviewer", "CHANGES_REQUESTED", ghfake.Stamp(0)))
	})
	r := only(t, sweep(t, p))
	if r.Type != record.PRReviewSubmitted || r.Outcome != record.OutcomeChangesRequested ||
		r.Actor != "dana-reviewer" || r.Author != "priya-dev" || r.URL != ghfake.PullURL || r.PR != 7 {
		t.Fatalf("unexpected record: %+v", r)
	}
	if recs := sweep(t, p); len(recs) != 0 {
		t.Fatalf("a review is reported once, got %+v", recs)
	}
}

func TestChromaticAwaitingAcceptanceIsWaitingNotRunning(t *testing.T) {
	srv, p := setup(t, time.Time{})
	sweep(t, p)

	srv.Edit(func(s *ghfake.Server) { s.Statuses["sha1"] = []M{chromatic("pending", "Running 40 tests…")} })
	if r := only(t, sweep(t, p)); r.Type != record.Check || r.Outcome != record.OutcomeRunning {
		t.Fatalf("a build in progress should be running: %+v", r)
	}

	srv.Edit(func(s *ghfake.Server) {
		s.Statuses["sha1"] = []M{chromatic("pending", "3 changes must be accepted as baselines")}
	})
	r := only(t, sweep(t, p))
	if r.Outcome != record.OutcomeWaiting || r.Name != "UI Tests: widgets Storybook" ||
		r.Link != "https://www.chromatic.com/build?appId=abc&number=9" || r.URL != ghfake.PullURL {
		t.Fatalf("a build awaiting acceptance should be waiting: %+v", r)
	}

	srv.Edit(func(s *ghfake.Server) { s.Statuses["sha1"] = []M{chromatic("success", "Accepted")} })
	if r := only(t, sweep(t, p)); r.Outcome != record.OutcomePassed {
		t.Fatalf("an accepted build should be passed: %+v", r)
	}
}

func TestCheckRunOutcomesAndRerunsUseTheNewestRun(t *testing.T) {
	srv, p := setup(t, time.Time{})
	sweep(t, p)

	run := func(id int, status, conclusion string) M {
		return M{
			"id": id, "name": "build", "status": status, "conclusion": conclusion,
			"details_url": "https://ci.example/run", "started_at": ghfake.Stamp(0),
			"app": M{"slug": "github-actions"},
		}
	}
	srv.Edit(func(s *ghfake.Server) { s.CheckRuns["sha1"] = []M{run(1, "completed", "failure")} })
	r := only(t, sweep(t, p))
	if r.Outcome != record.OutcomeFailed || r.Actor != "github-actions[bot]" || r.Name != "build" {
		t.Fatalf("unexpected record: %+v", r)
	}

	srv.Edit(func(s *ghfake.Server) {
		s.CheckRuns["sha1"] = []M{run(2, "in_progress", ""), run(1, "completed", "failure")}
	})
	if r := only(t, sweep(t, p)); r.Outcome != record.OutcomeRunning {
		t.Fatalf("the re-run should win over the old failure: %+v", r)
	}

	srv.Edit(func(s *ghfake.Server) {
		s.CheckRuns["sha1"] = []M{run(2, "completed", "action_required"), run(1, "completed", "failure")}
	})
	if r := only(t, sweep(t, p)); r.Outcome != record.OutcomeWaiting {
		t.Fatalf("action_required should be waiting: %+v", r)
	}
}

func TestPushReportsWhoPushedAndStartsChecksOver(t *testing.T) {
	srv, p := setup(t, time.Time{})
	srv.Edit(func(s *ghfake.Server) { s.Statuses["sha1"] = []M{chromatic("success", "ok")} })
	sweep(t, p)

	srv.Edit(func(s *ghfake.Server) {
		s.Pull["head"] = M{"sha": "sha2"}
		s.Pull["updated_at"] = ghfake.Stamp(0)
		s.Commits["sha2"] = M{"author": M{"login": "priya-dev"}}
		s.Statuses["sha2"] = []M{chromatic("success", "ok")}
	})
	recs := sweep(t, p)
	if len(recs) != 2 {
		t.Fatalf("want a push and a check, got %+v", recs)
	}
	if recs[0].Type != record.PRPushed || recs[0].Actor != "priya-dev" || recs[0].SHA != "sha2" {
		t.Fatalf("unexpected push record: %+v", recs[0])
	}
	if recs[1].Type != record.Check || recs[1].Outcome != record.OutcomePassed || recs[1].SHA != "sha2" {
		t.Fatalf("a check on the new commit is new even if its outcome matches the old one: %+v", recs[1])
	}
}

func TestMergeCloseAndReviewRequest(t *testing.T) {
	srv, p := setup(t, time.Time{})
	sweep(t, p)

	srv.Edit(func(s *ghfake.Server) {
		s.Pull["requested_reviewers"] = []M{{"login": "dana-reviewer"}}
		s.Pull["updated_at"] = ghfake.Stamp(0)
	})
	r := only(t, sweep(t, p))
	if r.Type != record.PRReviewRequested || len(r.Reviewers) != 1 || r.Reviewers[0] != "dana-reviewer" {
		t.Fatalf("unexpected record: %+v", r)
	}

	srv.Edit(func(s *ghfake.Server) {
		s.Pull["state"] = "closed"
		s.Pull["merged"] = true
		s.Pull["merged_at"] = ghfake.Stamp(0)
		s.Pull["closed_at"] = ghfake.Stamp(0)
		s.Pull["merged_by"] = M{"login": "dana-reviewer"}
	})
	if r := only(t, sweep(t, p)); r.Type != record.PRMerged || r.Actor != "dana-reviewer" {
		t.Fatalf("a merge is reported as merged, not closed: %+v", r)
	}
}

func TestCommentsCarryMentionsAndEditsAreNotEvents(t *testing.T) {
	srv, p := setup(t, time.Time{})
	srv.Edit(func(s *ghfake.Server) {
		s.IssueComments = []M{{
			"id": 1, "body": "old", "html_url": "u1", "user": M{"login": "dana-reviewer"},
			"created_at": ghfake.Stamp(-time.Hour), "updated_at": ghfake.Stamp(-time.Hour),
		}}
	})
	sweep(t, p)

	srv.Edit(func(s *ghfake.Server) {
		s.IssueComments[0]["updated_at"] = ghfake.Stamp(2 * time.Second)
		s.ReviewComments = []M{{
			"id": 2, "body": "cc @lee-oncall and @acme/platform, not an email@example.com",
			"html_url": "u2", "user": M{"login": "dana-reviewer"},
			"created_at": ghfake.Stamp(2 * time.Second), "updated_at": ghfake.Stamp(2 * time.Second),
		}}
	})
	r := only(t, sweep(t, p))
	if r.Type != record.PRComment || r.Link != "u2" || len(r.Mentions) != 1 || r.Mentions[0] != "lee-oncall" {
		t.Fatalf("unexpected record: %+v", r)
	}
}

func TestSinceReplaysWhatAlreadyHappened(t *testing.T) {
	srv, p := setup(t, time.Now().Add(-5*time.Minute))
	srv.Edit(func(s *ghfake.Server) {
		s.Reviews = []M{
			review(1, "dana-reviewer", "COMMENTED", ghfake.Stamp(-time.Hour)),
			review(2, "dana-reviewer", "APPROVED", ghfake.Stamp(-2*time.Minute)),
		}
		old := chromatic("success", "ok")
		old["context"] = "old check"
		old["updated_at"] = ghfake.Stamp(-time.Hour)
		recent := chromatic("pending", "1 change must be accepted as baseline")
		recent["updated_at"] = ghfake.Stamp(-time.Minute)
		s.Statuses["sha1"] = []M{old, recent}
	})
	recs := sweep(t, p)
	if len(recs) != 3 {
		t.Fatalf("want the recent review, the recent check and the settle, got %+v", recs)
	}
	if recs[0].Outcome != record.OutcomeApproved || recs[1].Type != record.Check ||
		recs[1].Outcome != record.OutcomeWaiting || recs[2].Type != record.ChecksSettled {
		t.Fatalf("records should be oldest first: %+v", recs)
	}
	if recs := sweep(t, p); len(recs) != 0 {
		t.Fatalf("replay happens once, got %+v", recs)
	}
}

func TestUnchangedPullRequestCostsOnlyConditionalRequests(t *testing.T) {
	srv, p := setup(t, time.Time{})
	sweep(t, p)
	before, _ := srv.Counts()
	sweep(t, p)
	after, notModified := srv.Counts()
	if made := after - before; made == 0 || notModified != made {
		t.Fatalf("second sweep made %d requests, %d answered 304", made, notModified)
	}
}

func TestFailedSweepLosesNothing(t *testing.T) {
	srv, p := setup(t, time.Time{})
	sweep(t, p)

	srv.Edit(func(s *ghfake.Server) {
		s.Pull["state"] = "closed"
		s.Pull["closed_at"] = ghfake.Stamp(0)
		s.FailPaths["/reviews"] = 1
	})
	if _, err := p.Sweep(context.Background()); err == nil {
		t.Fatal("the sweep should fail when reviews cannot be read")
	}
	if r := only(t, sweep(t, p)); r.Type != record.PRClosed {
		t.Fatalf("the close seen during the failed sweep should still be reported: %+v", r)
	}
}

func TestSettledIsReportedOncePerQuietSpellWithTheWorstOutcome(t *testing.T) {
	old := settleDelay
	settleDelay = 0
	t.Cleanup(func() { settleDelay = old })

	srv, p := setup(t, time.Now().Add(-time.Minute))
	sweep(t, p)

	status := func(name, state, description string, offset time.Duration) M {
		s := chromatic(state, description)
		s["context"] = name
		s["updated_at"] = ghfake.Stamp(offset)
		return s
	}
	types := func(recs []record.Record) string {
		out := ""
		for _, r := range recs {
			out += r.Type + ":" + r.Outcome + " "
		}
		return out
	}

	srv.Edit(func(s *ghfake.Server) {
		s.Statuses["sha1"] = []M{status("unit", "pending", "running", -10*time.Second)}
	})
	if got := types(sweep(t, p)); got != "check:running " {
		t.Fatalf("nothing settles while a check runs: %s", got)
	}

	srv.Edit(func(s *ghfake.Server) { s.Statuses["sha1"] = []M{status("unit", "success", "ok", -9*time.Second)} })
	recs := sweep(t, p)
	if got := types(recs); got != "check:passed checks.settled:passed " {
		t.Fatalf("got %s", got)
	}
	if last := recs[1]; last.SHA != "sha1" || last.URL != ghfake.PullURL || last.Author != "priya-dev" {
		t.Fatalf("unexpected settled record: %+v", last)
	}
	if got := types(sweep(t, p)); got != "" {
		t.Fatalf("a quiet spell is reported once: %s", got)
	}

	srv.Edit(func(s *ghfake.Server) {
		s.Statuses["sha1"] = []M{
			status("unit", "success", "ok", -9*time.Second),
			status("UI Tests", "pending", "2 changes must be accepted as baselines", -8*time.Second),
		}
	})
	if got := types(sweep(t, p)); got != "check:waiting checks.settled:waiting " {
		t.Fatalf("a check waiting on a person does not hold up settling: %s", got)
	}

	srv.Edit(func(s *ghfake.Server) {
		s.Statuses["sha1"] = append(s.Statuses["sha1"], status("lint", "failure", "2 errors", -7*time.Second))
	})
	if got := types(sweep(t, p)); got != "check:failed checks.settled:failed " {
		t.Fatalf("failed outranks waiting: %s", got)
	}
}

func TestChecksThatJustFinishedHaveNotSettledYet(t *testing.T) {
	srv, p := setup(t, time.Time{})
	sweep(t, p)
	srv.Edit(func(s *ghfake.Server) { s.Statuses["sha1"] = []M{chromatic("success", "ok")} })
	if r := only(t, sweep(t, p)); r.Type != record.Check {
		t.Fatalf("the next workflow may not have registered yet: %+v", r)
	}
}

func TestSinceReplaysASettleThatAlreadyHappened(t *testing.T) {
	srv, p := setup(t, time.Now().Add(-10*time.Minute))
	srv.Edit(func(s *ghfake.Server) {
		done := chromatic("success", "ok")
		done["updated_at"] = ghfake.Stamp(-5 * time.Minute)
		s.Statuses["sha1"] = []M{done}
	})
	recs := sweep(t, p)
	if len(recs) != 2 || recs[1].Type != record.ChecksSettled || recs[1].Outcome != record.OutcomePassed {
		t.Fatalf("got %+v", recs)
	}
}

func TestResumingJustAfterTheLastCheckStillSeesTheSettle(t *testing.T) {
	finished := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	srv, p := setup(t, finished.Add(time.Second))
	srv.Edit(func(s *ghfake.Server) {
		done := chromatic("failure", "1 test failed")
		done["updated_at"] = finished.UTC().Format(time.RFC3339)
		s.Statuses["sha1"] = []M{done}
	})
	r := only(t, sweep(t, p))
	if r.Type != record.ChecksSettled || r.Outcome != record.OutcomeFailed || !r.At.Equal(finished.Add(settleDelay)) {
		t.Fatalf("got %+v", r)
	}

	resumed := New(github.New(srv.URL, "token"), p.target, r.At.Add(time.Second))
	if recs := sweep(t, resumed); len(recs) != 0 {
		t.Fatalf("resuming after the settle replays nothing, got %+v", recs)
	}
}
