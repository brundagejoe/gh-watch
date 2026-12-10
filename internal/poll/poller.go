// Package poll turns the state of one pull request into a stream of records by
// reading it repeatedly and reporting what changed between reads.
package poll

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/brundagejoe/gh-watch/internal/github"
	"github.com/brundagejoe/gh-watch/internal/record"
)

type Target struct {
	Owner  string
	Repo   string
	Number int
}

var prURL = regexp.MustCompile(`^https://github\.com/([^/\s]+)/([^/\s]+)/pull/(\d+)(?:[/?#].*)?$`)

func ParseURL(raw string) (Target, error) {
	m := prURL.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return Target{}, fmt.Errorf("%q is not a pull request URL like https://github.com/OWNER/REPO/pull/123", raw)
	}
	n, _ := strconv.Atoi(m[3])
	return Target{Owner: m[1], Repo: m[2], Number: n}, nil
}

func (t Target) URL() string {
	return fmt.Sprintf("https://github.com/%s/%s/pull/%d", t.Owner, t.Repo, t.Number)
}

func (t Target) RepoName() string { return t.Owner + "/" + t.Repo }

type prState struct {
	open      bool
	merged    bool
	sha       string
	reviewers map[string]bool
}

// Poller remembers what it has already reported about one pull request.
type Poller struct {
	gh     *github.Client
	target Target

	// floor is the moment the watch starts caring: the --since time, or
	// GitHub's clock at the first read. Nothing older is reported.
	floor     time.Time
	replay    bool
	baselined bool

	pr           prState
	seenReviews  map[int64]bool
	seenComments map[string]bool
	checks       map[string]string
	settledID    string
}

// settleDelay is how long the checks must have been quiet before they count as
// settled. One workflow often finishes moments before the next one registers.
var settleDelay = 30 * time.Second

// New returns a poller for target. A non-zero since replays what happened
// after that time on the first sweep.
func New(gh *github.Client, target Target, since time.Time) *Poller {
	return &Poller{
		gh:           gh,
		target:       target,
		floor:        since,
		replay:       !since.IsZero(),
		seenReviews:  map[int64]bool{},
		seenComments: map[string]bool{},
		checks:       map[string]string{},
	}
}

// Sweep reads the pull request once and returns what changed since the last
// sweep, oldest first. The first sweep only establishes a baseline unless the
// poller was given a since time. A failed sweep changes nothing, so the next
// one reports whatever this one would have.
func (p *Poller) Sweep(ctx context.Context) ([]record.Record, error) {
	next := *p
	next.pr.reviewers = maps.Clone(p.pr.reviewers)
	next.seenReviews = maps.Clone(p.seenReviews)
	next.seenComments = maps.Clone(p.seenComments)
	next.checks = maps.Clone(p.checks)

	recs, err := next.sweep(ctx)
	if err != nil {
		return nil, err
	}
	*p = next
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].At.Before(recs[j].At) })
	return recs, nil
}

type userJSON struct {
	Login string `json:"login"`
}

type pullJSON struct {
	State     string     `json:"state"`
	Merged    bool       `json:"merged"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	ClosedAt  *time.Time `json:"closed_at"`
	MergedAt  *time.Time `json:"merged_at"`
	User      userJSON   `json:"user"`
	MergedBy  *userJSON  `json:"merged_by"`
	Head      struct {
		SHA string `json:"sha"`
	} `json:"head"`
	RequestedReviewers []userJSON `json:"requested_reviewers"`
}

type reviewJSON struct {
	ID          int64      `json:"id"`
	State       string     `json:"state"`
	Body        string     `json:"body"`
	HTMLURL     string     `json:"html_url"`
	CommitID    string     `json:"commit_id"`
	SubmittedAt *time.Time `json:"submitted_at"`
	User        userJSON   `json:"user"`
}

type commentJSON struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	HTMLURL   string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at"`
	User      userJSON  `json:"user"`
}

type checkRunsJSON struct {
	CheckRuns []struct {
		ID          int64      `json:"id"`
		Name        string     `json:"name"`
		Status      string     `json:"status"`
		Conclusion  string     `json:"conclusion"`
		HTMLURL     string     `json:"html_url"`
		DetailsURL  string     `json:"details_url"`
		StartedAt   *time.Time `json:"started_at"`
		CompletedAt *time.Time `json:"completed_at"`
		App         *struct {
			Slug string `json:"slug"`
		} `json:"app"`
	} `json:"check_runs"`
}

