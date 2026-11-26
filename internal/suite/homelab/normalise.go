package homelab

import (
	"net/netip"
	"strconv"
	"strings"
)

// ClaimRefusal is why a claim does not normalise: "syntax" (not an
// accepted form of its type) or "excluded" (well formed but never a key).
type ClaimRefusal string

// The claim refusals.
const (
	ClaimSyntax   ClaimRefusal = "syntax"
	ClaimExcluded ClaimRefusal = "excluded"
)

// The claim types rev 1 knows.
var claimTypes = map[string]bool{"mac": true, "ip": true, "fqdn": true, "hostname": true, "endpoint": true}

// KnownClaimType reports a rev-1 claim type.
func KnownClaimType(t string) bool { return claimTypes[t] }

// NormaliseClaim gives the canonical value of a claim of type t, or why it
// is refused. Syntax checks run first, so a value with both faults is
// syntax. local reports a locally administered MAC.
func NormaliseClaim(t, v string) (canon string, local bool, why ClaimRefusal) {
	switch t {
	case "mac":
		canon, local, why = normMAC(v)
	case "ip":
		var a netip.Addr
		a, why = parseIP(v)
		if why == "" {
			canon, why = a.String(), ipExcluded(a)
		}
	case "fqdn":
		canon, why = normFQDN(v)
	case "hostname":
		canon, why = normHostname(v)
	case "endpoint":
		canon, why = normEndpoint(v)
	default:
		return "", false, ClaimSyntax
	}
	if why != "" {
		return "", false, why
	}
	if HexRun(v) || HexRun(canon) {
		return "", false, ClaimExcluded
	}
	return canon, local, ""
}

