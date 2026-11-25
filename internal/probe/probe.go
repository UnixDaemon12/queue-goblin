// Package probe checks one service URL layer by layer, from the machine Queue Goblin
// runs on: DNS, then TCP to each address, then TLS, then an unauthenticated
// HTTP request. It stops at the first layer that fails and marks the rest
// "skipped", so the report always names the lowest broken layer.
//
// No credentials are ever sent: the HTTP step proves the application answers
// (an API asking for a key with 401 is the expected, healthy answer). Callers
// send the API key afterwards, and only if every layer here passed.
package probe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
)

// Status of one layer.
type Status string

const (
	OK      Status = "ok"
	Warn    Status = "warn" // works, but needs attention (e.g. certificate close to expiry)
	Fail    Status = "fail"
	Skipped Status = "skipped" // not run because a lower layer failed
	NA      Status = "n/a"     // does not apply (e.g. TLS on plain http)
)

// Layer names, lowest first.
const (
	LayerDNS  = "dns"
	LayerTCP  = "tcp"
	LayerTLS  = "tls"
	LayerHTTP = "http"
)

// Step is the outcome of one layer.
type Step struct {
	Layer  string  `json:"layer"`
	Status Status  `json:"status"`
	Detail string  `json:"detail"`
	Millis float64 `json:"ms,omitempty"`
	// Kind classifies a failure for rules and hints: nxdomain, dns_timeout,
	// dns_error, timeout, refused, unreachable, tcp_error, untrusted,
	// name_mismatch, expired, tls_error, forbidden, not_found, redirect,
	// proxy_error, http_error.
	Kind string `json:"kind,omitempty"`
}

// Result is every layer for one URL.
type Result struct {
	Steps []Step `json:"steps"`
	// CertNotAfter is the leaf certificate's expiry, when TLS got far enough
	// to see one (even unverified).
	CertNotAfter time.Time `json:"certNotAfter,omitzero"`
	HTTPStatus   int       `json:"httpStatus,omitempty"`
}

// FirstProblem returns the lowest layer that failed or warned.
func (r Result) FirstProblem() (Step, bool) {
	for _, s := range r.Steps {
		if s.Status == Fail || s.Status == Warn {
			return s, true
		}
	}
	return Step{}, false
}

// Passed reports whether no layer failed (warnings allowed).
func (r Result) Passed() bool {
	for _, s := range r.Steps {
		if s.Status == Fail {
			return false
		}
	}
	return len(r.Steps) > 0
}

// Resolver is the part of *net.Resolver the prober needs.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Prober holds the knobs; the zero value is not usable, use New.
type Prober struct {
	Resolver   Resolver
	Dial       func(ctx context.Context, network, addr string) (net.Conn, error)
	RootCAs    *x509.CertPool // nil means the system pool
	Timeout    time.Duration  // per layer
	ExpiryWarn time.Duration  // warn when the certificate expires sooner than this
	Now        func() time.Time
}

// New returns a Prober using the system resolver and dialer.
func New() *Prober {
	d := &net.Dialer{}
	return &Prober{
		Resolver:   net.DefaultResolver,
		Dial:       d.DialContext,
		Timeout:    5 * time.Second,
		ExpiryWarn: 14 * 24 * time.Hour,
		Now:        time.Now,
	}
}

const maxAddrs = 4