type combinedStatusJSON struct {
	Statuses []struct {
		Context     string    `json:"context"`
		State       string    `json:"state"`
		Description string    `json:"description"`
		TargetURL   string    `json:"target_url"`
		UpdatedAt   time.Time `json:"updated_at"`
		Creator     *userJSON `json:"creator"`
	} `json:"statuses"`
}

type commitJSON struct {
	Author    *userJSON `json:"author"`
	Committer *userJSON `json:"committer"`
}

type checkInfo struct {
	id      int64
	outcome string
	link    string
	actor   string
	at      time.Time
}

func (p *Poller) repoPath(format string, args ...any) string {
	return fmt.Sprintf("/repos/%s/%s/", p.target.Owner, p.target.Repo) + fmt.Sprintf(format, args...)
}

func (p *Poller) sweep(ctx context.Context) ([]record.Record, error) {
	body, err := p.gh.Get(ctx, p.repoPath("pulls/%d", p.target.Number))
	if err != nil {
		return nil, err
	}
	var pr pullJSON
	if err := json.Unmarshal(body, &pr); err != nil {
		return nil, fmt.Errorf("reading the pull request: %w", err)
	}

	first := !p.baselined
	if first && !p.replay {
		p.floor = p.gh.ServerTime()
		if p.floor.IsZero() {
			p.floor = time.Now()
		}
	}

	reviewers := []string{}
	cur := prState{open: pr.State == "open", merged: pr.Merged, sha: pr.Head.SHA, reviewers: map[string]bool{}}
	for _, u := range pr.RequestedReviewers {
		reviewers = append(reviewers, u.Login)
		cur.reviewers[strings.ToLower(u.Login)] = true
	}
	base := record.Record{
		Repo:      p.target.RepoName(),
		PR:        p.target.Number,
		URL:       p.target.URL(),
		Link:      p.target.URL(),
		Author:    pr.User.Login,
		Reviewers: reviewers,
		Mentions:  []string{},
		SHA:       pr.Head.SHA,
	}

	var recs []record.Record
	emit := func(r record.Record) {
		if r.At.IsZero() {
			r.At = time.Now()
		}
		r.At = r.At.UTC()
		recs = append(recs, r)
	}
	prEvent := func(kind, suffix, actor string, at time.Time) {
		r := base
		r.Type = kind
		r.ID = fmt.Sprintf("pr:%d:%s", p.target.Number, suffix)
		r.Actor = actor
		r.At = at
		emit(r)
	}
	after := func(t *time.Time) bool { return t != nil && t.After(p.floor) }

	mergedBy := ""
	if pr.MergedBy != nil {
		mergedBy = pr.MergedBy.Login
	}

	if first {
		if p.replay {
			if pr.CreatedAt.After(p.floor) {
				prEvent(record.PROpened, "opened", pr.User.Login, pr.CreatedAt)
			}
			switch {
			case pr.Merged && after(pr.MergedAt):
				prEvent(record.PRMerged, "merged", mergedBy, *pr.MergedAt)
			case !cur.open && !pr.Merged && after(pr.ClosedAt):
				prEvent(record.PRClosed, "closed", "", *pr.ClosedAt)
			}
		}
	} else {
		switch {
		case cur.merged && !p.pr.merged:
			prEvent(record.PRMerged, "merged", mergedBy, deref(pr.MergedAt, pr.UpdatedAt))
		case !cur.open && p.pr.open:
			prEvent(record.PRClosed, "closed:"+stamp(pr.UpdatedAt), "", deref(pr.ClosedAt, pr.UpdatedAt))
		case cur.open && !p.pr.open:
			prEvent(record.PROpened, "reopened:"+stamp(pr.UpdatedAt), "", pr.UpdatedAt)
		}
		if cur.sha != p.pr.sha {
			prEvent(record.PRPushed, "pushed:"+short(cur.sha), p.pusher(ctx, cur.sha), pr.UpdatedAt)
			p.checks = map[string]string{}
			p.gh.Forget("/commits/" + p.pr.sha + "/")
		}
		added := []string{}
		for _, login := range reviewers {
			if !p.pr.reviewers[strings.ToLower(login)] {
				added = append(added, login)
			}
		}
		if len(added) > 0 {
			sort.Strings(added)
			prEvent(record.PRReviewRequested, "review_requested:"+strings.Join(added, ",")+":"+stamp(pr.UpdatedAt), "", pr.UpdatedAt)
		}
	}
	p.pr = cur

	pages, err := p.gh.GetPages(ctx, p.repoPath("pulls/%d/reviews?per_page=100", p.target.Number))
	if err != nil {
		return nil, err
	}
	for _, page := range pages {
		var reviews []reviewJSON
		if err := json.Unmarshal(page, &reviews); err != nil {
			return nil, fmt.Errorf("reading reviews: %w", err)
		}
		for _, rv := range reviews {
			if strings.EqualFold(rv.State, "PENDING") || p.seenReviews[rv.ID] {
				continue
			}
			p.seenReviews[rv.ID] = true
			outcome := reviewOutcome(rv.State)
			if outcome == "" || (first && !after(rv.SubmittedAt)) {
				continue
			}
			r := base
			r.Type = record.PRReviewSubmitted
			r.ID = fmt.Sprintf("review:%d", rv.ID)
			r.Actor = rv.User.Login
			r.Outcome = outcome
			r.Link = rv.HTMLURL
			r.Mentions = mentions(rv.Body)
			if rv.CommitID != "" {
				r.SHA = rv.CommitID
			}
			r.At = deref(rv.SubmittedAt, time.Time{})
			emit(r)
		}
	}

	since := url.QueryEscape(p.floor.UTC().Format(time.RFC3339))
	for _, src := range []struct{ kind, path string }{
		{"comment", p.repoPath("issues/%d/comments?per_page=100&since=%s", p.target.Number, since)},
		{"review-comment", p.repoPath("pulls/%d/comments?per_page=100&since=%s", p.target.Number, since)},
	} {
		pages, err := p.gh.GetPages(ctx, src.path)
		if err != nil {
			return nil, err
		}
		for _, page := range pages {
			var comments []commentJSON
			if err := json.Unmarshal(page, &comments); err != nil {
				return nil, fmt.Errorf("reading comments: %w", err)
			}
			for _, c := range comments {
				key := fmt.Sprintf("%s:%d", src.kind, c.ID)
				if p.seenComments[key] {
					continue
				}
				p.seenComments[key] = true
				// The since parameter matches on last update, so an edit to an
				// older comment comes back too. Only new comments are events.
				if c.CreatedAt.Before(p.floor) {
					continue
				}
				r := base
				r.Type = record.PRComment
				r.ID = key
				r.Actor = c.User.Login
				r.Link = c.HTMLURL
				r.Mentions = mentions(c.Body)
				r.At = c.CreatedAt
				emit(r)
			}
		}
	}

	checks, err := p.readChecks(ctx, cur.sha)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(checks))
	for name := range checks {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		info := checks[name]
		if prev, seen := p.checks[name]; seen && prev == info.outcome {
			continue
		}
		p.checks[name] = info.outcome
		if first && !(p.replay && info.at.After(p.floor)) {
			continue
		}
		r := base
		r.Type = record.Check
		r.ID = fmt.Sprintf("check:%s:%s:%s", short(cur.sha), name, info.outcome)
		r.Actor = info.actor
		r.Name = name
		r.Outcome = info.outcome
		r.Link = info.link
		r.At = info.at
		emit(r)
	}

	if r, ok := p.settled(checks, cur.sha); ok {
		r.Repo, r.PR, r.URL, r.Author = base.Repo, base.PR, base.URL, base.Author
		r.Reviewers, r.Mentions = base.Reviewers, base.Mentions
		emit(r)
	}

	p.baselined = true
	return recs, nil
}

