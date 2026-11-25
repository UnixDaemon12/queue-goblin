package links

import (
	"regexp"
	"strconv"
	"strings"
)

// Class is what a piece of evidence says about a connection.
type Class struct {
	Layer   string `json:"layer"` // dns, tcp, tls, http, api, app
	Kind    string `json:"kind"`  // see the constants below
	Summary string `json:"summary"`
}

// Kinds used in classes and hints.
const (
	KindDuplicate   = "duplicate_indexer"
	KindConflict    = "conflict"
	KindRateLimit   = "rate_limited"
	KindBadKey      = "bad_key"
	KindForbidden   = "forbidden"
	KindNotFound    = "not_found"
	KindCDNOrigin   = "cdn_origin_down"
	KindServerError = "server_error"
	KindBadResponse = "bad_response"
	KindTLS         = "tls"
	KindDNS         = "dns"
	KindRefused     = "refused"
	KindTimeout     = "timeout"
	KindUnreachable = "unreachable"
	KindOther       = "other"
)

var (
	statusRE    = regexp.MustCompile(`\[(\d{3}):|status code:\s*([A-Za-z]+)|\bHTTP (\d{3})\b`)
	namedStatus = map[string]int{
		"unauthorized": 401, "forbidden": 403, "notfound": 404, "conflict": 409,
		"toomanyrequests": 429, "internalservererror": 500, "badgateway": 502,
		"serviceunavailable": 503, "gatewaytimeout": 504,
	}
)

// muslResolverRE is musl's (Alpine's) wording for a lookup to retry or one
// that failed for good, in the shape .NET writes a socket error: the
// message at the start of the text or after ": ", ", " or ". ", then
// "(host:port)" with a host name (a letter in it: .NET never asks the
// resolver about an IP address), and nothing after it but the end of the
// text or of a line (a log entry's message and exception are separate
// lines, see text), an inner exception (" ---> ") or a stack frame
// (" at System.Net...", as a flattened message has it; " at 10:30" is not
// one). The words alone are too common: Prowlarr says "Try again later"
// about an indexer's server.
var muslResolverRE = regexp.MustCompile(`(?:^|[:,.] )(?:try again|non-recoverable error) \([a-z0-9_.-]*[a-z_][a-z0-9_.-]*:\d{1,5}\)(?:\s*$|\r?\n| ---> | at [a-z_][a-z0-9_]*\.)`)

// unauthorizedRE is "unauthorized" as a word of its own: .NET's
// UnauthorizedAccessException ("Access to the path ... is denied") is a file
// permission error, not a rejected key.
var unauthorizedRE = regexp.MustCompile(`\bunauthorized\b`)

// Classify reads a (redacted) log message or exception line. It looks only at
// wording the *arr applications and .NET use for each failure; anything else
// is KindOther, never guessed.
func Classify(text string) Class {
	t := strings.ToLower(text)
	switch {
	case strings.Contains(t, "unique constraint failed: indexers.name"):
		return Class{"app", KindDuplicate, "an indexer with the same name already exists"}
	}
	if code := httpStatus(text); code != 0 {
		switch {
		case code == 401:
			return Class{"api", KindBadKey, "the API key was rejected (HTTP 401)"}
		case code == 403:
			return Class{"http", KindForbidden, "forbidden (HTTP 403): a proxy rule or Host restriction refused the request"}
		case code == 404:
			return Class{"http", KindNotFound, "not found (HTTP 404): wrong URL base or path"}
		case code == 409:
			return Class{"app", KindConflict, "the other side refused the change as a conflict (HTTP 409)"}
		case code == 429:
			return Class{"app", KindRateLimit, "rate limited (HTTP 429)"}
		case code >= 520 && code <= 527:
			return Class{"http", KindCDNOrigin, "the site's CDN could not reach its origin server (HTTP " + strconv.Itoa(code) + ")"}
		case code >= 500:
			return Class{"http", KindServerError, "the remote server returned an error (HTTP " + strconv.Itoa(code) + ")"}
		}
	}
	switch {
	case containsAny(t, "unexpected end of file", "elements are not closed", "invalid xml", "not valid json", "unexpected character encountered"):
		return Class{"app", KindBadResponse, "the response was cut off or malformed"}
	case containsAny(t, "ssl connection could not be established", "remote certificate", "remotecertificate", "certificate is invalid", "certificate verify failed", "authentication failed because the remote party"):
		return Class{"tls", KindTLS, "the TLS connection failed (certificate not trusted, wrong name, or not HTTPS)"}
	case containsAny(t, "name or service not known", "no such host", "nodename nor servname", "temporary failure in name resolution",
		"no address associated", "non-recoverable failure in name resolution", "resource temporarily unavailable",
		"name does not resolve", "name has no usable address"):
		return Class{"dns", KindDNS, "the name could not be resolved"}
	case containsAny(t, "connection refused", "actively refused"):
		return Class{"tcp", KindRefused, "the connection was refused"}
	case muslResolverRE.MatchString(t): // after "connection refused", which says more
		return Class{"dns", KindDNS, "the name could not be resolved"}
	case containsAny(t, "timed out", "timeout"):
		return Class{"tcp", KindTimeout, "the connection timed out (traffic silently dropped, or the host is down)"}
	case containsAny(t, "no route to host", "network is unreachable", "host is down"):
		return Class{"tcp", KindUnreachable, "no route to the host"}
	case strings.Contains(t, "invalid api key") || unauthorizedRE.MatchString(t):
		return Class{"api", KindBadKey, "the API key was rejected"}
	}
	return Class{"app", KindOther, "an error was logged"}
}

