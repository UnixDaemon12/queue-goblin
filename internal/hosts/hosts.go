// Package hosts finds the Proxmox guest or Docker container each app runs
// in, and says whether it is running. It only reads.
//
// Proxmox: three GET calls with an API token, and nothing else.
//
//	GET /api2/json/version
//	GET /api2/json/cluster/resources?type=node
//	GET /api2/json/cluster/resources?type=vm
//
// It keeps each guest's type, VMID, name, node, status, uptime, lock, tags,
// HA state and template flag, and each node's name and status. It never
// asks for a guest's config (it can hold passwords and keys), a console, a
// task or anything that changes the cluster. The token needs privilege
// separation and the PVEAuditor role on /, given to the token itself. That
// role can read but not change anything.
//
// Docker: two GET calls to the Engine API read it.
//
//	GET /version
//	GET /containers/json?all=1 (with a compose project label filter when set)
//
// It keeps each container's short id, name, image, state, status text,
// creation time and its compose project and service labels. Every other
// label is dropped while decoding. It never reads /containers/{id}/json
// (inspect returns the environment, which holds secrets), exec, logs,
// events, stats or anything that writes. Point it at a socket proxy that
// allows only GET /containers/json and /version. Never give it the raw
// Docker socket: that socket is root on the host.
//
// To check that proxy, the first read (then hourly, or every 10 minutes
// while one is open or it could not tell) also sends five GET calls about a
// random id that no container or image has: inspect, logs, archive, export
// and image inspect. A good proxy refuses them; an open one lets the engine
// (Docker or Podman) answer "no such container", which raises a warning.
// Only the first KiB of a 404 or 500 is read, never a body that could hold
// data.
package hosts

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/UnixDaemon12/queue-goblin/internal/calllog"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/regfile"
)

// Status values, as elsewhere in Queue Goblin.
const (
	OK      = "ok"
	Info    = "info"
	Unknown = "unknown"
	Warn    = "warn"
	Fail    = "fail"
)

// Sources of a placement.
const (
	SourceProxmox = "proxmox"
	SourceDocker  = "docker"
)

const (
	maxBody = 4 << 20
	timeout = 10 * time.Second
)

// TLS says which certificate an https address must present. Set at most
// one of CAFile and Fingerprint. With neither, the system roots are used.
type TLS struct {
	// CAFile is a PEM file with the CA that signed the server certificate,
	// or the certificate itself. Proxmox keeps its CA in
	// /etc/pve/pve-root-ca.pem.
	CAFile string
	// Fingerprint is the SHA-256 of the server certificate, as Proxmox shows
	// it under the node's System, Certificates: "AA:BB:…" or plain hex.
	Fingerprint string
}

func (t TLS) set() bool {
	return strings.TrimSpace(t.CAFile) != "" || strings.TrimSpace(t.Fingerprint) != ""
}

// maxCAFile is the most a CA file may hold. A CA bundle is a few hundred
// KiB at most.
const maxCAFile = 1 << 20

// caSetting names the setting each source's CA file comes from.
var caSetting = map[string]string{pveName: "QUEUE_GOBLIN_PROXMOX_CA_FILE", dockerName: "QUEUE_GOBLIN_DOCKER_CA_FILE"}

// config builds the TLS settings for a source. A CA file is read without
// waiting on it (see regfile): only a regular file of at most 1 MiB.
func (t TLS) config(name string) (*tls.Config, error) {
	c := &tls.Config{MinVersion: tls.VersionTLS12}
	ca, pin := strings.TrimSpace(t.CAFile), strings.TrimSpace(t.Fingerprint)
	switch {
	case ca != "" && pin != "":
		return nil, fmt.Errorf("%s: set a CA file or a fingerprint, not both", name)
	case ca != "":
		pem, err := regfile.Read(ca, maxCAFile)
		switch {
		case errors.Is(err, regfile.ErrNotRegular):
			return nil, fmt.Errorf("%s: %s is not a regular file", name, caSetting[name])
		case errors.Is(err, regfile.ErrTooLarge):
			return nil, fmt.Errorf("%s: %s is larger than 1 MiB", name, caSetting[name])
		case err != nil:
			return nil, fmt.Errorf("%s: cannot read %s", name, caSetting[name])
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s: %s holds no PEM certificate", name, caSetting[name])
		}
		c.RootCAs = pool
	case pin != "":
		want, err := parsePin(pin)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		// The pin replaces the chain and name checks: the server's own
		// certificate must hash to the pin, and nothing else is trusted.
		// VerifyConnection runs on every handshake, resumed ones included.
		c.InsecureSkipVerify = true // nosemgrep // #nosec G402 -- pinned: VerifyConnection checks the SHA-256
		c.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the server sent no certificate")
			}
			got := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if subtle.ConstantTimeCompare(got[:], want) != 1 {
				return errors.New("the server certificate does not match the fingerprint")
			}
			return nil
		}
	}
	return c, nil
}