// Probe checks rawURL. path is appended for the HTTP step (for example
// "/api/v3/system/status"); it must not carry secrets.
func (p *Prober) Probe(ctx context.Context, rawURL, path string) Result {
	var r Result
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		r.Steps = append(r.Steps, Step{Layer: LayerDNS, Status: Fail, Kind: "config",
			Detail: "the configured URL must be http(s) with a host and no credentials"})
		return r.skipRest(LayerDNS)
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}

	// DNS
	var ips []string
	if ip := net.ParseIP(host); ip != nil {
		ips = []string{ip.String()}
		r.Steps = append(r.Steps, Step{Layer: LayerDNS, Status: NA, Detail: "address literal, no lookup needed"})
	} else {
		start := time.Now()
		cctx, cancel := context.WithTimeout(ctx, p.Timeout)
		addrs, err := p.Resolver.LookupIPAddr(cctx, host)
		cancel()
		ms := since(start)
		if err != nil || len(addrs) == 0 {
			kind, detail := classifyDNS(err)
			r.Steps = append(r.Steps, Step{Layer: LayerDNS, Status: Fail, Kind: kind, Millis: ms,
				Detail: fmt.Sprintf("%s does not resolve: %s", host, detail)})
			return r.skipRest(LayerDNS)
		}
		for i, a := range addrs {
			if i == maxAddrs {
				break
			}
			ips = append(ips, a.IP.String())
		}
		more := ""
		if len(addrs) > maxAddrs {
			more = fmt.Sprintf(" (+%d more)", len(addrs)-maxAddrs)
		}
		r.Steps = append(r.Steps, Step{Layer: LayerDNS, Status: OK, Millis: ms,
			Detail: fmt.Sprintf("%s resolves to %s%s", host, strings.Join(ips, ", "), more)})
	}

	// TCP: every address, so an unreachable IPv6 address next to a working
	// IPv4 one is visible instead of hidden behind a slow fallback. They are
	// dialled at once, so a dead address costs one timeout, not one each;
	// the results are read in DNS order, so the address used (and later
	// given the key) is always the first one that connected.
	type dialed struct {
		ms  float64
		err error
	}
	results := make([]dialed, len(ips))
	var wg sync.WaitGroup
	for i, ip := range ips {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			cctx, cancel := context.WithTimeout(ctx, p.Timeout)
			defer cancel()
			conn, err := p.Dial(cctx, "tcp", net.JoinHostPort(ip, port))
			results[i] = dialed{ms: since(start), err: err}
			if err == nil {
				conn.Close()
			}
		}()
	}
	wg.Wait()
	var good string
	var notes []string
	var firstKind string
	for i, ip := range ips {
		addr := net.JoinHostPort(ip, port)
		if err := results[i].err; err != nil {
			kind, detail := classifyDial(err, p.Timeout)
			if firstKind == "" {
				firstKind = kind
			}
			notes = append(notes, fmt.Sprintf("%s %s", addr, detail))
			continue
		}
		if good == "" {
			good = addr
			notes = append(notes, fmt.Sprintf("%s connected in %.0f ms", addr, results[i].ms))
		}
	}
	if good == "" {
		r.Steps = append(r.Steps, Step{Layer: LayerTCP, Status: Fail, Kind: firstKind, Detail: strings.Join(notes, "; ")})
		return r.skipRest(LayerTCP)
	}
	tcpStatus := OK
	if firstKind != "" {
		tcpStatus = Warn // some addresses failed while another worked
	}
	r.Steps = append(r.Steps, Step{Layer: LayerTCP, Status: tcpStatus, Kind: firstKind, Detail: strings.Join(notes, "; ")})

	// TLS
	if u.Scheme == "https" {
		step, notAfter := p.checkTLS(ctx, good, host)
		r.CertNotAfter = notAfter
		r.Steps = append(r.Steps, step)
		if step.Status == Fail {
			return r.skipRest(LayerTLS)
		}
	} else {
		r.Steps = append(r.Steps, Step{Layer: LayerTLS, Status: NA, Detail: "plain http: traffic, including the API key, is not encrypted"})
	}

	// HTTP, unauthenticated.
	step, code := p.checkHTTP(ctx, u, path, good)
	r.HTTPStatus = code
	r.Steps = append(r.Steps, step)
	return r
}

func (r Result) skipRest(after string) Result {
	order := []string{LayerDNS, LayerTCP, LayerTLS, LayerHTTP}
	seen := false
	for _, l := range order {
		if seen {
			r.Steps = append(r.Steps, Step{Layer: l, Status: Skipped, Detail: "not checked because a lower layer failed"})
		}
		if l == after {
			seen = true
		}
	}
	return r
}

func (p *Prober) checkTLS(ctx context.Context, addr, host string) (Step, time.Time) {
	start := time.Now()
	cctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	raw, err := p.Dial(cctx, "tcp", addr)
	if err != nil {
		kind, detail := classifyDial(err, p.Timeout)
		return Step{Layer: LayerTLS, Status: Fail, Kind: kind, Detail: "could not reconnect for TLS: " + detail}, time.Time{}
	}
	conn := tls.Client(raw, &tls.Config{ServerName: host, RootCAs: p.RootCAs, MinVersion: tls.VersionTLS12})
	err = conn.HandshakeContext(cctx)
	ms := since(start)
	if err == nil {
		leaf := conn.ConnectionState().PeerCertificates[0]
		conn.Close()
		left := leaf.NotAfter.Sub(p.Now())
		detail := fmt.Sprintf("certificate verified for %s, issued by %s, expires %s (%s)",
			host, issuerName(leaf), leaf.NotAfter.UTC().Format(time.DateOnly), daysLeft(left))
		st := OK
		kind := ""
		if left < p.ExpiryWarn {
			st, kind = Warn, "expiring"
		}
		return Step{Layer: LayerTLS, Status: st, Kind: kind, Millis: ms, Detail: detail}, leaf.NotAfter
	}
	raw.Close()
	kind, why := classifyTLS(err)
	// Look at the certificate without trusting it, purely to explain the
	// failure. Nothing but the handshake is sent on this connection.
	var notAfter time.Time
	if leaf := p.peekCert(ctx, addr, host); leaf != nil {
		notAfter = leaf.NotAfter
		why += fmt.Sprintf(" (the server presented a certificate for %s, issued by %s, expiring %s)",
			certNames(leaf), issuerName(leaf), leaf.NotAfter.UTC().Format(time.DateOnly))
	}
	return Step{Layer: LayerTLS, Status: Fail, Kind: kind, Millis: ms, Detail: why}, notAfter
}