// settled returns a record once per quiet spell: no check is running and the
// newest change is at least settleDelay old. Its outcome is the worst among
// the checks: failed, then waiting, then passed. It is stamped when the quiet
// spell began, settleDelay after the newest change, so a watch resumed just
// after the last check event still sees it.
func (p *Poller) settled(checks map[string]checkInfo, sha string) (record.Record, bool) {
	if len(checks) == 0 {
		return record.Record{}, false
	}
	var newest time.Time
	outcome := record.OutcomePassed
	for _, info := range checks {
		switch info.outcome {
		case record.OutcomeRunning:
			return record.Record{}, false
		case record.OutcomeFailed:
			outcome = record.OutcomeFailed
		case record.OutcomeWaiting:
			if outcome != record.OutcomeFailed {
				outcome = record.OutcomeWaiting
			}
		}
		if info.at.After(newest) {
			newest = info.at
		}
	}
	now := p.gh.ServerTime()
	if now.IsZero() {
		now = time.Now()
	}
	if now.Sub(newest) < settleDelay {
		return record.Record{}, false
	}
	id := fmt.Sprintf("checks:%s:settled:%s", short(sha), stamp(newest))
	if id == p.settledID {
		return record.Record{}, false
	}
	p.settledID = id
	at := newest.Add(settleDelay)
	if !at.After(p.floor) {
		return record.Record{}, false
	}
	return record.Record{
		ID:      id,
		At:      at,
		Type:    record.ChecksSettled,
		Link:    p.target.URL() + "/checks",
		Outcome: outcome,
		SHA:     sha,
	}, true
}

