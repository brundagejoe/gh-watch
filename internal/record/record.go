// Package record defines the one JSON object gh-watch prints per event.
package record

import "time"

const (
	PROpened          = "pr.opened"
	PRClosed          = "pr.closed"
	PRMerged          = "pr.merged"
	PRPushed          = "pr.pushed"
	PRReviewRequested = "pr.review_requested"
	PRReviewSubmitted = "pr.review_submitted"
	PRComment         = "pr.comment"
	Check             = "check"
	// ChecksSettled reports that no check on the head commit is still running.
	ChecksSettled = "checks.settled"
)

var Types = []string{
	PROpened, PRClosed, PRMerged, PRPushed,
	PRReviewRequested, PRReviewSubmitted, PRComment, Check, ChecksSettled,
}

const (
	OutcomeRunning = "running"
	OutcomeWaiting = "waiting"
	OutcomePassed  = "passed"
	OutcomeFailed  = "failed"

	OutcomeApproved         = "approved"
	OutcomeChangesRequested = "changes_requested"
	OutcomeCommented        = "commented"
)

type Record struct {
	ID   string    `json:"id"`
	At   time.Time `json:"at"`
	Type string    `json:"type"`
	Repo string    `json:"repo"`
	PR   int       `json:"pr"`
	// URL is always the pull request's own page.
	URL string `json:"url"`
	// Link is the page for this specific event: the review, the comment, the build.
	Link      string   `json:"link"`
	Actor     string   `json:"actor"`
	Author    string   `json:"author"`
	Reviewers []string `json:"reviewers"`
	Mentions  []string `json:"mentions"`
	Name      string   `json:"name"`
	Outcome   string   `json:"outcome"`
	SHA       string   `json:"sha"`
}
