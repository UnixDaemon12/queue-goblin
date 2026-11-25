package action

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Verb is one QUEUE_GOBLIN_ACTIONS word: a kind of fix-it action. Re-running a
// check (action 4) is read-only and needs no verb.
type Verb string

// The verbs, one per write action.
const (
	// Queue removes and blocklists a stuck download (action 1).
	Queue Verb = "queue"
	// Search starts a search for missing or below-cutoff items (action 2).
	Search Verb = "search"
	// Import asks Sonarr or Radarr to re-check finished downloads (action 3).
	Import Verb = "import"
	// Requests sends a failed Seerr request through again (action 5).
	Requests Verb = "requests"
)

// Verbs lists every verb in the order Queue Goblin prints them. There is no
// "all" word, so a verb added later is never switched on by an old
// setting.
var Verbs = []Verb{Queue, Search, Import, Requests}

// plain is each verb's name on the pages and in the start warning.
var plain = map[Verb]string{
	Queue:    "remove downloads",
	Search:   "search",
	Import:   "retry imports",
	Requests: "retry Seerr requests",
}

// bit is the verb's place in a Set; 0 for a word that is not a verb.
func (v Verb) bit() Set {
	for i, w := range Verbs {
		if w == v {
			return 1 << i
		}
	}
	return 0
}

// Plain is the verb's name in plain words, for example "remove downloads".
func (v Verb) Plain() string { return plain[v] }

// ParseVerb gives the verb for an exact, lower-case word, as Queue Goblin's own
// forms write it.
func ParseVerb(w string) (Verb, bool) {
	if v := Verb(w); v.bit() != 0 {
		return v, true
	}
	return "", false
}

// Set is the verbs QUEUE_GOBLIN_ACTIONS switches on. The zero Set is off.
type Set uint8

// Of makes a Set from verbs; words that are not verbs are left out.
func Of(vs ...Verb) Set {
	var s Set
	for _, v := range vs {
		s |= v.bit()
	}
	return s
}

// Has reports whether v is switched on.
func (s Set) Has(v Verb) bool {
	b := v.bit()
	return b != 0 && s&b != 0
}

// Empty reports whether no verb is on: actions are off.
func (s Set) Empty() bool { return s == 0 }

// List gives the verbs that are on, in the order of Verbs.
func (s Set) List() []Verb {
	var out []Verb
	for _, v := range Verbs {
		if s.Has(v) {
			out = append(out, v)
		}
	}
	return out
}

// String is the set as QUEUE_GOBLIN_ACTIONS writes it, in a fixed order:
// "queue,search".
func (s Set) String() string {
	var words []string
	for _, v := range s.List() {
		words = append(words, string(v))
	}
	return strings.Join(words, ",")
}

// Plain is the set in plain words for the pages, in a fixed order:
// "remove downloads, search".
func (s Set) Plain() string {
	var words []string
	for _, v := range s.List() {
		words = append(words, v.Plain())
	}
	return strings.Join(words, ", ")
}

// ParseSet reads QUEUE_GOBLIN_ACTIONS (S1): a comma list of queue, search,
// import and requests, in any order and case, with blanks around a word
// allowed. Unset or blank is off. An unknown word, an empty item, a word
// named twice or blanks inside a word refuse start: a typo never quietly
// means off, and never quietly means on. An error names the item by its
// position only, never its text (as ParseScope, input boundary B54), in
// case a key was pasted into the wrong variable.
func ParseSet(raw string) (Set, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	var s Set
	for i, item := range strings.Split(raw, ",") {
		word := strings.ToLower(strings.TrimSpace(item))
		if word == "" {
			return 0, fmt.Errorf("QUEUE_GOBLIN_ACTIONS: item %d is empty; write it like queue,search", i+1)
		}
		b := Verb(word).bit()
		switch {
		case b == 0:
			return 0, fmt.Errorf("QUEUE_GOBLIN_ACTIONS: item %d is not one of queue, search, import, requests", i+1)
		case s&b != 0:
			return 0, fmt.Errorf("QUEUE_GOBLIN_ACTIONS: item %d repeats an earlier item", i+1)
		}
		s |= b
	}
	return s, nil
}

// The search budget (S12): a policy value with a documented default the
// admin can change in the environment, within fixed bounds.
const (
	DefaultSearchBudget = 20
	MinSearchBudget     = 1
	MaxSearchBudget     = 60
)

var errBudget = errors.New("QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET must be a whole number from 1 to 60 (searches an hour); unset means 20")

// ParseSearchBudget reads QUEUE_GOBLIN_ACTIONS_SEARCH_BUDGET: unset or blank is
// 20; otherwise a plain decimal from 1 to 60, without sign or leading
// zero. Anything else refuses start, and the error never holds the value.
func ParseSearchBudget(raw string) (int, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return DefaultSearchBudget, nil
	}
	if len(v) > 2 || v[0] == '0' {
		return 0, errBudget
	}
	for _, c := range []byte(v) {
		if c < '0' || c > '9' {
			return 0, errBudget
		}
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < MinSearchBudget || n > MaxSearchBudget {
		return 0, errBudget
	}
	return n, nil
}