func (p *Prober) peekCert(ctx context.Context, addr, host string) *x509.Certificate {
	cctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	raw, err := p.Dial(cctx, "tcp", addr)
	if err != nil {
		return nil
	}
	defer raw.Close()
	conn := tls.Client(raw, &tls.Config{ServerName: host, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) // #nosec G402 -- diagnosis only; no data is sent
	if conn.HandshakeContext(cctx) != nil {
		return nil
	}
	defer conn.Close()
	if certs := conn.ConnectionState().PeerCertificates; len(certs) > 0 {
		return certs[0]
	}
	return nil
}

// checkHTTP sends one unauthenticated GET to the address the TCP step
// verified (addr), while the URL's host name still drives SNI, certificate
// checks and the Host header. Every layer therefore tests the same address.
func (p *Prober) checkHTTP(ctx context.Context, u *url.URL, path, addr string) (Step, int) {
	target := *u
	target.RawQuery, target.Fragment = "", ""
	full := target.JoinPath(path)
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return p.Dial(ctx, network, addr)
		},
		TLSClientConfig:   &tls.Config{RootCAs: p.RootCAs, MinVersion: tls.VersionTLS12},
		DisableKeepAlives: true,
		Proxy:             nil,
	}
	defer tr.CloseIdleConnections()
	// The transport alone never follows a redirect and never parses its
	// Location, so even a malformed one is reported as a redirect.
	cctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, full.String(), nil)
	if err != nil {
		return Step{Layer: LayerHTTP, Status: Fail, Kind: "config", Detail: "cannot build the request"}, 0
	}
	req.Header.Set("Accept", "application/json")
	start := time.Now()
	resp, err := tr.RoundTrip(req)
	ms := since(start)
	trace(req, path, resp, err, start)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		kind, detail := classifyDial(err, p.Timeout)
		return Step{Layer: LayerHTTP, Status: Fail, Kind: kind, Millis: ms, Detail: "request failed: " + detail}, 0
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	code := resp.StatusCode
	st := Step{Layer: LayerHTTP, Millis: ms}
	switch {
	case code == http.StatusUnauthorized:
		st.Status, st.Detail = OK, "the application answered and asks for an API key (HTTP 401, as expected without one)"
	case code >= 200 && code < 300:
		st.Status, st.Detail = OK, fmt.Sprintf("the application answered (HTTP %d) without asking for a key", code)
	case code == http.StatusForbidden:
		st.Status, st.Kind, st.Detail = Fail, "forbidden", "HTTP 403: a reverse-proxy rule or Host-header restriction refused the request"
	case code == http.StatusNotFound:
		st.Status, st.Kind, st.Detail = Fail, "not_found", "HTTP 404: nothing at this path; check the URL base (for example /sonarr) in the configured URL"
	case code >= 300 && code < 400:
		loc := resp.Header.Get("Location")
		if lu, err := url.Parse(loc); err == nil {
			lu.RawQuery, lu.Fragment, lu.User = "", "", nil
			loc = lu.String()
		} else {
			loc = rawLocation(loc)
		}
		st.Status, st.Kind, st.Detail = Fail, "redirect", fmt.Sprintf("HTTP %d: redirected to %q; use that address (Queue Goblin never follows redirects with a key)", code, loc)
	case code == http.StatusBadGateway || code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout:
		st.Status, st.Kind, st.Detail = Fail, "proxy_error", fmt.Sprintf("HTTP %d: the reverse proxy answered but could not reach the application behind it", code)
	default:
		st.Status, st.Kind, st.Detail = Fail, "http_error", fmt.Sprintf("HTTP %d", code)
	}
	return st, code
}

