package server

import (
	"errors"
	"fmt"
	"strings"
)

// Scope is what the read token opens: a set of the routes that declare a
// scope in routes_<feature>.go. QUEUE_GOBLIN_READ_TOKEN_SCOPE sets it, from the
// environment only; the web UI never can.
type Scope uint8

const (
	// ScopeMetrics opens /metrics: numbers with minimal labels.
	ScopeMetrics Scope = 1 << iota
	// ScopeSnapshot opens /api/v1/snapshot, with release titles, paths
	// and indexer names.
	ScopeSnapshot
	// ScopeJournal opens /api/v1/journal, with the same kind of text.
	ScopeJournal
)

// DefaultScope is the read token's scope when QUEUE_GOBLIN_READ_TOKEN_SCOPE is
// unset: /metrics only.
const DefaultScope = ScopeMetrics

var scopeWords = []struct {
	word  string
	scope Scope
}{{"metrics", ScopeMetrics}, {"snapshot", ScopeSnapshot}, {"journal", ScopeJournal}}

const allScopes = ScopeMetrics | ScopeSnapshot | ScopeJournal

// ParseScope reads QUEUE_GOBLIN_READ_TOKEN_SCOPE: a comma list of metrics,
// snapshot and journal, in any order and case. Unset or blank is the
// default. An unknown word, an empty item or a word named twice is refused,
// and so is a list without metrics: the setting only ever widens the token
// from /metrics, it never moves it. An error about an item names only its
// position, never its text (input boundary B54), in case a token was pasted
// into the wrong variable.
func ParseScope(raw string) (Scope, error) {
	if strings.TrimSpace(raw) == "" {
		return DefaultScope, nil
	}
	var sc Scope
	for i, item := range strings.Split(raw, ",") {
		word := strings.ToLower(strings.TrimSpace(item))
		if word == "" {
			return 0, fmt.Errorf("QUEUE_GOBLIN_READ_TOKEN_SCOPE: item %d is empty; write it like metrics,snapshot", i+1)
		}
		var bit Scope
		for _, w := range scopeWords {
			if w.word == word {
				bit = w.scope
			}
		}
		switch {
		case bit == 0:
			return 0, fmt.Errorf("QUEUE_GOBLIN_READ_TOKEN_SCOPE: item %d is not metrics, snapshot or journal", i+1)
		case sc&bit != 0:
			return 0, fmt.Errorf("QUEUE_GOBLIN_READ_TOKEN_SCOPE: item %d repeats an earlier item", i+1)
		}
		sc |= bit
	}
	if sc&ScopeMetrics == 0 {
		return 0, errors.New("QUEUE_GOBLIN_READ_TOKEN_SCOPE must include metrics, for example metrics,snapshot: the read token always opens /metrics")
	}
	return sc, nil
}

// String is the scope as QUEUE_GOBLIN_READ_TOKEN_SCOPE writes it, in a fixed
// order: "metrics,snapshot".
func (sc Scope) String() string {
	var words []string
	for _, w := range scopeWords {
		if sc&w.scope != 0 {
			words = append(words, w.word)
		}
	}
	return strings.Join(words, ",")
}

// valid reports a scope ParseScope could have returned.
func (sc Scope) valid() bool {
	return sc&ScopeMetrics != 0 && sc&^allScopes == 0
}

// scopeRefused answers a valid read token on a route its scope does not
// open.
const scopeRefused = "This read token does not open this. QUEUE_GOBLIN_READ_TOKEN_SCOPE can widen it."