// parsePin reads a SHA-256 fingerprint: "AA:BB:…", plain hex, or openssl's
// "sha256 Fingerprint=AA:BB:…".
func parsePin(s string) ([]byte, error) {
	if i := strings.LastIndex(s, "="); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "sha256:")
	s = strings.NewReplacer(":", "", " ", "").Replace(s)
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return nil, errors.New("the fingerprint must be a SHA-256: 64 hex digits, with or without colons")
	}
	return b, nil
}

// newTransport is a copy of the default transport that never uses a proxy.
func newTransport(tc *tls.Config) *http.Transport {
	t := &http.Transport{}
	if d, ok := http.DefaultTransport.(*http.Transport); ok {
		t = d.Clone()
	}
	t.Proxy = nil
	t.TLSClientConfig = tc
	t.TLSHandshakeTimeout = timeout
	t.ResponseHeaderTimeout = timeout
	return t
}

// --- shared HTTP ----------------------------------------------------------

type web struct {
	name string
	base *url.URL
	hc   *http.Client
	// auth adds the credentials. It is a closure so that printing a client
	// can never show them.
	auth func(*http.Request)
	// hints explain a refused call, by HTTP status.
	hints map[int]string
}

func newWeb(name string, base *url.URL, tr *http.Transport, auth func(*http.Request), hints map[int]string) web {
	if auth == nil {
		auth = func(*http.Request) {}
	}
	return web{name: name, base: base, auth: auth, hints: hints, hc: &http.Client{Transport: tr, Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// httpError is an answer other than 200, with its status code.
type httpError struct {
	code int
	text string
}

func (e *httpError) Error() string { return e.text }

func statusCode(err error) int {
	var he *httpError
	if errors.As(err, &he) {
		return he.code
	}
	return 0
}

// trace writes the QUEUE_GOBLIN_LOG_LEVEL=trace line for one call to Proxmox or
// Docker (see internal/calllog), with the host only. They hold the
// machines every app runs on, so their lines say as little as possible: no
// path, so neither a configured prefix nor a self-test container id. A
// unix socket shows as localhost.
func (w web) trace(req *http.Request, resp *http.Response, err error, start time.Time) {
	calllog.CallHost(strings.ToLower(w.name), req, resp, err, start)
}

// get reads one GET call into out. Errors name the path only, never the
// query or the credentials.
func (w web) get(ctx context.Context, p string, q url.Values, out any) error {
	u := *w.base
	u.Path = w.base.Path + p
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("%s: cannot build request", w.name)
	}
	req.Header.Set("Accept", "application/json")
	w.auth(req)
	req = req.WithContext(calllog.Trace(req.Context(), strings.ToLower(w.name))) // counts a new connection (F12)
	start := time.Now()
	resp, err := w.hc.Do(req)
	w.trace(req, resp, err, start)
	if err != nil {
		// The *url.Error holds the whole URL; only the error inside is kept.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("%s: GET %s failed: %w", w.name, p, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if hint := w.hints[resp.StatusCode]; hint != "" {
			return &httpError{resp.StatusCode, fmt.Sprintf("%s: GET %s: %s (HTTP %d)", w.name, p, hint, resp.StatusCode)}
		}
		return &httpError{resp.StatusCode, fmt.Sprintf("%s: GET %s: HTTP %d", w.name, p, resp.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("%s: GET %s: read failed", w.name, p)
	}
	if len(raw) > maxBody {
		return fmt.Errorf("%s: GET %s: answer larger than %d bytes", w.name, p, maxBody)
	}
	if json.Unmarshal(raw, out) != nil {
		return fmt.Errorf("%s: GET %s: answer is not the expected JSON", w.name, p)
	}
	return nil
}

// --- report ---------------------------------------------------------------

// Placement is where one app runs, and how that guest or container is.
type Placement struct {
	Service string `json:"service"` // the app's kind: "sonarr"
	Source  string `json:"source"`  // "proxmox" or "docker"
	Kind    string `json:"kind,omitempty"`
	ID      string `json:"id,omitempty"`   // the VMID, or the short container id
	Name    string `json:"name,omitempty"` // the guest's or container's name
	Node    string `json:"node,omitempty"` // Proxmox only
	State   string `json:"state,omitempty"`
	Health  string `json:"health,omitempty"` // containers: healthy, unhealthy, starting or none
	Uptime  int64  `json:"uptime,omitempty"` // seconds; rounded for containers
	Lock    string `json:"lock,omitempty"`   // Proxmox: backup, migrate, snapshot, …
	// Match says how Queue Goblin found it: map, compose, image, name, tag, or
	// several when more than one candidate matched.
	Match   string `json:"match"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
}

// Kinds of placement.
const (
	KindVM        = "vm"
	KindLXC       = "lxc"
	KindContainer = "container"
)

// Source is one read of Proxmox or Docker.
type Source struct {
	Version string `json:"version,omitempty"`
	API     string `json:"api,omitempty"`   // Docker's API version
	Nodes   []Node `json:"nodes,omitempty"` // Proxmox only
	Seen    int    `json:"seen"`            // guests or containers listed
	Error   string `json:"error,omitempty"`
	// Proxy is Docker's socket proxy self-test, when it ran.
	Proxy *ProxyCheck `json:"proxy,omitempty"`
}

// Report is where the apps run. A nil source was not configured.
type Report struct {
	mountContainers map[string]*Container
	Proxmox         *Source     `json:"proxmox,omitempty"`
	Docker          *Source     `json:"docker,omitempty"`
	Placements      []Placement `json:"placements"`
	Errors          []string    `json:"errors,omitempty"`
}

// Finding is one placement worth knowing about. It has the same fields as
// library.Finding, so one converts to the other.
type Finding struct {
	Service string `json:"service,omitempty"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
	Key     string `json:"key,omitempty"`
}

// Findings lists the placements that are not ok, and a Docker socket proxy
// that allows too much (or could not be checked). A placement's key is
// "host:<service>:<source>", since one app can have a guest and a
// container; the proxy's is ProxyKey.
func (r Report) Findings() []Finding {
	var out []Finding
	if d := r.Docker; d != nil && d.Proxy != nil && d.Proxy.Status != OK {
		out = append(out, Finding{Service: "docker", Status: d.Proxy.Status, Summary: d.Proxy.Summary, Key: ProxyKey})
	}
	for _, p := range r.Placements {
		if p.Status == OK {
			continue
		}
		out = append(out, Finding{Service: p.Service, Status: p.Status, Summary: p.Summary,
			Key: "host:" + p.Service + ":" + p.Source})
	}
	return out
}

// ProxyKey is the finding key of the Docker socket proxy self-test.
const ProxyKey = "hostsource:docker:proxy"

// Collect reads Proxmox and Docker at once and places each service. Either
// client may be nil when it is not configured. It never fails: a source
// that cannot be read is an error in the report.
func Collect(ctx context.Context, pve *ProxmoxClient, docker *DockerClient, services []Service, m Maps) Report {
	var (
		r       Report
		cluster *Cluster
		engine  *Engine
		pErr    error
		dErr    error
		wg      sync.WaitGroup
	)
	if pve != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := pve.Read(ctx)
			cluster, pErr = &c, err
		}()
	}
	if docker != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, err := docker.Read(ctx)
			engine, dErr = &e, err
		}()
	}
	wg.Wait()
	if pve != nil {
		r.Proxmox = &Source{}
		if pErr != nil {
			cluster = nil
			r.Proxmox.Error = redact.Error(pErr)
			r.Errors = append(r.Errors, cannotRead("Proxmox", pErr))
		} else {
			r.Proxmox.Version, r.Proxmox.Nodes, r.Proxmox.Seen = cluster.Version, cluster.Nodes, len(cluster.Guests)
		}
	}
	if docker != nil {
		r.Docker = &Source{}
		if dErr != nil {
			engine = nil
			r.Docker.Error = redact.Error(dErr)
			r.Errors = append(r.Errors, cannotRead("Docker", dErr))
		} else {
			r.Docker.Version, r.Docker.API, r.Docker.Seen = engine.Version, engine.APIVersion, len(engine.Containers)
			r.Docker.Proxy = engine.Proxy
			r.mountContainers = mappedMountContainers(services, m.Containers, engine)
		}
	}
	r.Errors = append(r.Errors, m.unused(services)...)
	r.Placements = Match(services, cluster, engine, m)
	return r
}

