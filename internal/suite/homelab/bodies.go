package homelab

import (
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/kit"
)

// Gone is a gone answer's body: {"since": <time>}, at most 1,024 bytes.
type Gone struct {
	Since string
	Stats Stats
}

// DecodeGone reads a gone body. Any fault in since refuses it
// (bad-header); an unknown member is counted.
func DecodeGone(b []byte) (Gone, error) {
	if len(b) > GoneMaxBytes {
		return Gone{}, RefuseTooLarge
	}
	v, err := Parse(b, MaxDepth)
	if err != nil {
		return Gone{}, err
	}
	g := Gone{Stats: Stats{}}
	s, ok := v.Present("since")
	if !ok || s.K != String {
		return Gone{}, RefuseBadHeader
	}
	if _, ok := ParseTime(s.S); !ok {
		return Gone{}, RefuseBadHeader
	}
	g.Since = s.S
	countUnknownMembers(v, map[string]bool{"since": true}, g.Stats)
	return g, nil
}

// Descriptor is a descriptor body as read: every member optional, one of
// the wrong type or outside its grammar dropped alone. A refused
// descriptor reads as one with no members.
type Descriptor struct {
	Contract   string
	Bundles    []string
	HasBundles bool
	Health     string
	Stats      Stats
}

// DecodeDescriptor reads a descriptor body (at most 4,096 bytes).
func DecodeDescriptor(b []byte) (Descriptor, error) {
	if len(b) > DescMaxBytes {
		return Descriptor{}, RefuseTooLarge
	}
	v, err := Parse(b, MaxDepth)
	if err != nil {
		return Descriptor{}, err
	}
	d := Descriptor{Stats: Stats{}}
	if c, ok := v.Present("contract"); ok && c.K == String && reContract.MatchString(c.S) {
		d.Contract = c.S
	}
	if bs, ok := v.Present("bundles"); ok && bs.K == Array {
		var entries []string
		good := true
		for _, e := range bs.A {
			if e.K != String || strings.Contains(e.S, ",") {
				good = false
				break
			}
			entries = append(entries, e.S)
		}
		if good {
			bv, err := kit.ParseBundleVersions(strings.Join(entries, ","))
			for _, x := range bv {
				if x.Version < 1 {
					err = RefuseBadHeader // a version is at least 1
				}
			}
			if err == nil {
				d.Bundles = append([]string{}, entries...)
				d.HasBundles = true
			}
		}
	}
	if h, ok := v.Present("health"); ok && h.K == String && healthPathOK(h.S) {
		d.Health = h.S
	}
	countUnknownMembers(v, map[string]bool{"contract": true, "bundles": true, "health": true}, d.Stats)
	return d, nil
}

// healthPathOK reports a health path a reader keeps: a route path of at
// most 64 bytes that meets the pairing spec's path rules (but for the
// suite prefix), with no query, and that does not start with /api/suite
// in any case.
func healthPathOK(h string) bool {
	if len(h) > 64 || !strings.HasPrefix(h, "/") || strings.Contains(h, "?") ||
		strings.HasPrefix(strings.ToLower(h), "/api/suite") {
		return false
	}
	p, q, err := kit.CanonicalTarget("/api/suite/v1" + h)
	return err == nil && q == "" && p == "/api/suite/v1"+h
}

// HealthURL appends a health path to a base URL as a string, after
// removing the base's trailing "/": never URL resolution.
func HealthURL(base, health string) string {
	return strings.TrimRight(base, "/") + health
}
