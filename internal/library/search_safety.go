package library

// SearchSafety is the private S13 decision for one app in one completed
// look. It carries no health messages, names, URLs or credentials. Its zero
// value is unknown, never permission to search. Snapshot owners must retain
// it under a json:"-" field; these tags also prevent accidental direct JSON
// serialization from exposing the internal decision.
type SearchSafety struct {
	Known   bool `json:"-"`
	Blocked bool `json:"-"`
	Warning bool `json:"-"`
}

// CanSearch fails closed until this look contains enough evidence.
func (s SearchSafety) CanSearch() bool { return s.Known && !s.Blocked }