func httpStatus(text string) int {
	m := statusRE.FindStringSubmatch(text)
	if m == nil {
		return 0
	}
	for _, g := range []string{m[1], m[3]} {
		if g != "" {
			n, _ := strconv.Atoi(g)
			return n
		}
	}
	return namedStatus[strings.ToLower(m[2])]
}

// IsNetwork reports whether the class is about reaching the other side at all.
func (c Class) IsNetwork() bool {
	return c.Layer == "dns" || c.Layer == "tcp" || c.Layer == "tls"
}

var (
	// "(host:port)" as .NET writes it after a socket error: a name (one
	// label or more, underscores allowed, as container names have), an IPv4
	// address, or a bracketed IPv6 address.
	hostPortRE = regexp.MustCompile(`\(([A-Za-z0-9_][A-Za-z0-9_.-]*|\[[0-9A-Fa-f:.]+(?:%[A-Za-z0-9_.-]+)?\]):(\d{1,5})\)`)
	urlHostRE  = regexp.MustCompile(`(?i)(https?)://(\[[0-9a-f:.]+(?:%25[a-z0-9_.-]+)?\]|[a-z0-9_.-]+)(?::(\d{1,5}))?`)
	digitsRE   = regexp.MustCompile(`^[0-9.]+$`)
	labelRE    = regexp.MustCompile(`^[A-Z][a-z]*(?:[A-Z][a-z]*)*$`)
	ipv4RE     = regexp.MustCompile(`^\d{1,3}(?:\.\d{1,3}){3}$`)
)

// endpoint is a host and the port it was named with ("" when unknown).
type endpoint struct{ host, port string }

// String is "host" or "host:port".
func (e endpoint) String() string {
	if e.port == "" {
		return e.host
	}
	if strings.Contains(e.host, ":") {
		return "[" + e.host + "]:" + e.port
	}
	return e.host + ":" + e.port
}

// endpoints returns the hosts mentioned in text with their ports, in order,
// without duplicates. A URL without a port names its scheme's default one.
func endpoints(text string) []endpoint {
	var out []endpoint
	seen := map[endpoint]bool{}
	add := func(h, port string) {
		if strings.HasPrefix(h, "[") {
			h = strings.Replace(strings.Trim(h, "[]"), "%25", "%", 1)
		}
		h = strings.ToLower(strings.TrimSuffix(h, "."))
		if h == "" || strings.HasPrefix(h, ".") || (digitsRE.MatchString(h) && !ipv4RE.MatchString(h)) {
			return // "(12:30)" is a time, not a host
		}
		e := endpoint{h, port}
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	for _, m := range hostPortRE.FindAllStringSubmatch(text, -1) {
		// A single capitalised word in "(Status:503)" is a label, not a
		// host; container names are lower case or carry "_", "-" or digits.
		if labelRE.MatchString(m[1]) {
			continue
		}
		add(m[1], m[2])
	}
	for _, m := range urlHostRE.FindAllStringSubmatch(text, -1) {
		port := m[3]
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[strings.ToLower(m[1])]
		}
		add(m[2], port)
	}
	return out
}

// Hosts returns the lower-case host names mentioned in text, in order,
// without duplicates, written the way url.URL.Hostname gives them (an IPv6
// address without brackets). They are evidence only and are never
// contacted.
func Hosts(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, e := range endpoints(text) {
		if !seen[e.host] {
			seen[e.host] = true
			out = append(out, e.host)
		}
	}
	return out
}

// hostSet holds hosts with the ports that count for each. A host added
// without a port (the service's URL is not known) matches any port.
type hostSet map[string]map[string]bool

func (s hostSet) add(host, port string) {
	if host == "" {
		return
	}
	if s[host] == nil {
		s[host] = map[string]bool{}
	}
	if port == "" {
		port = "*"
	}
	s[host][port] = true
}

// addURL adds a URL's host and port (the scheme's default when none is
// written).
func (s hostSet) addURL(raw string) { s.add(hostOf(raw), portOf(raw)) }

// has reports whether e is one of the set's hosts on one of its ports.
func (s hostSet) has(e endpoint) bool {
	ports, ok := s[e.host]
	return ok && (ports["*"] || e.port == "" || ports[e.port])
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
