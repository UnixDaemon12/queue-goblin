package server

import (
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"strings"
)

// The Paired tools page and the Allow screen (suite.go; s1-wiring): their
// template funcs.

func init() {
	registerView("paired and pairing", func(*Server) template.FuncMap {
		return template.FuncMap{
			"join":     func(xs []string) string { return strings.Join(xs, ", ") },
			"pairForm": newPairForm,
			"groups":   codeGroups,
			"pwFormOf": newPwForm,
		}
	})
}

// pairFormView is one pairing's password form on Paired tools.
type pairFormView struct {
	P                       page // its CSRF token goes in the form
	Action, Pair, ID, Label string
	Danger, Wrong           bool
}

// newPairForm is the form at action for the pairing c on page p.
func newPairForm(p page, c pairCell, action, label string, danger bool) pairFormView {
	v := pairFormView{P: p, Action: action, Pair: c.PairID, Label: label, Danger: danger,
		ID: strings.ToLower(label) + "-" + c.Short}
	if d, ok := p.Data.(pairedView); ok && d.Wrong == pairMark+c.PairID {
		v.Wrong = true
	}
	return v
}

// codeGroups splits the pairing code into groups of four for display;
// the groups are spans, so a copy of the readonly field gives the bare
// code (pairing spec 1).
func codeGroups(code string) []string {
	var out []string
	for len(code) > 4 {
		out = append(out, code[:4])
		code = code[4:]
	}
	if code != "" {
		out = append(out, code)
	}
	return out
}

// pwFormView is a password field, or a form with one, on the Allow
// screen. Mark names it for a wrong password: "open", "close", a
// request's ID (Allow) or "deny:" and its ID; Anchor is Mark as an HTML
// id.
type pwFormView struct {
	P                                page // its CSRF token goes in the form
	Action, Anchor, ID, Label, Class string
	Wrong                            bool
}

func newPwForm(p page, action, mark, id, label, class string) pwFormView {
	v := pwFormView{P: p, Action: action, Anchor: strings.ReplaceAll(mark, ":", "-"), ID: id, Label: label, Class: class}
	if d, ok := p.Data.(pairingView); ok && d.Wrong == mark && d.WrongWhat == "password" {
		v.Wrong = true
	}
	return v
}

// The pairing views print only their names: pairingView holds the code
// (a hidden.Text), pendingCell this tool's three words, and the form views
// a page with its CSRF token.

// String gives "server.pairingView".
func (pairingView) String() string { return "server.pairingView" }

// GoString gives the same as String.
func (v pairingView) GoString() string { return v.String() }

// Format gives the same as String for every verb and flag.
func (v pairingView) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, v.String()) }

// LogValue gives the same as String in log/slog.
func (v pairingView) LogValue() slog.Value { return slog.StringValue(v.String()) }

// String gives "server.pendingCell": a request's cell holds this tool's
// three words.
func (pendingCell) String() string { return "server.pendingCell" }

// GoString gives the same as String.
func (c pendingCell) GoString() string { return c.String() }

// Format gives the same as String for every verb and flag.
func (c pendingCell) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue gives the same as String in log/slog.
func (c pendingCell) LogValue() slog.Value { return slog.StringValue(c.String()) }

// String gives "server.pairFormView".
func (pairFormView) String() string { return "server.pairFormView" }

// GoString gives the same as String.
func (v pairFormView) GoString() string { return v.String() }

// Format gives the same as String for every verb and flag.
func (v pairFormView) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, v.String()) }

// LogValue gives the same as String in log/slog.
func (v pairFormView) LogValue() slog.Value { return slog.StringValue(v.String()) }

// String gives "server.pwFormView".
func (pwFormView) String() string { return "server.pwFormView" }

// GoString gives the same as String.
func (v pwFormView) GoString() string { return v.String() }

// Format gives the same as String for every verb and flag.
func (v pwFormView) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, v.String()) }

// LogValue gives the same as String in log/slog.
func (v pwFormView) LogValue() slog.Value { return slog.StringValue(v.String()) }
