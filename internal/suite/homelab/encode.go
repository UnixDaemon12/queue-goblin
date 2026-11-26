package homelab

import "strconv"

// Encode writes a value as JSON: members in their order, strings with
// only the escapes JSON needs (quote, backslash and control bytes), so
// the output is what Parse reads back. Encode never writes a fraction or
// a sign.
func Encode(v Value) []byte {
	return appendValue(nil, v)
}

func appendValue(b []byte, v Value) []byte {
	switch v.K {
	case Null:
		return append(b, "null"...)
	case Bool:
		if v.B {
			return append(b, "true"...)
		}
		return append(b, "false"...)
	case Number:
		return strconv.AppendUint(b, v.N, 10)
	case String:
		return appendString(b, v.S)
	case Array:
		b = append(b, '[')
		for i, e := range v.A {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendValue(b, e)
		}
		return append(b, ']')
	case Object:
		b = append(b, '{')
		for i, m := range v.O {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendString(b, m.Name)
			b = append(b, ':')
			b = appendValue(b, m.V)
		}
		return append(b, '}')
	}
	return b
}

func appendString(b []byte, s string) []byte {
	const hx = "0123456789abcdef"
	b = append(b, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b = append(b, '\\', c)
		case c == '\n':
			b = append(b, '\\', 'n')
		case c == '\r':
			b = append(b, '\\', 'r')
		case c == '\t':
			b = append(b, '\\', 't')
		case c < 0x20:
			b = append(b, '\\', 'u', '0', '0', hx[c>>4], hx[c&15])
		default:
			b = append(b, c)
		}
	}
	return append(b, '"')
}

// Value builders, for writers.

// Str is a string value.
func Str(s string) Value { return Value{K: String, S: s} }

// Num is an integer value.
func Num(n uint64) Value { return Value{K: Number, N: n} }

// Boolean is a boolean value.
func Boolean(x bool) Value { return Value{K: Bool, B: x} }

// Arr is an array value.
func Arr(vs ...Value) Value {
	if vs == nil {
		vs = []Value{}
	}
	return Value{K: Array, A: vs}
}

// Obj is an object value; members are added in order with Add.
func Obj() Value { return Value{K: Object, O: []Member{}} }

// Add appends a member and returns the object.
func (v Value) Add(name string, m Value) Value {
	v.O = append(v.O, Member{Name: name, V: m})
	return v
}