func cannotRead(name string, err error) string {
	return fmt.Sprintf("Queue Goblin cannot read %s: %s.", name, strings.TrimPrefix(redact.Error(err), name+": "))
}

// --- maps -----------------------------------------------------------------

// Maps are placements set by hand. Keys are service kinds. The value "none"
// says the app is not in that source, so Queue Goblin does not look for it there.
type Maps struct {
	Guests     map[string]string // "sonarr" to a VMID: "101"
	Containers map[string]string // "sonarr" to a container name or short id
}

// None is the map value that says an app is not in that source.
const None = "none"

// ParseGuestMap reads "sonarr=101,radarr=102".
func ParseGuestMap(s string) (map[string]string, error) {
	return parseMap("guest map", s, "a VMID", func(v string) bool {
		n, err := strconv.Atoi(v)
		return err == nil && n >= 100 && n <= 999999999 && strconv.Itoa(n) == v
	})
}

// ParseContainerMap reads "sonarr=media-sonarr-1,radarr=radarr".
func ParseContainerMap(s string) (map[string]string, error) {
	return parseMap("container map", s, "a container name", func(v string) bool {
		for i, r := range v {
			ok := r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || (i > 0 && strings.ContainsRune("_.-", r)))
			if !ok {
				return false
			}
		}
		return v != ""
	})
}