// HexRun reports a run of 24 or more hex digits: a 32-hex API key is a
// valid hostname, so such a value is never a key.
func HexRun(s string) bool {
	run := 0
	for i := 0; i < len(s); i++ {
		if hexVal(s[i]) >= 0 {
			run++
			if run >= 24 {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

func normMAC(v string) (string, bool, ClaimRefusal) {
	var hexs string
	switch {
	case len(v) == 17:
		sep := v[2]
		if sep != ':' && sep != '-' {
			return "", false, ClaimSyntax
		}
		for i := 2; i < 17; i += 3 {
			if v[i] != sep {
				return "", false, ClaimSyntax
			}
		}
		hexs = strings.ReplaceAll(v, string(sep), "")
	case len(v) == 14:
		if v[4] != '.' || v[9] != '.' {
			return "", false, ClaimSyntax
		}
		hexs = v[0:4] + v[5:9] + v[10:14]
	case len(v) == 12:
		hexs = v
	default:
		return "", false, ClaimSyntax
	}
	if len(hexs) != 12 {
		return "", false, ClaimSyntax
	}
	var b [6]byte
	for i := 0; i < 6; i++ {
		h, l := hexVal(hexs[2*i]), hexVal(hexs[2*i+1])
		if h < 0 || l < 0 {
			return "", false, ClaimSyntax
		}
		b[i] = byte(h<<4 | l)
	}
	switch {
	case b[0]&1 == 1, b == [6]byte{}:
		return "", false, ClaimExcluded
	case b[0] == 0 && b[1] == 0 && b[2] == 0x5e && b[3] == 0 && (b[4] == 1 || b[4] == 2):
		return "", false, ClaimExcluded // VRRP
	case b[0] == 0 && b[1] == 0 && b[2] == 0x0c && b[3] == 0x07 && b[4] == 0xac:
		return "", false, ClaimExcluded // HSRP v1
	case b[0] == 0 && b[1] == 0 && b[2] == 0x0c && b[3] == 0x9f && b[4]&0xf0 == 0xf0:
		return "", false, ClaimExcluded // HSRP v2
	}
	const hx = "0123456789abcdef"
	out := make([]byte, 0, 17)
	for i, c := range b {
		if i > 0 {
			out = append(out, ':')
		}
		out = append(out, hx[c>>4], hx[c&15])
	}
	return string(out), b[0]&2 == 2, ""
}

// parseIP reads IPv4 dotted decimal (no leading zeros) or any IPv6 text
// form without a zone; IPv4-mapped forms come back unmapped.
func parseIP(v string) (netip.Addr, ClaimRefusal) {
	if v == "" || strings.ContainsAny(v, "%[]/ ") {
		return netip.Addr{}, ClaimSyntax
	}
	a, err := netip.ParseAddr(v)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, ClaimSyntax
	}
	return a.Unmap(), ""
}

var (
	pfxV4Compat   = netip.MustParsePrefix("::/96")
	pfxNAT64      = netip.MustParsePrefix("64:ff9b::/96")
	pfxNAT64Local = netip.MustParsePrefix("64:ff9b:1::/48")
	pfx6to4       = netip.MustParsePrefix("2002::/16")
	pfxThisNet    = netip.MustParsePrefix("0.0.0.0/8")
)

func ipExcluded(a netip.Addr) ClaimRefusal {
	if a.IsUnspecified() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsMulticast() || a == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return ClaimExcluded
	}
	if a.Is4() && pfxThisNet.Contains(a) {
		return ClaimExcluded
	}
	if a.Is6() && (pfxV4Compat.Contains(a) || pfxNAT64.Contains(a) || pfxNAT64Local.Contains(a) || pfx6to4.Contains(a)) {
		return ClaimExcluded
	}
	return ""
}

// ldhLabel reports one LDH label of 1 to 63 ASCII bytes, any case.
func ldhLabel(l string) bool {
	if len(l) < 1 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for i := 0; i < len(l); i++ {
		c := l[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

func normFQDN(v string) (string, ClaimRefusal) {
	v = strings.TrimSuffix(v, ".")
	if len(v) > 253 {
		return "", ClaimSyntax
	}
	labels := strings.Split(v, ".")
	if len(labels) < 2 {
		return "", ClaimSyntax
	}
	for _, l := range labels {
		if !ldhLabel(l) {
			return "", ClaimSyntax
		}
	}
	if allDigits(labels[len(labels)-1]) {
		return "", ClaimSyntax
	}
	return strings.ToLower(v), ""
}

func normHostname(v string) (string, ClaimRefusal) {
	if !ldhLabel(v) {
		return "", ClaimSyntax
	}
	return strings.ToLower(v), ""
}

func normEndpoint(v string) (string, ClaimRefusal) {
	var host, port string
	bracketed := strings.HasPrefix(v, "[")
	if bracketed {
		end := strings.Index(v, "]")
		if end < 0 || end+1 >= len(v) || v[end+1] != ':' {
			return "", ClaimSyntax
		}
		host, port = v[1:end], v[end+2:]
	} else {
		i := strings.LastIndexByte(v, ':')
		if i < 0 {
			return "", ClaimSyntax
		}
		host, port = v[:i], v[i+1:]
		if strings.IndexByte(host, ':') >= 0 {
			return "", ClaimSyntax // IPv6 must be bracketed
		}
	}
	if port == "" || port[0] == '0' || !allDigits(port) || len(port) > 5 {
		return "", ClaimSyntax
	}
	if p, _ := strconv.Atoi(port); p < 1 || p > 65535 {
		return "", ClaimSyntax
	}
	if bracketed {
		a, err := netip.ParseAddr(host)
		if err != nil || !a.Is6() || a.Zone() != "" || strings.ContainsAny(host, "%") {
			return "", ClaimSyntax
		}
		a = a.Unmap()
		if why := ipExcluded(a); why != "" {
			return "", why
		}
		if a.Is4() {
			return a.String() + ":" + port, ""
		}
		return "[" + a.String() + "]:" + port, ""
	}
	if a, why := parseIP(host); why == "" && a.Is4() {
		if why := ipExcluded(a); why != "" {
			return "", why
		}
		return a.String() + ":" + port, ""
	}
	if strings.IndexByte(strings.TrimSuffix(host, "."), '.') >= 0 {
		h, why := normFQDN(host)
		if why != "" {
			return "", why
		}
		return h + ":" + port, ""
	}
	h, why := normHostname(host)
	if why != "" {
		return "", why
	}
	return h + ":" + port, ""
}
