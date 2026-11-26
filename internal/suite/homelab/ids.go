package homelab

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"strconv"
)

// IDLen is an ID's length: a prefix letter, "_" and 26 base32 characters.
const IDLen = 28

// ShortLen is the short form's length (display only, never a key).
const ShortLen = 10

// The ID prefixes.
const (
	PrefixEntity   = 'e'
	PrefixEvent    = 'v'
	PrefixDecision = 'd'
	PrefixConflict = 'c'
	PrefixSnapshot = 's'
)

const crockford = "0123456789abcdefghjkmnpqrstvwxyz"

var crockIndex = func() (t [256]int8) {
	for i := range t {
		t[i] = -1
	}
	for i := 0; i < len(crockford); i++ {
		t[crockford[i]] = int8(i)
	}
	return t
}()

// ValidID reports whether s is a valid ID with the prefix p: the whole
// string matches [a-z]_[0-9a-hjkmnp-tv-z]{25}[048cgmrw], bytewise.
func ValidID(s string, p byte) bool {
	_, ok := DecodeID(s, p)
	return ok
}

// DecodeID gives the 128 bits an ID with prefix p encodes.
func DecodeID(s string, p byte) (b [16]byte, ok bool) {
	if len(s) != IDLen || s[0] != p || p < 'a' || p > 'z' || s[1] != '_' {
		return b, false
	}
	var acc uint64
	bits, o := 0, 0
	for i := 2; i < IDLen; i++ {
		v := crockIndex[s[i]]
		if v < 0 {
			return b, false
		}
		acc = acc<<5 | uint64(v)
		bits += 5
		if bits >= 8 {
			bits -= 8
			if o < 16 {
				b[o] = byte(acc >> uint(bits))
				o++
			}
			acc &= 1<<uint(bits) - 1
		}
	}
	// 26 x 5 = 130 bits: the last two are padding and must be zero.
	if bits != 2 || acc != 0 {
		return b, false
	}
	return b, true
}

// EncodeID writes 128 bits as an ID with prefix p, most significant bit
// first, padded with two zero bits.
func EncodeID(p byte, b [16]byte) string {
	out := make([]byte, 0, IDLen)
	out = append(out, p, '_')
	var acc uint64
	bits := 0
	for _, c := range b {
		acc = acc<<8 | uint64(c)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out = append(out, crockford[(acc>>uint(bits))&31])
		}
		acc &= 1<<uint(bits) - 1
	}
	out = append(out, crockford[(acc<<uint(5-bits))&31]) // 128 = 25 x 5 + 3
	return string(out)
}

// ShortID gives the display-only short form: the prefix, "_" and the first
// 8 characters.
func ShortID(id string) string {
	if len(id) < ShortLen {
		return id
	}
	return id[:ShortLen]
}

// ErrZeroID is the all-zero ID, which no issuer mints and Encode refuses.
var ErrZeroID = errors.New("homelab: the all-zero ID is never written")

// IsZeroID reports whether s encodes the all-zero 128-bit value.
func IsZeroID(s string) bool {
	return len(s) == IDLen && s[2:] == "00000000000000000000000000"
}

// IDKey derives this install's homelab/1 IDs: the first 16 bytes of
// HMAC-SHA-256 under a per-install secret of at least 256 bits, over a
// framed label and fields. The label names one use; every label has its
// own field count. An ID never shares a label with another identifier
// the tool exposes.
type IDKey struct{ k []byte }

// ErrShortKey is an ID key under 32 bytes.
var ErrShortKey = errors.New("homelab: the ID key needs at least 256 bits")

// NewIDKey keeps a copy of secret, which must hold at least 32 bytes.
func NewIDKey(secret []byte) (*IDKey, error) {
	if len(secret) < 32 {
		return nil, ErrShortKey
	}
	return &IDKey{k: append([]byte(nil), secret...)}, nil
}

// String hides the key.
func (*IDKey) String() string { return "[hidden]" }

// GoString hides the key.
func (k *IDKey) GoString() string { return k.String() }

// The ID labels and their field counts. The metric display IDs use their
// own label elsewhere; these are the view IDs only.
const (
	labelEntity = "queue-goblin homelab-1 entity-id v1" // fields: kind, native key
	labelEvent  = "queue-goblin homelab-1 event-id v1"  // fields: incarnation, sequence
)

// Entity gives the entity ID of the thing with this kind and native key
// (an app's or download client's own stable key, never a name or an
// address on its own: the secret keys it).
func (k *IDKey) Entity(kind, native string) string {
	return EncodeID(PrefixEntity, k.derive(labelEntity, kind, native))
}

// Event gives the event ID of the n-th event this incarnation recorded.
// incarnation must be fresh random bytes at every process start, never
// read back from the data directory or anything else a restore brings
// back: no file on disk proves "same install", so every start counts as a
// restore, and an ID is never reused after a data or snapshot restore.
func (k *IDKey) Event(incarnation string, n uint64) string {
	return EncodeID(PrefixEvent, k.derive(labelEvent, incarnation, strconv.FormatUint(n, 10)))
}

func (k *IDKey) derive(label string, fields ...string) [16]byte {
	m := hmac.New(sha256.New, k.k)
	m.Write(frame(label, fields...))
	var out [16]byte
	copy(out[:], m.Sum(nil))
	if out == ([16]byte{}) { // never mint the all-zero ID (probability 2^-128)
		out[15] = 4
	}
	return out
}

// frame is pairing spec 3.1's framing: a 4-byte big-endian length before
// the label and before each field.
func frame(label string, fields ...string) []byte {
	n := 4 + len(label)
	for _, f := range fields {
		n += 4 + len(f)
	}
	out := make([]byte, 0, n)
	put := func(s string) {
		l := len(s)
		out = append(out, byte(l>>24), byte(l>>16), byte(l>>8), byte(l))
		out = append(out, s...)
	}
	put(label)
	for _, f := range fields {
		put(f)
	}
	return out
}
