// Package ghfake is an in-memory stand-in for the parts of GitHub's REST API
// that gh-watch reads. It honors ETags the way GitHub does so tests can check
// that an unchanged pull request is read with conditional requests only.
package ghfake

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

type M = map[string]any

type Server struct {
	*httptest.Server

	mu             sync.Mutex
	Login          string
	Pull           M
	Reviews        []M
	IssueComments  []M
	ReviewComments []M
	CheckRuns      map[string][]M
	Statuses       map[string][]M
	Commits        map[string]M
	// FailPaths makes any request whose path contains a key fail that many times.
	FailPaths map[string]int
	// Status, when set, is returned for every request.
	Status int

	Requests    int
	NotModified int
}

// New serves pull request 7 of acme/widgets, opened by priya-dev at head "sha1".
func New() *Server {
	s := &Server{
		Login: "priya-dev",
		Pull: M{
			"state": "open", "merged": false,
			"created_at": Stamp(-24 * time.Hour), "updated_at": Stamp(-time.Hour),
			"user":                M{"login": "priya-dev"},
			"head":                M{"sha": "sha1"},
			"requested_reviewers": []M{},
		},
		CheckRuns: map[string][]M{},
		Statuses:  map[string][]M{},
		Commits:   map[string]M{},
		FailPaths: map[string]int{},
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

const PullURL = "https://github.com/acme/widgets/pull/7"

// Stamp formats now+offset the way GitHub formats times.
func Stamp(offset time.Duration) string {
	return time.Now().Add(offset).UTC().Format(time.RFC3339)
}

// Edit changes the server's data under its lock.
func (s *Server) Edit(fn func(s *Server)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}

func (s *Server) Counts() (requests, notModified int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Requests, s.NotModified
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Requests++

	if s.Status != 0 {
		http.Error(w, "forced", s.Status)
		return
	}
	for fragment, left := range s.FailPaths {
		if left > 0 && strings.Contains(r.URL.Path, fragment) {
			s.FailPaths[fragment] = left - 1
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
	}

	const repo = "/repos/acme/widgets"
	path := r.URL.Path
	var payload any
	switch {
	case path == "/user":
		payload = M{"login": s.Login}
	case path == repo+"/pulls/7":
		payload = s.Pull
	case path == repo+"/pulls/7/reviews":
		payload = orEmpty(s.Reviews)
	case path == repo+"/issues/7/comments":
		payload = updatedSince(s.IssueComments, r.URL.Query().Get("since"))
	case path == repo+"/pulls/7/comments":
		payload = updatedSince(s.ReviewComments, r.URL.Query().Get("since"))
	case strings.HasPrefix(path, repo+"/commits/"):
		rest := strings.TrimPrefix(path, repo+"/commits/")
		sha, tail, _ := strings.Cut(rest, "/")
		switch tail {
		case "check-runs":
			payload = M{"check_runs": orEmpty(s.CheckRuns[sha])}
		case "status":
			payload = M{"statuses": orEmpty(s.Statuses[sha])}
		case "":
			payload = s.Commits[sha]
		}
	}
	if payload == nil {
		http.NotFound(w, r)
		return
	}

	body, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sum := sha1.Sum(body)
	etag := fmt.Sprintf(`"%s"`, hex.EncodeToString(sum[:]))
	w.Header().Set("ETag", etag)
	w.Header().Set("X-RateLimit-Limit", "5000")
	w.Header().Set("X-RateLimit-Remaining", "4990")
	w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(time.Hour).Unix()))
	if r.Header.Get("If-None-Match") == etag {
		s.NotModified++
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

func orEmpty(items []M) []M {
	if items == nil {
		return []M{}
	}
	return items
}

func updatedSince(items []M, since string) []M {
	out := []M{}
	cutoff, err := time.Parse(time.RFC3339, since)
	for _, item := range items {
		stamp, _ := item["updated_at"].(string)
		if stamp == "" {
			stamp, _ = item["created_at"].(string)
		}
		at, perr := time.Parse(time.RFC3339, stamp)
		if err == nil && perr == nil && at.Before(cutoff) {
			continue
		}
		out = append(out, item)
	}
	return out
}
