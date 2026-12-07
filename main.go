// gh-watch prints one JSON line for each thing that happens to a pull request.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/brundagejoe/gh-watch/internal/filter"
	"github.com/brundagejoe/gh-watch/internal/github"
	"github.com/brundagejoe/gh-watch/internal/poll"
)

const (
	exitOK          = 0
	exitUsage       = 2
	exitUnreachable = 3
	exitTimeout     = 124
	exitInterrupted = 130
)

const (
	defaultInterval = 15 * time.Second
	// Once the caller has less than a tenth of their GitHub quota left, sweeps
	// slow to this so the watch stops competing with real work.
	lowQuotaInterval = 2 * time.Minute
	// Consecutive failed sweeps tolerated before giving up on GitHub.
	failureLimit = 8
)

var minInterval = 5 * time.Second

const usage = `Print one JSON line for each thing that happens to a pull request.

USAGE
  gh watch --where url=<pull request URL> [flags]

FLAGS
  --on TYPES            Event types to print, comma separated. Default: all.
                        pr.opened pr.closed pr.merged pr.pushed
                        pr.review_requested pr.review_submitted pr.comment
                        check checks.settled
                        "pr.*" matches every pr type. TYPE:OUTCOME narrows one
                        type, as in check:failed.
  --where KEY=VALUE     A record field must equal VALUE. Repeat to require all.
                        On reviewers and mentions it means "contains".
                        "me" stands for your GitHub login. url is required.
  --once                Exit after the first matching event.
  --since WHEN          Also print what already happened after WHEN, then carry
                        on live. WHEN is a duration (5m) or a time (RFC 3339).
  --timeout DURATION    Give up after this long.
  --interval DURATION   How often to ask GitHub. Default 15s, minimum 5s.
  --include-self        Also print events you caused yourself.

OUTCOMES
  check                 running, waiting, passed, failed
                        waiting means the check is blocked on a person.
  checks.settled        Printed when no check has been running for 30s.
                        failed if any check failed, else waiting if any is
                        waiting, else passed.
  pr.review_submitted   approved, changes_requested, commented

EXIT CODES
  0    matched with --once
  2    bad flags, not signed in, or the pull request cannot be read
  3    GitHub cannot be reached
  124  --timeout passed
  130  interrupted

EXAMPLE
  gh watch --where url=https://github.com/OWNER/REPO/pull/123 \
    --on check:failed,checks.settled --once --timeout 30m
`

type deps struct {
	stdout io.Writer
	stderr io.Writer
	apiURL string
	token  func(context.Context) (string, error)
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], deps{
		stdout: os.Stdout,
		stderr: os.Stderr,
		apiURL: "https://api.github.com",
		token:  ghToken,
	}))
}

// ghToken returns the token gh itself would use.
func ghToken(ctx context.Context) (string, error) {
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v, nil
		}
	}
	out, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err != nil {
		return "", errors.New("no GitHub token: run `gh auth login`")
	}
	return strings.TrimSpace(string(out)), nil
}

