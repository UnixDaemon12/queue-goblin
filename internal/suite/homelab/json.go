package homelab

import (
	"unicode/utf8"
)

// Refusal is a document refusal code ("Encoding rules"): the closed list
// of reasons to drop a whole document. Its text is the code alone; it
// never holds input bytes.
type Refusal string

// The document refusals.
const (
	RefuseNotUTF8         Refusal = "not-utf8"
	RefuseNotJSON         Refusal = "not-json"
	RefuseDuplicateMember Refusal = "duplicate-member"
	RefuseBadString       Refusal = "bad-string"
	RefuseBadNumber       Refusal = "bad-number"
	RefuseTooLarge        Refusal = "too-large"
	RefuseTooDeep         Refusal = "too-deep"
	RefuseTooMany         Refusal = "too-many"
	RefuseContractMajor   Refusal = "contract-major"
	RefuseBadHeader       Refusal = "bad-header"
	RefuseViewVersion     Refusal = "view-version"
)

// Error gives the code.
func (r Refusal) Error() string { return string(r) }

// MaxInt is the largest integer any member holds, 2^53-1.
const MaxInt = 1<<53 - 1

// MaxDepth is the documents' nesting cap.
const MaxDepth = 8

// Kind is a JSON value's type.
type Kind uint8

// The JSON types.
const (
	Null Kind = iota
	Bool
	Number
	String
	Array
	Object
)

// Value is one strictly parsed JSON value. Numbers are integers from 0 to
// MaxInt; every other number refuses the document.
type Value struct {
	K Kind
	B bool
	N uint64
	S string
	A []Value
	O []Member
}

// Member is one object member, in document order. Names are unescaped and
// unique within their object.
type Member struct {
	Name string
	V    Value
}

// Get gives the member named name, or a Null value and false.
func (v Value) Get(name string) (Value, bool) {
	for _, m := range v.O {
		if m.Name == name {
			return m.V, true
		}
	}
	return Value{}, false
}

// Present reports whether the member exists and is not null ("absent
// equals null").
func (v Value) Present(name string) (Value, bool) {
	m, ok := v.Get(name)
	if !ok || m.K == Null {
		return Value{}, false
	}
	return m, true
}

// Parse reads one strict JSON document: valid UTF-8 first, then one
// top-level object with only JSON's four white-space bytes around and
// between tokens, every fault found in document order. maxDepth bounds the
// nesting (MaxDepth for documents; vector files may go deeper).
func Parse(b []byte, maxDepth int) (Value, error) {
	if !utf8.Valid(b) {
		return Value{}, RefuseNotUTF8
	}
	p := parser{b: b, max: maxDepth}
	p.ws()
	if p.i >= len(p.b) || p.b[p.i] != '{' {
		return Value{}, RefuseNotJSON
	}
	v, err := p.value(0)
	if err != nil {
		return Value{}, err
	}
	p.ws()
	if p.i != len(p.b) {
		return Value{}, RefuseNotJSON
	}
	return v, nil
}

type parser struct {
	b   []byte
	i   int
	max int
}

