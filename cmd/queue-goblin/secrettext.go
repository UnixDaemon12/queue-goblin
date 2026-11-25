package main

import (
	"fmt"
	"io"
	"log/slog"
)

// secretText is a secret's value held so that it never prints: behind a
// pointer to text, which fmt prints as an address even where it prints the
// fields instead of calling Format (%w with a format that is not a
// constant, an unexported field); it prints "[hidden]" for every fmt verb
// and in log/slog. The zero secretText holds "".
type secretText struct{ p *string }

// hideText holds s as a secretText.
func hideText(s string) secretText { return secretText{&s} }

// text is the value itself, for a comparison or a use; never for a log.
func (t secretText) text() string {
	if t.p == nil {
		return ""
	}
	return *t.p
}

// String gives "[hidden]".
func (secretText) String() string { return "[hidden]" }

// GoString gives the same as String.
func (t secretText) GoString() string { return t.String() }

// Format gives the same as String for every verb and flag.
func (t secretText) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, t.String()) }

// LogValue gives the same as String in log/slog.
func (t secretText) LogValue() slog.Value { return slog.StringValue(t.String()) }

// String gives "keyRoles", never the read token.
func (keyRoles) String() string { return "keyRoles" }

// GoString gives the same as String.
func (r keyRoles) GoString() string { return r.String() }

// Format gives the same as String for every verb and flag.
func (r keyRoles) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, r.String()) }

// LogValue gives the same as String in log/slog.
func (r keyRoles) LogValue() slog.Value { return slog.StringValue(r.String()) }

// String gives "loadedSecret", never the value.
func (loadedSecret) String() string { return "loadedSecret" }

// GoString gives the same as String.
func (s loadedSecret) GoString() string { return s.String() }

// Format gives the same as String for every verb and flag.
func (s loadedSecret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, s.String()) }

// LogValue gives the same as String in log/slog.
func (s loadedSecret) LogValue() slog.Value { return slog.StringValue(s.String()) }