func run(ctx context.Context, args []string, d deps) int {
	fs := flag.NewFlagSet("gh watch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	var (
		on          = fs.String("on", "", "")
		where       multiFlag
		once        = fs.Bool("once", false, "")
		since       = fs.String("since", "", "")
		timeout     = fs.Duration("timeout", 0, "")
		interval    = fs.Duration("interval", defaultInterval, "")
		includeSelf = fs.Bool("include-self", false, "")
	)
	fs.Var(&where, "where", "")

	fail := func(format string, a ...any) int {
		fmt.Fprintf(d.stderr, "gh watch: "+format+"\n", a...)
		return exitUsage
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(d.stdout, usage)
			return exitOK
		}
		return fail("%v. See gh watch --help", err)
	}
	if fs.NArg() > 0 {
		return fail("unexpected argument %q. See gh watch --help", fs.Arg(0))
	}
	f, err := filter.Parse(*on, where)
	if err != nil {
		return fail("%v", err)
	}
	rawURL, ok := f.Lookup("url")
	if !ok {
		return fail("--where url=<pull request URL> is required")
	}
	target, err := poll.ParseURL(rawURL)
	if err != nil {
		return fail("%v", err)
	}
	f.Set("url", target.URL())
	if *interval < minInterval {
		return fail("--interval cannot be shorter than %s", minInterval)
	}
	if *timeout < 0 {
		return fail("--timeout cannot be negative")
	}
	sinceTime, err := parseSince(*since, time.Now())
	if err != nil {
		return fail("%v", err)
	}

	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}
	ended := func() int {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return exitTimeout
		}
		return exitInterrupted
	}

	token, err := d.token(ctx)
	if err != nil {
		return fail("%v", err)
	}
	gh := github.New(d.apiURL, token)

	me, code := login(ctx, gh, d.stderr)
	if code != exitOK {
		if ctx.Err() != nil {
			return ended()
		}
		return code
	}
	f.ResolveMe(me)

	poller := poll.New(gh, target, sinceTime)
	out := json.NewEncoder(d.stdout)
	out.SetEscapeHTML(false)

	failures := 0
	slowed := false
	for sweeps := 0; ; sweeps++ {
		wait := *interval
		recs, err := poller.Sweep(ctx)

		var limited *github.RateLimitError
		switch {
		case err == nil:
			failures = 0
		case ctx.Err() != nil:
			return ended()
		case errors.Is(err, github.ErrUnauthorized):
			return fail("%v. Run `gh auth login`", err)
		case errors.Is(err, github.ErrNotFound):
			return fail("%s: %v", target.URL(), err)
		case errors.As(err, &limited):
			fmt.Fprintf(d.stderr, "gh watch: %v, waiting\n", err)
			wait = max(wait, time.Until(limited.Reset)+time.Second)
		default:
			failures++
			if sweeps == 0 || failures >= failureLimit {
				fmt.Fprintf(d.stderr, "gh watch: cannot reach GitHub: %v\n", err)
				return exitUnreachable
			}
			fmt.Fprintf(d.stderr, "gh watch: %v, retrying\n", err)
		}

		for _, r := range recs {
			if !*includeSelf && me != "" && strings.EqualFold(r.Actor, me) {
				continue
			}
			if !f.Match(r) {
				continue
			}
			if err := out.Encode(r); err != nil {
				return exitInterrupted
			}
			if *once {
				return exitOK
			}
		}

		if rate := gh.Rate(); rate.Limit > 0 && rate.Remaining < rate.Limit/10 {
			if !slowed {
				fmt.Fprintf(d.stderr, "gh watch: GitHub quota is low (%d of %d left), checking every %s\n",
					rate.Remaining, rate.Limit, lowQuotaInterval)
			}
			slowed = true
			wait = max(wait, lowQuotaInterval)
		} else {
			slowed = false
		}

		select {
		case <-ctx.Done():
			return ended()
		case <-time.After(wait):
		}
	}
}

func login(ctx context.Context, gh *github.Client, stderr io.Writer) (string, int) {
	body, err := gh.Get(ctx, "/user")
	switch {
	case err == nil:
	case errors.Is(err, github.ErrUnauthorized):
		fmt.Fprintf(stderr, "gh watch: %v. Run `gh auth login`\n", err)
		return "", exitUsage
	default:
		fmt.Fprintf(stderr, "gh watch: cannot reach GitHub: %v\n", err)
		return "", exitUnreachable
	}
	var user struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(body, &user); err != nil {
		fmt.Fprintf(stderr, "gh watch: cannot reach GitHub: %v\n", err)
		return "", exitUnreachable
	}
	return user.Login, exitOK
}

func parseSince(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return time.Time{}, errors.New("--since cannot be negative")
		}
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("--since wants a duration like 5m or a time like 2026-01-02T15:04:05Z, got %q", s)
}
