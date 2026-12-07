// Package github is a small REST client that makes every read conditional.
//
// GitHub answers 304 Not Modified to a request carrying the ETag of the last
// response, and a 304 does not count against the caller's rate limit. Polling
// an unchanged pull request therefore costs no quota.
package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	ErrUnauthorized = errors.New("GitHub rejected the token")
	ErrNotFound     = errors.New("not found on GitHub, or the token cannot see it")
)

// RateLimitError means GitHub refused the request until Reset.
type RateLimitError struct {
	Reset time.Time
}

func (e *RateLimitError) Error() string {
	return "GitHub rate limit reached until " + e.Reset.Format(time.RFC3339)
}

// Rate is the caller's quota as GitHub last reported it.
type Rate struct {
	Limit     int
	Remaining int
	Reset     time.Time
}

type cached struct {
	etag string
	body []byte
	next string
}

type Client struct {
	HTTP    *http.Client
	BaseURL string
	Token   string

	cache      map[string]cached
	rate       Rate
	serverTime time.Time
}

func New(baseURL, token string) *Client {
	return &Client{
		HTTP:    &http.Client{Timeout: 30 * time.Second},
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   token,
		cache:   map[string]cached{},
	}
}

func (c *Client) Rate() Rate { return c.rate }

// ServerTime is GitHub's clock as of the last response, so callers can compare
// against GitHub's timestamps without trusting the local clock.
func (c *Client) ServerTime() time.Time { return c.serverTime }

// Forget drops cached responses whose URL contains substr.
func (c *Client) Forget(substr string) {
	for url := range c.cache {
		if strings.Contains(url, substr) {
			delete(c.cache, url)
		}
	}
}

// Get reads one resource.
func (c *Client) Get(ctx context.Context, path string) ([]byte, error) {
	body, _, err := c.get(ctx, c.BaseURL+path)
	return body, err
}

// GetPages reads a list resource and every page after it.
func (c *Client) GetPages(ctx context.Context, path string) ([][]byte, error) {
	var pages [][]byte
	url := c.BaseURL + path
	for url != "" {
		body, next, err := c.get(ctx, url)
		if err != nil {
			return nil, err
		}
		pages = append(pages, body)
		url = next
	}
	return pages, nil
}

func (c *Client) get(ctx context.Context, url string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "gh-watch")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	prev, hit := c.cache[url]
	if hit && prev.etag != "" {
		req.Header.Set("If-None-Match", prev.etag)
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	c.observe(resp.Header)

	switch {
	case resp.StatusCode == http.StatusNotModified && hit:
		return prev.body, prev.next, nil
	case resp.StatusCode == http.StatusOK:
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, "", err
		}
		entry := cached{etag: resp.Header.Get("ETag"), body: body, next: nextLink(resp.Header.Get("Link"))}
		c.cache[url] = entry
		return body, entry.next, nil
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, "", ErrUnauthorized
	case resp.StatusCode == http.StatusNotFound:
		return nil, "", ErrNotFound
	case isRateLimited(resp):
		return nil, "", &RateLimitError{Reset: resetTime(resp.Header)}
	default:
		return nil, "", fmt.Errorf("GitHub answered %s for %s", resp.Status, req.URL.Path)
	}
}

func (c *Client) observe(h http.Header) {
	if t, err := http.ParseTime(h.Get("Date")); err == nil {
		c.serverTime = t
	}
	limit, errL := strconv.Atoi(h.Get("X-RateLimit-Limit"))
	remaining, errR := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	reset, errT := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64)
	if errL != nil || errR != nil || errT != nil {
		return
	}
	c.rate = Rate{Limit: limit, Remaining: remaining, Reset: time.Unix(reset, 0)}
}

func isRateLimited(resp *http.Response) bool {
	if resp.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if resp.StatusCode != http.StatusForbidden {
		return false
	}
	return resp.Header.Get("Retry-After") != "" || resp.Header.Get("X-RateLimit-Remaining") == "0"
}

func resetTime(h http.Header) time.Time {
	if secs, err := strconv.Atoi(h.Get("Retry-After")); err == nil {
		return time.Now().Add(time.Duration(secs) * time.Second)
	}
	if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		return time.Unix(reset, 0)
	}
	return time.Now().Add(time.Minute)
}

var nextRE = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

func nextLink(header string) string {
	if m := nextRE.FindStringSubmatch(header); m != nil {
		return m[1]
	}
	return ""
}