func parseMap(what, s, want string, valid func(string) bool) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		if !ok || k == "" || v == "" {
			return nil, fmt.Errorf("%s: %q is not app=value", what, clean(part, 40))
		}
		if strings.EqualFold(v, None) {
			v = None
		} else if !valid(v) {
			return nil, fmt.Errorf("%s: the value for %s must be %s or none", what, clean(k, 40), want)
		}
		if _, dup := out[k]; dup {
			return nil, fmt.Errorf("%s: %s is set twice", what, clean(k, 40))
		}
		out[k] = v
	}
	return out, nil
}

// unused names the map keys that are not a watched service, which is
// usually a typo.
func (m Maps) unused(services []Service) []string {
	watched := map[string]bool{}
	for _, s := range services {
		watched[strings.ToLower(strings.TrimSpace(s.Kind))] = true
	}
	var out []string
	for _, x := range []struct {
		what string
		m    map[string]string
	}{{"guest", m.Guests}, {"container", m.Containers}} {
		keys := make([]string, 0, len(x.m))
		for k := range x.m {
			if !watched[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = append(out, fmt.Sprintf("The %s map names %s, which Queue Goblin does not watch.", x.what, clean(k, 40)))
		}
	}
	return out
}

// --- small helpers --------------------------------------------------------

// clean drops control characters and clips s to n runes.
func clean(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// flexInt reads a number sent as a number, a string or null.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		*f = flexInt(n)
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = flexInt(v)
	return nil
}

// flexBool reads a flag sent as true/false, 1/0 (Proxmox's usual form), a
// string of either, or null.
type flexBool bool

func (f *flexBool) UnmarshalJSON(b []byte) error {
	switch strings.ToLower(strings.Trim(string(b), `"`)) {
	case "1", "true":
		*f = true
	case "0", "false", "", "null":
		*f = false
	default:
		return fmt.Errorf("not a flag: %s", clean(string(b), 20))
	}
	return nil
}