func (p *parser) ws() {
	for p.i < len(p.b) {
		switch p.b[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

// value reads the value at p.i; depth is the number of containers
// already open around it.
func (p *parser) value(depth int) (Value, error) {
	if p.i >= len(p.b) {
		return Value{}, RefuseNotJSON
	}
	switch c := p.b[p.i]; {
	case c == '{':
		if depth+1 > p.max {
			return Value{}, RefuseTooDeep
		}
		return p.object(depth + 1)
	case c == '[':
		if depth+1 > p.max {
			return Value{}, RefuseTooDeep
		}
		return p.array(depth + 1)
	case c == '"':
		s, err := p.str()
		return Value{K: String, S: s}, err
	case c == '-' || (c >= '0' && c <= '9'):
		n, err := p.number()
		return Value{K: Number, N: n}, err
	case c == 't':
		return Value{K: Bool, B: true}, p.lit("true")
	case c == 'f':
		return Value{K: Bool}, p.lit("false")
	case c == 'n':
		return Value{}, p.lit("null")
	}
	return Value{}, RefuseNotJSON
}

func (p *parser) lit(w string) error {
	if len(p.b)-p.i < len(w) || string(p.b[p.i:p.i+len(w)]) != w {
		return RefuseNotJSON
	}
	p.i += len(w)
	return nil
}

// smallObject is the member count past which object switches its
// duplicate check from a scan to a set.
const smallObject = 16

func (p *parser) object(depth int) (Value, error) {
	p.i++ // {
	v := Value{K: Object, O: []Member{}}
	// Small objects check for a repeated name with a scan; past
	// smallObject members a set keeps the check linear, so a wide object
	// cannot cost quadratic CPU.
	var seen map[string]bool
	p.ws()
	if p.i < len(p.b) && p.b[p.i] == '}' {
		p.i++
		return v, nil
	}
	for {
		p.ws()
		if p.i >= len(p.b) || p.b[p.i] != '"' {
			return Value{}, RefuseNotJSON
		}
		name, err := p.str()
		if err != nil {
			return Value{}, err
		}
		if seen != nil {
			if seen[name] {
				return Value{}, RefuseDuplicateMember
			}
		} else {
			for _, m := range v.O {
				if m.Name == name {
					return Value{}, RefuseDuplicateMember
				}
			}
		}
		p.ws()
		if p.i >= len(p.b) || p.b[p.i] != ':' {
			return Value{}, RefuseNotJSON
		}
		p.i++
		p.ws()
		m, err := p.value(depth)
		if err != nil {
			return Value{}, err
		}
		v.O = append(v.O, Member{Name: name, V: m})
		if seen != nil {
			seen[name] = true
		} else if len(v.O) == smallObject {
			seen = make(map[string]bool, 2*smallObject)
			for _, om := range v.O {
				seen[om.Name] = true
			}
		}
		p.ws()
		if p.i >= len(p.b) {
			return Value{}, RefuseNotJSON
		}
		switch p.b[p.i] {
		case ',':
			p.i++
		case '}':
			p.i++
			return v, nil
		default:
			return Value{}, RefuseNotJSON
		}
	}
}

func (p *parser) array(depth int) (Value, error) {
	p.i++ // [
	v := Value{K: Array, A: []Value{}}
	p.ws()
	if p.i < len(p.b) && p.b[p.i] == ']' {
		p.i++
		return v, nil
	}
	for {
		p.ws()
		e, err := p.value(depth)
		if err != nil {
			return Value{}, err
		}
		v.A = append(v.A, e)
		p.ws()
		if p.i >= len(p.b) {
			return Value{}, RefuseNotJSON
		}
		switch p.b[p.i] {
		case ',':
			p.i++
		case ']':
			p.i++
			return v, nil
		default:
			return Value{}, RefuseNotJSON
		}
	}
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// number reads the longest prefix JSON's number grammar can still extend.
// A prefix that is not a whole number is not-json; a whole number with a
// sign, fraction or exponent, or above MaxInt, is bad-number; whatever
// follows is the next token.
func (p *parser) number() (uint64, error) {
	b, i := p.b, p.i
	neg := false
	if b[i] == '-' {
		neg = true
		i++
	}
	if i >= len(b) || !isDigit(b[i]) {
		return 0, RefuseNotJSON
	}
	start := i
	if b[i] == '0' {
		i++
	} else {
		for i < len(b) && isDigit(b[i]) {
			i++
		}
	}
	intEnd := i
	frac, exp := false, false
	if i < len(b) && b[i] == '.' {
		i++
		if i >= len(b) || !isDigit(b[i]) {
			return 0, RefuseNotJSON
		}
		for i < len(b) && isDigit(b[i]) {
			i++
		}
		frac = true
	}
	if i < len(b) && (b[i] == 'e' || b[i] == 'E') {
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= len(b) || !isDigit(b[i]) {
			return 0, RefuseNotJSON
		}
		for i < len(b) && isDigit(b[i]) {
			i++
		}
		exp = true
	}
	p.i = i
	if neg || frac || exp {
		return 0, RefuseBadNumber
	}
	var n uint64
	for _, c := range b[start:intEnd] {
		n = n*10 + uint64(c-'0')
		if n > MaxInt {
			return 0, RefuseBadNumber
		}
	}
	return n, nil
}

// str reads one string token. The whole token is checked first (a
// malformed escape, a raw control byte or no closing quote is not-json);
// then its contents (U+FFFD, or a surrogate escape that is not part of a
// high-low pair, is bad-string).
func (p *parser) str() (string, error) {
	b := p.b
	i := p.i + 1
	simple := true
	for {
		if i >= len(b) {
			return "", RefuseNotJSON
		}
		c := b[i]
		if c == '"' {
			break
		}
		if c < 0x20 {
			return "", RefuseNotJSON
		}
		if c == '\\' {
			simple = false
			if i+1 >= len(b) {
				return "", RefuseNotJSON
			}
			switch b[i+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i += 2
			case 'u':
				if i+6 > len(b) {
					return "", RefuseNotJSON
				}
				for _, h := range b[i+2 : i+6] {
					if hexVal(h) < 0 {
						return "", RefuseNotJSON
					}
				}
				i += 6
			default:
				return "", RefuseNotJSON
			}
			continue
		}
		i++
	}
	raw := b[p.i+1 : i]
	p.i = i + 1
	if simple {
		s := string(raw)
		if containsFFFD(s) {
			return "", RefuseBadString
		}
		return s, nil
	}
	out := make([]byte, 0, len(raw))
	for j := 0; j < len(raw); {
		c := raw[j]
		if c != '\\' {
			out = append(out, c)
			j++
			continue
		}
		e := raw[j+1]
		j += 2
		switch e {
		case '"', '\\', '/':
			out = append(out, e)
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			r := hex4(raw[j : j+4])
			j += 4
			switch {
			case r >= 0xD800 && r <= 0xDBFF:
				if j+6 <= len(raw) && raw[j] == '\\' && raw[j+1] == 'u' {
					lo := hex4(raw[j+2 : j+6])
					if lo >= 0xDC00 && lo <= 0xDFFF {
						j += 6
						out = utf8.AppendRune(out, 0x10000+(r-0xD800)<<10+(lo-0xDC00))
						continue
					}
				}
				return "", RefuseBadString
			case r >= 0xDC00 && r <= 0xDFFF:
				return "", RefuseBadString
			}
			out = utf8.AppendRune(out, r)
		}
	}
	s := string(out)
	if containsFFFD(s) {
		return "", RefuseBadString
	}
	return s, nil
}

func containsFFFD(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		if s[i] == 0xEF && s[i+1] == 0xBF && s[i+2] == 0xBD {
			return true
		}
	}
	return false
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func hex4(b []byte) rune {
	var r rune
	for _, c := range b {
		r = r<<4 | rune(hexVal(c))
	}
	return r
}
