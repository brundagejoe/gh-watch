# gh-watch

Prints one JSON line for each thing that happens to a pull request: pushes, reviews, comments, check results, merges. An agent or script runs it and wakes when the line it wants arrives.

It needs no server. Each `gh watch` asks GitHub directly with your `gh` sign-in.

## Install

```bash
gh extension install brundagejoe/gh-watch
```

From a checkout: `make install`.

## Use

```bash
# Wake on the first failed check, or when every check has finished
gh watch --where url=https://github.com/OWNER/REPO/pull/123 \
  --on check:failed,checks.settled --once --timeout 30m

# Everything other people do on the pull request, as it happens
gh watch --where url=https://github.com/OWNER/REPO/pull/123

# What happened in the last 10 minutes, then carry on live
gh watch --where url=https://github.com/OWNER/REPO/pull/123 --since 10m
```

| Flag | Meaning |
|---|---|
| `--where KEY=VALUE` | A record field must equal VALUE. Repeat to require all. On `reviewers` and `mentions` it means "contains". `me` stands for your GitHub login. `url` is required. |
| `--on TYPES` | Event types to print, comma separated. `pr.*` matches every pr type. `TYPE:OUTCOME` narrows one type, as in `check:failed`. Default: all. |
| `--once` | Exit after the first matching event. |
| `--since WHEN` | Also print what already happened after WHEN. A duration like `5m` or an RFC 3339 time. |
| `--timeout DURATION` | Give up after this long. |
| `--interval DURATION` | How often to ask GitHub. Default 15s, minimum 5s. |
| `--include-self` | Also print events you caused. They are dropped by default so an agent does not wake on its own push or comment. |

Exit codes: `0` matched with `--once`, `124` timed out, `2` bad flags or the pull request cannot be read, `3` GitHub cannot be reached, `130` interrupted.

## The record

```json
{"id":"check:3f9c2a71b8e4:lint:failed","at":"2026-01-02T15:04:05Z","type":"check","repo":"OWNER/REPO","pr":123,"url":"https://github.com/OWNER/REPO/pull/123","link":"https://github.com/OWNER/REPO/actions/runs/1/job/2","actor":"github-actions[bot]","author":"priya-dev","reviewers":[],"mentions":[],"name":"lint","outcome":"failed","sha":"3f9c2a71..."}
```

| Field | Meaning |
|---|---|
| `id` | Stable for the event. The same event always gets the same id. |
| `at` | When it happened, by GitHub's clock. |
| `type` | `pr.opened` `pr.closed` `pr.merged` `pr.pushed` `pr.review_requested` `pr.review_submitted` `pr.comment` `check` `checks.settled` |
| `url` | The pull request page. |
| `link` | The page for this event: the comment, the review, the check run. |
| `actor` | Who caused it. |
| `author` | Who opened the pull request. |
| `reviewers` | People currently asked to review. |
| `mentions` | Logins @-mentioned in a comment or review body. |
| `name` | The check's name. Empty for other types. |
| `outcome` | For `check`: `running`, `waiting`, `passed`, `failed`. For `checks.settled`: `failed`, `waiting`, `passed`. For `pr.review_submitted`: `approved`, `changes_requested`, `commented`. |
| `sha` | The head commit the event applies to. |

`waiting` means the check is blocked on a person, not still working. GitHub reports both as pending, so `gh pr checks --watch` cannot tell them apart. Today that covers Chromatic builds whose changes must be accepted and check runs that end `action_required`. New cases go in `humanWaits` in `internal/poll/classify.go`.

`checks.settled` is printed when no check on the head commit has been running for 30 seconds. Its outcome is the worst among them: `failed` if any failed, else `waiting` if any is waiting on a person, else `passed`. The 30 seconds cover the gap between one workflow finishing and the next one registering. It is printed again each time the checks go quiet after a change, such as a re-run. A pull request with no checks never settles.

## How it reads GitHub

Every interval it makes six REST requests for the pull request, its reviews, its two kinds of comments, and the check runs and statuses on the head commit. Each carries the ETag from the last answer. When nothing changed GitHub answers 304, which does not count against your rate limit, so a quiet pull request costs nothing to watch.

When less than a tenth of your hourly quota is left it slows to one sweep every two minutes. When GitHub is unreachable it retries eight times before exiting 3. A sweep that fails halfway reports nothing and is retried whole, so no event is lost or printed twice.

## Limits

- One pull request per process. Watching ten takes ten processes of about 17 MB each.
- An event is seen up to one interval after it happens.
- A check that starts and finishes between two sweeps is reported once, with its final outcome.
- Editing a comment is not an event.
- It keeps watching after the pull request merges or closes. Use `--once` or `--timeout` to stop.

## Develop

```bash
make test    # gofmt, go vet, go test -race
make build
```

Tests run against `internal/ghfake`, an in-memory GitHub. Tagging `v*` builds release binaries for every platform.
