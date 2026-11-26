package homelab

import (
	"sort"
	"unicode"
	"unicode/utf8"
)

// UnicodeVersion is the Unicode version Clean's tables follow; the vector
// set pins 17.0.0, and Go's unicode package supplies the tables.
const UnicodeVersion = "17.0.0"

// CleanFlag is one of Clean's flags.
type CleanFlag string

// Clean's flags.
const (
	FlagInvalid     CleanFlag = "invalid"
	FlagTruncated   CleanFlag = "truncated"
	FlagNonASCII    CleanFlag = "non-ascii"
	FlagMixedScript CleanFlag = "mixed-script"
)

// alwaysRemoved are removed whatever a table says.
var alwaysRemoved = []struct{ lo, hi rune }{
	{0x00AD, 0x00AD}, {0x034F, 0x034F}, {0x061C, 0x061C}, {0x115F, 0x1160},
	{0x17B4, 0x17B5}, {0x180E, 0x180E}, {0x200B, 0x200F}, {0x202A, 0x202E},
	{0x2060, 0x2064}, {0x2066, 0x2069}, {0x3164, 0x3164}, {0xFE00, 0xFE0F},
	{0xFEFF, 0xFEFF}, {0xFFA0, 0xFFA0}, {0xFFFD, 0xFFFD}, {0xE0000, 0xE007F},
	{0xE0100, 0xE01EF},
}

func removed(r rune) bool {
	if r == '\t' {
		return false
	}
	if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs, unicode.Zl, unicode.Zp) {
		return true
	}
	if (r >= 0xFDD0 && r <= 0xFDEF) || r&0xFFFE == 0xFFFE {
		return true
	}
	for _, x := range alwaysRemoved {
		if r >= x.lo && r <= x.hi {
			return true
		}
	}
	return false
}

func isMark(r rune) bool { return unicode.In(r, unicode.Mn, unicode.Mc, unicode.Me) }

// Clean is the contract's Clean on an attribute value: it only removes,
// collapses white space and cuts, and every result is a fixed point.
// Invalid UTF-8 gives "" and FlagInvalid. Flags come sorted.
func Clean(s string) (string, []CleanFlag) {
	if !utf8.ValidString(s) {
		return "", []CleanFlag{FlagInvalid}
	}
	// 1 and 2: remove, then keep at most two marks after each base, a
	// space or the start.
	rs := make([]rune, 0, len(s))
	marks := 0
	for _, r := range s {
		if removed(r) {
			continue
		}
		if isMark(r) {
			if marks >= 2 {
				continue
			}
			marks++
		} else {
			marks = 0
		}
		rs = append(rs, r)
	}
	// 3: Zs and tab to space, collapse runs, trim both ends.
	out := rs[:0]
	for _, r := range rs {
		if r == '\t' || unicode.Is(unicode.Zs, r) {
			r = ' '
			if len(out) > 0 && out[len(out)-1] == ' ' {
				continue
			}
		}
		out = append(out, r)
	}
	out = trimSpaces(out)
	// 4: cut to 128 runes and 512 bytes, before a base rune.
	var flags []CleanFlag
	n, size := 0, 0
	for n < len(out) {
		w := utf8.RuneLen(out[n])
		if n+1 > MaxValueRune || size+w > MaxValueByte {
			break
		}
		size += w
		n++
	}
	if n < len(out) {
		for n > 0 && isMark(out[n]) {
			n-- // never between a base and its marks: back up before the base
		}
		out = trimRight(out[:n])
		flags = append(flags, FlagTruncated)
	}
	// 5: flags.
	nonASCII := false
	script := ""
	mixed := false
	for _, r := range out {
		if r > 0x7F {
			nonASCII = true
		}
		if !mixed && unicode.IsLetter(r) {
			sc := scriptOf(r, script)
			if sc != "" {
				if script == "" {
					script = sc
				} else if sc != script {
					mixed = true
				}
			}
		}
	}
	if nonASCII {
		flags = append(flags, FlagNonASCII)
	}
	if mixed {
		flags = append(flags, FlagMixedScript)
	}
	sort.Slice(flags, func(i, j int) bool { return flags[i] < flags[j] })
	return string(out), flags
}

func trimSpaces(rs []rune) []rune {
	i := 0
	for i < len(rs) && rs[i] == ' ' {
		i++
	}
	return trimRight(rs[i:])
}

func trimRight(rs []rune) []rune {
	for len(rs) > 0 && rs[len(rs)-1] == ' ' {
		rs = rs[:len(rs)-1]
	}
	return rs
}

// scriptOf gives a letter's Unicode Script (not Script_Extensions), or ""
// for Common and Inherited, which never count. It settles a letter of the
// script already found, and Common or Inherited letters, before scanning
// every script table, so a value costs about the same whatever its script.
func scriptOf(r rune, found string) string {
	if r < 0x80 {
		return "Latin" // an ASCII letter
	}
	if unicode.In(r, unicode.Common, unicode.Inherited) {
		return ""
	}
	if found != "" {
		if t, ok := unicode.Scripts[found]; ok && unicode.Is(t, r) {
			return found
		}
	}
	for name, t := range unicode.Scripts {
		if name == "Common" || name == "Inherited" {
			continue
		}
		if unicode.Is(t, r) {
			return name
		}
	}
	return "Unknown"
}
