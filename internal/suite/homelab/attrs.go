package homelab

import (
	"net/netip"
	"regexp"
	"strings"
)

// AttrResult is how a reader reads one attribute.
type AttrResult uint8

// The attribute readings.
const (
	AttrKept    AttrResult = iota // kept, as read
	AttrUnknown                   // ignored or read as its unknown reading: counted unknown
	AttrDropped                   // dropped alone: counted attr-dropped
)

type attrRule struct {
	typ      string // enum, int, text, cidr, status
	values   map[string]bool
	unknown  string
	min, max uint64
}

func enum(unknown string, vs ...string) attrRule {
	m := map[string]bool{}
	for _, v := range vs {
		m[v] = true
	}
	return attrRule{typ: "enum", values: m, unknown: unknown}
}

var attrRules = map[string]attrRule{
	"host.form":        enum("other", "physical", "vm", "lxc", "other"),
	"host.os":          enum("other", "linux", "windows", "bsd", "macos", "other"),
	"host.run":         enum("unknown", "running", "stopped", "paused", "unknown"),
	"container.image":  {typ: "text"},
	"container.run":    enum("unknown", "running", "stopped", "paused", "unknown"),
	"service.app":      {typ: "enum", values: apps, unknown: "other"},
	"service.instance": {typ: "int", min: 1, max: 99},
	"service.port":     {typ: "int", min: 1, max: 65535},
	"service.proto":    enum("other", "tcp", "udp", "other"),
	"share.proto":      enum("other", "nfs", "smb", "other"),
	"storage.fill_pct": {typ: "int", min: 0, max: 100},
	"storage.form":     enum("other", "pool", "dataset", "pve-storage", "disk", "volume", "other"),
	"storage.health":   {typ: "status"},
	"network.cidr":     {typ: "cidr"},
	"network.form":     enum("other", "vlan", "subnet", "bridge", "private", "other"),
	"network.vlan":     {typ: "int", min: 1, max: 4094},
	"device.form":      enum("other", "gateway", "switch", "ap", "other"),
	"route.port":       {typ: "int", min: 1, max: 65535},
	"route.scheme":     enum("other", "http", "https", "other"),
}

// ReadAttr reads one attribute of an entity of kind (a rev-1 kind, or
// anything else for an unknown kind): the key's grammar, then the kind's
// list, then the value. It gives the value as read.
func ReadAttr(kind, key string, v Value) (string, AttrResult) {
	if !reAttrKey.MatchString(key) {
		return "", AttrDropped
	}
	rule, ok := attrRules[kind+"."+key]
	if !ok {
		return "", AttrUnknown
	}
	if v.K != String || v.S == "" {
		return "", AttrDropped
	}
	s := v.S
	if c, _ := Clean(s); c != s {
		return "", AttrDropped
	}
	if AddressLike(s) {
		return "", AttrDropped
	}
	switch rule.typ {
	case "enum":
		if rule.values[s] {
			return s, AttrKept
		}
		return rule.unknown, AttrUnknown
	case "status":
		st, known := ReadStatus(s)
		if !known {
			return st.String(), AttrUnknown
		}
		return s, AttrKept
	case "int":
		if s[0] == '0' && len(s) > 1 || !allDigits(s) || len(s) > 16 {
			return "", AttrDropped
		}
		var n uint64
		for i := 0; i < len(s); i++ {
			n = n*10 + uint64(s[i]-'0')
		}
		if n < rule.min || n > rule.max {
			return "", AttrDropped
		}
		return s, AttrKept
	case "cidr":
		p, err := netip.ParsePrefix(s)
		if err != nil || p.Addr().Zone() != "" || p.Addr().Is4In6() || p.Masked() != p || p.String() != s {
			return "", AttrDropped
		}
		return s, AttrKept
	}
	return s, AttrKept // text: any clean value
}

var (
	reV4Dotted  = regexp.MustCompile(`\A[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+\z`)
	reV4Port    = regexp.MustCompile(`\A([0-9]+\.[0-9]+\.[0-9]+\.[0-9]+):[0-9]+\z`)
	reV6Port    = regexp.MustCompile(`\A\[([^\]]*)\]:[0-9]+\z`)
	reMACGroups = regexp.MustCompile(`\A[0-9A-Fa-f]{2}(?:[:-][0-9A-Fa-f]{2}){5}(?:(?:[:-][0-9A-Fa-f]{2}){2})?\z`)
	reMACDotted = regexp.MustCompile(`\A[0-9A-Fa-f]{4}(\.[0-9A-Fa-f]{4}){2,3}\z`)
	reMACBare   = regexp.MustCompile(`\A([0-9A-Fa-f]{12}|[0-9A-Fa-f]{16})\z`)
)

// AddressLike reports a value that looks like an address, which lives
// only in claims: an IP address (a zone allowed), an address and port, a
// MAC or EUI-64 form, any "://", or user info.
func AddressLike(s string) bool {
	if reV4Dotted.MatchString(s) {
		return true
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return true
	}
	if reV4Port.MatchString(s) {
		return true
	}
	if m := reV6Port.FindStringSubmatch(s); m != nil {
		if a, err := netip.ParseAddr(m[1]); err == nil && a.Is6() {
			return true
		}
	}
	if reMACGroups.MatchString(s) || reMACDotted.MatchString(s) || reMACBare.MatchString(s) {
		return true
	}
	if strings.Contains(s, "://") {
		return true
	}
	head := s
	if i := strings.IndexByte(s, '/'); i >= 0 {
		head = s[:i]
	}
	if at := strings.LastIndexByte(head, '@'); at >= 0 && strings.IndexByte(head[:at], ':') >= 0 {
		return true
	}
	return false
}