// readChecks gathers everything reporting on a commit, whichever of GitHub's
// two mechanisms it uses, keyed by the name shown on the pull request.
func (p *Poller) readChecks(ctx context.Context, sha string) (map[string]checkInfo, error) {
	out := map[string]checkInfo{}
	if sha == "" {
		return out, nil
	}

	pages, err := p.gh.GetPages(ctx, p.repoPath("commits/%s/check-runs?per_page=100", sha))
	if err != nil {
		return nil, err
	}
	for _, page := range pages {
		var runs checkRunsJSON
		if err := json.Unmarshal(page, &runs); err != nil {
			return nil, fmt.Errorf("reading check runs: %w", err)
		}
		for _, run := range runs.CheckRuns {
			// A re-run creates a second check run with the same name. The
			// newest one is the one the pull request shows.
			if prev, dup := out[run.Name]; dup && prev.id > run.ID {
				continue
			}
			info := checkInfo{
				id:      run.ID,
				outcome: checkRunOutcome(run.Status, run.Conclusion),
				link:    firstNonEmpty(run.DetailsURL, run.HTMLURL),
				at:      deref(run.CompletedAt, deref(run.StartedAt, time.Time{})),
			}
			if run.App != nil && run.App.Slug != "" {
				info.actor = run.App.Slug + "[bot]"
			}
			out[run.Name] = info
		}
	}

	pages, err = p.gh.GetPages(ctx, p.repoPath("commits/%s/status?per_page=100", sha))
	if err != nil {
		return nil, err
	}
	for _, page := range pages {
		var combined combinedStatusJSON
		if err := json.Unmarshal(page, &combined); err != nil {
			return nil, fmt.Errorf("reading commit statuses: %w", err)
		}
		for _, s := range combined.Statuses {
			info := checkInfo{
				outcome: statusOutcome(s.State, s.Description, s.TargetURL),
				link:    s.TargetURL,
				at:      s.UpdatedAt,
			}
			if s.Creator != nil {
				info.actor = s.Creator.Login
			}
			out[s.Context] = info
		}
	}
	return out, nil
}

// pusher names who pushed a commit, or "" when GitHub cannot say. It never
// fails the sweep: knowing the push happened matters more than who did it.
func (p *Poller) pusher(ctx context.Context, sha string) string {
	body, err := p.gh.Get(ctx, p.repoPath("commits/%s", sha))
	if err != nil {
		return ""
	}
	var c commitJSON
	if json.Unmarshal(body, &c) != nil {
		return ""
	}
	if c.Author != nil && c.Author.Login != "" {
		return c.Author.Login
	}
	if c.Committer != nil {
		return c.Committer.Login
	}
	return ""
}

func deref(t *time.Time, fallback time.Time) time.Time {
	if t == nil {
		return fallback
	}
	return *t
}

func stamp(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
