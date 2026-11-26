package homelab

import "errors"

// The self-test checks, in the order the contract's "Writers" gives.
const (
	CheckNull            = "null"
	CheckDrop            = "drop"
	CheckUnknown         = "unknown"
	CheckOptionalDropped = "optional-dropped"
	CheckZeroID          = "zero-id"
)

// ErrSelfTest is a writer's own output that its strict reader does not
// read back whole.
var ErrSelfTest = errors.New("homelab: the writer's output fails its own self-test")

var objectCodes = []string{DropMissingField, DropBadType, DropBadID, DropBadTime, DropBadKey, DropDeniedKind,
	DropDuplicateID, DropDangling, DropOverCap, CountAttrDropped}

// SelfTest decodes a writer's own page with the strict reader and gives
// the first check that fails ("" when it passes): a null anywhere, a
// dropped object, attribute or count, a value read as unknown, an
// optional member dropped or read as absent though present, and the
// all-zero ID. It only counts; it never changes what a reader reads.
func SelfTest(b []byte, view string) string {
	v, err := Parse(b, MaxDepth)
	if err != nil {
		return CheckDrop
	}
	if hasNull(v) {
		return CheckNull
	}
	d, err := Decode(b, DecodeOptions{View: view, ViewV: 1})
	if err != nil {
		return CheckDrop
	}
	for _, c := range objectCodes {
		if d.Stats[c] > 0 {
			return CheckDrop
		}
	}
	if d.Stats[CountUnknown] > 0 {
		return CheckUnknown
	}
	if d.OptionalDropped > 0 {
		return CheckOptionalDropped
	}
	if d.ZeroID {
		return CheckZeroID
	}
	return ""
}

func hasNull(v Value) bool {
	switch v.K {
	case Null:
		return true
	case Array:
		for _, e := range v.A {
			if hasNull(e) {
				return true
			}
		}
	case Object:
		for _, m := range v.O {
			if hasNull(m.V) {
				return true
			}
		}
	}
	return false
}
