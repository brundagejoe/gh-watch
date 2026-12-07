// Package filter decides which records a watch prints.
package filter

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/brundagejoe/gh-watch/internal/record"
)

type Cond struct {
	Field string
	Value string
}

type Filter struct {
	On    []string
	Where []Cond
}

var fields = map[string]func(record.Record) []string{
	"id":        func(r record.Record) []string { return []string{r.ID} },
	"type":      func(r record.Record) []string { return []string{r.Type} },
	"repo":      func(r record.Record) []string { return []string{r.Repo} },
	"pr":        func(r record.Record) []string { return []string{strconv.Itoa(r.PR)} },
	"url":       func(r record.Record) []string { return []string{r.URL} },
	"link":      func(r record.Record) []string { return []string{r.Link} },
	"actor":     func(r record.Record) []string { return []string{r.Actor} },
	"author":    func(r record.Record) []string { return []string{r.Author} },
	"reviewers": func(r record.Record) []string { return r.Reviewers },
	"mentions":  func(r record.Record) []string { return r.Mentions },
	"name":      func(r record.Record) []string { return []string{r.Name} },
	"outcome":   func(r record.Record) []string { return []string{r.Outcome} },
	"sha":       func(r record.Record) []string { return []string{r.SHA} },
}

// Parse builds a filter from the --on value and the repeated --where values.
func Parse(on string, where []string) (Filter, error) {
	var f Filter
	for _, t := range strings.Split(on, ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if kind, outcome, narrowed := strings.Cut(t, ":"); narrowed && (outcome == "" || !knownType(kind)) {
			return f, fmt.Errorf("--on wants TYPE or TYPE:OUTCOME, got %q", t)
		} else if !narrowed && !knownType(t) {
			return f, fmt.Errorf("unknown event type %q (known: %s)", t, strings.Join(record.Types, ", "))
		}
		f.On = append(f.On, t)
	}
	for _, w := range where {
		field, value, ok := strings.Cut(w, "=")
		if !ok || field == "" || value == "" {
			return f, fmt.Errorf("--where wants KEY=VALUE, got %q", w)
		}
		if _, known := fields[field]; !known {
			return f, fmt.Errorf("unknown field %q in --where", field)
		}
		f.Where = append(f.Where, Cond{Field: field, Value: value})
	}
	return f, nil
}

func knownType(pattern string) bool {
	for _, t := range record.Types {
		if typeMatches(pattern, t) {
			return true
		}
	}
	return false
}

func typeMatches(pattern, t string) bool {
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(t, prefix)
	}
	return pattern == t
}

// Lookup returns the value of the first condition on field.
func (f Filter) Lookup(field string) (string, bool) {
	for _, c := range f.Where {
		if c.Field == field {
			return c.Value, true
		}
	}
	return "", false
}

// Set replaces the value of every condition on field.
func (f Filter) Set(field, value string) {
	for i := range f.Where {
		if f.Where[i].Field == field {
			f.Where[i].Value = value
		}
	}
}

// ResolveMe swaps the value "me" for the signed-in GitHub login.
func (f Filter) ResolveMe(login string) {
	for i := range f.Where {
		if f.Where[i].Value == "me" {
			f.Where[i].Value = login
		}
	}
}

// Match reports whether r passes every condition. A condition on a list field
// passes when the list contains the value.
func (f Filter) Match(r record.Record) bool {
	if len(f.On) > 0 {
		hit := false
		for _, p := range f.On {
			kind, outcome, narrowed := strings.Cut(p, ":")
			if typeMatches(kind, r.Type) && (!narrowed || strings.EqualFold(outcome, r.Outcome)) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	for _, c := range f.Where {
		if !contains(fields[c.Field](r), c.Value) {
			return false
		}
	}
	return true
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if strings.EqualFold(v, want) {
			return true
		}
	}
	return false
}