// trace writes the QUEUE_GOBLIN_LOG_LEVEL=trace line for the HTTP step (see
// internal/calllog), as kind "probe": the host and path, the API path the
// caller chose (which must not carry secrets). Never the configured base
// path, which a user can make a secret, and never a query. The DNS, TCP
// and TLS steps are not calls and are reported in the Result instead.
func trace(req *http.Request, path string, resp *http.Response, err error, start time.Time) {
	if !calllog.On() {
		return
	}
	u := &url.URL{Host: req.URL.Host, Path: "/" + strings.TrimPrefix(path, "/")}
	calllog.Call("probe", &http.Request{Method: req.Method, URL: u}, resp, err, start)
}

// rawLocation shortens a Location that does not parse: no query, no
// fragment, no user info, at most 200 bytes.
func rawLocation(loc string) string {
	if i := strings.IndexAny(loc, "?#"); i >= 0 {
		loc = loc[:i]
	}
	if i := strings.Index(loc, "://"); i >= 0 {
		if at := strings.LastIndexByte(loc[i+3:], '@'); at >= 0 {
			loc = loc[:i+3] + loc[i+3+at+1:]
		}
	}
	if len(loc) > 200 {
		cut := 200
		for cut > 0 && loc[cut]&0xC0 == 0x80 {
			cut--
		}
		loc = loc[:cut] + "…"
	}
	return loc
}

func classifyDNS(err error) (kind, detail string) {
	var de *net.DNSError
	if errors.As(err, &de) {
		switch {
		case de.IsNotFound:
			return "nxdomain", "the name does not exist (no such host)"
		case de.IsTimeout:
			return "dns_timeout", "the lookup timed out (DNS server unreachable or slow)"
		case de.IsTemporary:
			return "dns_error", "temporary DNS failure"
		}
		return "dns_error", de.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "dns_timeout", "the lookup timed out"
	}
	if err == nil {
		return "nxdomain", "no addresses returned"
	}
	return "dns_error", "lookup failed"
}

func classifyDial(err error, timeout time.Duration) (kind, detail string) {
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused", "refused (nothing is listening, or a firewall rejects the connection)"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "unreachable", "no route to the host (wrong network, host down, or routing/VLAN problem)"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded), isTimeout(err):
		return "timeout", fmt.Sprintf("timed out after %s (packets silently dropped: usually a firewall, or the host is down)", timeout)
	case errors.Is(err, syscall.ECONNRESET):
		return "reset", "the connection was reset"
	}
	return "tcp_error", "connection failed"
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func classifyTLS(err error) (kind, detail string) {
	var unknown x509.UnknownAuthorityError
	var host x509.HostnameError
	var invalid x509.CertificateInvalidError
	var verr *tls.CertificateVerificationError
	if errors.As(err, &verr) && verr.Err != nil {
		err = verr.Err
	}
	switch {
	case errors.As(err, &unknown):
		return "untrusted", "the certificate is not trusted (self-signed, or signed by a private CA this machine does not trust)"
	case errors.As(err, &host):
		return "name_mismatch", "the certificate does not cover this host name"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return "expired", "the certificate has expired or is not yet valid"
	case errors.As(err, &invalid):
		return "tls_error", "the certificate is invalid"
	case isTimeout(err), errors.Is(err, context.DeadlineExceeded):
		return "timeout", "the TLS handshake timed out"
	}
	return "tls_error", "the TLS handshake failed (is this port really serving HTTPS?)"
}

func issuerName(c *x509.Certificate) string {
	if c.Issuer.CommonName != "" {
		return c.Issuer.CommonName
	}
	if len(c.Issuer.Organization) > 0 {
		return c.Issuer.Organization[0]
	}
	return "an unnamed issuer"
}

func certNames(c *x509.Certificate) string {
	names := append([]string{}, c.DNSNames...)
	for _, ip := range c.IPAddresses {
		names = append(names, ip.String())
	}
	if len(names) == 0 && c.Subject.CommonName != "" {
		names = []string{c.Subject.CommonName}
	}
	if len(names) > 4 {
		names = append(names[:4], fmt.Sprintf("+%d more", len(names)-4))
	}
	if len(names) == 0 {
		return "no names"
	}
	return strings.Join(names, ", ")
}

func daysLeft(d time.Duration) string {
	days := int(d.Hours() / 24)
	switch {
	case d < 0:
		return "expired"
	case days == 1:
		return "1 day left"
	}
	return fmt.Sprintf("%d days left", days)
}

func since(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }
