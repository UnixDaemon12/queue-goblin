package action

import (
	"crypto/subtle"
	"fmt"
	"io"
	"log/slog"
)

// hiddenText is how a Secret prints.
const hiddenText = "[hidden]"

// Secret is a value Queue Goblin compares but never shows, stores or logs: a
// run's ticket, a session's digest, a fact that may hold a download id or
// an output path (S9, S24). Every fmt verb prints "[hidden]" where fmt can
// call Format: alone, or inside a struct, a slice, a map or a pointer
// through exported fields, so log/slog's text handler does too. Through an
// unexported field fmt cannot call Format and prints the fields instead;
// the value sits behind a pointer, which fmt prints only as an address.
// encoding/json sees no exported field. Only Value gives the value. The
// zero Secret holds "". A Secret cannot be compared with ==: compare Value,
// or use Equal, which takes constant time.
type Secret struct {
	v *string
	_ [0]func() // not comparable: == would compare the pointers
}

// Hide makes a Secret of s.
func Hide(s string) Secret { return Secret{v: &s} }

// Value is the value itself, for a comparison or a lookup; never for text.
func (s Secret) Value() string {
	if s.v == nil {
		return ""
	}
	return *s.v
}

// Equal reports whether s holds v, in time that does not depend on where
// they differ.
func (s Secret) Equal(v string) bool {
	return subtle.ConstantTimeCompare([]byte(s.Value()), []byte(v)) == 1
}

// String prints the placeholder.
func (Secret) String() string { return hiddenText }

// GoString prints the placeholder for %#v.
func (Secret) GoString() string { return hiddenText }

// Format prints the placeholder for every verb.
func (Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, hiddenText) }

// LogValue prints the placeholder in log/slog.
func (Secret) LogValue() slog.Value { return slog.StringValue(hiddenText) }
