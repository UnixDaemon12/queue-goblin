package hosts

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const dockerName = "Docker"

// DockerConfig is how to reach a Docker Engine API.
type DockerConfig struct {
	// Endpoint is unix:///var/run/docker.sock, tcp://host:2375,
	// http://host:2375 (a socket proxy) or https://host:port.
	Endpoint string
	// Project keeps only the containers of this compose project, when set.
	Project string
	// TLS applies to an https endpoint only.
	TLS TLS
}

// DockerClient reads one Docker Engine.
type DockerClient struct {
	w       web
	project string
	now     func() time.Time

	// The socket proxy self-test runs at the client's first read, then
	// again after recheckOK when every call was refused, or recheckSoon
	// when one was open or it could not tell, and at every read with a
	// Recheck context (Check now). A test cut short by the caller's
	// deadline is not kept. Settings that change build a new client, so
	// the test runs again.
	mu      sync.Mutex
	check   *ProxyCheck
	checked time.Time
}

var composeProject = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// NewDocker checks the config and builds a client.
func NewDocker(cfg DockerConfig) (*DockerClient, error) {
	bad := fmt.Errorf("%s: the endpoint must be unix:///path, tcp://host:port, http://host:port or https://host:port", dockerName)
	u, err := url.Parse(strings.TrimSpace(cfg.Endpoint))
	if err != nil {
		return nil, bad
	}
	if u.User != nil {
		return nil, fmt.Errorf("%s: the endpoint must not contain credentials", dockerName)
	}
	if cfg.TLS.set() && u.Scheme != "https" {
		return nil, fmt.Errorf("%s: a CA file or fingerprint needs an https endpoint", dockerName)
	}
	var tr *http.Transport
	switch u.Scheme {
	case "unix":
		sock := u.Path
		if u.Host != "" || !strings.HasPrefix(sock, "/") {
			return nil, fmt.Errorf("%s: a unix endpoint needs an absolute path, like unix:///var/run/docker.sock", dockerName)
		}
		tr = newTransport(nil)
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}
		// The host name is a placeholder: every call goes to the socket.
		u = &url.URL{Scheme: "http", Host: "localhost"}
	case "tcp", "http", "https":
		if u.Host == "" {
			return nil, bad
		}
		var tc *tls.Config
		if u.Scheme == "https" {
			if tc, err = cfg.TLS.config(dockerName); err != nil {
				return nil, err
			}
		} else {
			u.Scheme = "http"
		}
		tr = newTransport(tc)
		u.RawQuery, u.Fragment = "", ""
		u.Path = strings.TrimRight(u.Path, "/")
	default:
		return nil, bad
	}
	project := strings.TrimSpace(cfg.Project)
	if project != "" && !composeProject.MatchString(project) {
		return nil, fmt.Errorf("%s: a compose project name has only lower-case letters, digits, - and _", dockerName)
	}
	hints := map[int]string{
		http.StatusForbidden: "the call was refused; the socket proxy must allow GET /containers/json and /version",
	}
	return &DockerClient{w: newWeb(dockerName, u, tr, nil, hints), project: project, now: time.Now}, nil
}

// Engine is one read of Docker.
type Engine struct {
	Version    string      `json:"version"`
	APIVersion string      `json:"apiVersion"`
	Containers []Container `json:"containers"`
	// Proxy is the socket proxy self-test, nil when it did not run.
	Proxy *ProxyCheck `json:"proxy,omitempty"`
}

// Container is one container, as /containers/json lists it.
type Container struct {
	mountID, mountName string
	mounts             []mount
	ID                 string `json:"id"` // the first 12 characters
	Name               string `json:"name"`
	Image              string `json:"image"`
	State              string `json:"state"`  // running, exited, restarting, paused, created, dead, removing
	Status             string `json:"status"` // Docker's own words: "Up 3 hours (healthy)"
	Health             string `json:"health"` // healthy, unhealthy, starting or none
	Created            int64  `json:"created"`
	Uptime             int64  `json:"uptime,omitempty"`  // seconds, rounded as Docker words it
	Project            string `json:"project,omitempty"` // com.docker.compose.project
	Service            string `json:"service,omitempty"` // com.docker.compose.service
}

// dockerContainer is one entry of /containers/json. Only these fields are
// decoded; Labels keeps the two compose labels and drops the rest.
type dockerContainer struct {
	Mounts  json.RawMessage `json:"Mounts"`
	ID      string          `json:"Id"`
	Names   []string        `json:"Names"`
	Image   string          `json:"Image"`
	State   string          `json:"State"`
	Status  string          `json:"Status"`
	Created flexInt         `json:"Created"`
	Labels  struct {
		Project string `json:"com.docker.compose.project"`
		Service string `json:"com.docker.compose.service"`
	} `json:"Labels"`
}

// Read asks Docker for its version and every container, stopped ones too.
func (d *DockerClient) Read(ctx context.Context) (Engine, error) {
	var ver struct {
		Version    string `json:"Version"`
		APIVersion string `json:"ApiVersion"`
	}
	// A socket proxy may refuse /version; the list still says enough.
	if err := d.w.get(ctx, "/version", nil, &ver); err != nil && statusCode(err) != http.StatusForbidden {
		return Engine{}, err
	}
	q := url.Values{"all": {"1"}}
	if d.project != "" {
		f, _ := json.Marshal(map[string][]string{"label": {"com.docker.compose.project=" + d.project}})
		q.Set("filters", string(f))
	}
	var list []dockerContainer
	if err := d.w.get(ctx, "/containers/json", q, &list); err != nil {
		return Engine{}, err
	}
	e := Engine{Version: clean(ver.Version, 40), APIVersion: clean(ver.APIVersion, 16), Containers: []Container{}}
	for _, raw := range list {
		e.Containers = append(e.Containers, buildContainer(raw))
	}
	sort.SliceStable(e.Containers, func(i, j int) bool { return e.Containers[i].Name < e.Containers[j].Name })
	e.Proxy = d.proxyCheck(ctx)
	return e, nil
}

func buildContainer(r dockerContainer) Container {
	c := Container{ID: clean(r.ID, 64), Image: clean(r.Image, 200), Status: clean(r.Status, 80), Created: int64(r.Created),
		Project: clean(r.Labels.Project, 64), Service: clean(r.Labels.Service, 64)}
	if len(r.ID) == 64 && strings.Trim(r.ID, "0123456789abcdef") == "" {
		c.mountID = r.ID
	}
	if r.State == "running" {
		c.mounts = decodeMounts(r.Mounts)
	}
	if len(c.ID) > 12 {
		c.ID = c.ID[:12]
	}
	// A legacy link adds names like "/web/db"; the container's own name is
	// the one without a second slash.
	for _, n := range r.Names {
		n = strings.TrimPrefix(n, "/")
		if n != "" && !strings.Contains(n, "/") {
			if c.Name != "" {
				c.mountName = "" // multiple primary names cannot identify this container
				break
			}
			c.mountName = n
			c.Name = clean(n, 64)
		}
	}
	if c.Name == "" && len(r.Names) > 0 {
		c.Name = clean(r.Names[0][strings.LastIndex(r.Names[0], "/")+1:], 64)
	}
	if c.Name == "" {
		c.Name = c.ID
	}
	c.State = lower(r.State, "")
	if c.State == "" {
		c.State = stateFromStatus(c.Status)
	}
	c.Health = healthOf(c.Status)
	if c.State == "running" || c.State == "paused" {
		c.Uptime = upFor(c.Status)
	}
	return c
}

// healthOf reads the health check result from Docker's status text.
func healthOf(status string) string {
	switch {
	case strings.Contains(status, "(healthy)"):
		return "healthy"
	case strings.Contains(status, "(unhealthy)"):
		return "unhealthy"
	case strings.Contains(status, "(health: starting)"):
		return "starting"
	}
	return "none"
}

// stateFromStatus guesses the state from the status text, for engines that
// leave State out.
func stateFromStatus(status string) string {
	switch {
	case strings.HasSuffix(status, "(Paused)"):
		return "paused"
	case strings.HasPrefix(status, "Up "):
		return "running"
	case strings.HasPrefix(status, "Restarting"):
		return "restarting"
	case strings.HasPrefix(status, "Exited"):
		return "exited"
	case status == "Created":
		return "created"
	case status == "Dead":
		return "dead"
	case strings.HasPrefix(status, "Removal"):
		return "removing"
	}
	return "unknown"
}

var dockerUnits = map[string]int64{"second": 1, "minute": 60, "hour": 3600, "day": 86400, "week": 7 * 86400,
	"month": 30 * 86400, "year": 365 * 86400}

// upFor turns "Up 3 hours (healthy)" into seconds. Docker rounds, and so
// does this: "About an hour" is 3600.
func upFor(status string) int64 {
	s, ok := strings.CutPrefix(status, "Up ")
	if !ok {
		return 0
	}
	if i := strings.Index(s, " ("); i >= 0 {
		s = s[:i]
	}
	switch s {
	case "Less than a second":
		return 0
	case "About a minute":
		return 60
	case "About an hour":
		return 3600
	}
	num, unit, ok := strings.Cut(s, " ")
	n, err := strconv.ParseInt(num, 10, 64)
	if !ok || err != nil || n < 0 {
		return 0
	}
	return n * dockerUnits[strings.TrimSuffix(unit, "s")]
}

// exitCode reads the code from "Exited (137) 2 hours ago".
func exitCode(status string) (int, bool) {
	s, ok := strings.CutPrefix(status, "Exited (")
	if !ok {
		return 0, false
	}
	num, _, ok := strings.Cut(s, ")")
	n, err := strconv.Atoi(num)
	return n, ok && err == nil
}

func containerPlacement(s Service, c Container, how string) Placement {
	p := Placement{Service: s.Kind, Source: SourceDocker, Kind: KindContainer, ID: c.ID, Name: c.Name,
		State: c.State, Health: c.Health, Uptime: c.Uptime, Match: how}
	label := "Container " + c.Name
	switch c.State {
	case "running":
		switch c.Health {
		case "unhealthy":
			p.Status, p.Summary = Warn, label+" is unhealthy."
		case "starting":
			p.Status, p.Summary = Info, label+" is starting."
		case "healthy":
			p.Status, p.Summary = OK, label+" is running and healthy."
		default:
			p.Status, p.Summary = OK, label+" is running."
		}
	case "paused":
		p.Status, p.Summary = Warn, label+" is paused."
	case "restarting":
		p.Status, p.Summary = Fail, label+" keeps restarting."
	case "exited":
		p.Status, p.Summary = Fail, label+" has exited."
		if code, ok := exitCode(c.Status); ok {
			p.Summary = fmt.Sprintf("%s has exited (code %d).", label, code)
		}
	case "dead":
		p.Status, p.Summary = Fail, label+" is dead."
	case "created":
		p.Status, p.Summary = Fail, label+" was created but never started."
	case "removing":
		p.Status, p.Summary = Fail, label+" is being removed."
	default:
		p.Status, p.Summary = Unknown, fmt.Sprintf("Docker does not say how %s is.", "container "+c.Name)
	}
	return p
}

// --- socket proxy self-test -----------------------------------------------

// ProxyCheck says what the Docker endpoint lets Queue Goblin read beyond the two
// calls it needs. Queue Goblin finds out by asking about a container and an image
// that cannot exist, with GET only: a proxy that blocks a call refuses it,
// and an open call reaches the engine (Docker or Podman), which says it has
// no such container or image (see engineAnswer).
type ProxyCheck struct {
	Status string `json:"status"` // ok, warn or unknown
	// Open names the calls that reached Docker: inspect, logs, archive,
	// export, image inspect.
	Open []string `json:"open,omitempty"`
	// Raw is set when every call reached Docker: the Docker socket itself,
	// or a proxy that allows everything.
	Raw     bool   `json:"raw,omitempty"`
	Summary string `json:"summary"`
}

const (
	// recheckOK: a proxy that refused every call is tested again hourly,
	// so one that opens up later shows within the hour. The test is five
	// GETs that the proxy refuses without asking the engine; hourly keeps
	// them to 120 lines a day in the proxy's log.
	recheckOK = time.Hour
	// recheckSoon: an open call, or a test that could not tell, is tested
	// again after ten minutes, so a proxy that is fixed clears soon.
	recheckSoon = 10 * time.Minute
	// dockerAllow is what a socket proxy for Queue Goblin should allow.
	dockerAllow = "Allow only GET /containers/json and /version."
)

type dockerProbe struct {
	name string
	path string
	q    url.Values
}

// dockerProbes are the self-test calls, for one container and image id.
// Logs and archive carry the parameters Docker checks before it looks the
// container up; without them Docker answers 400 instead of 404.
func dockerProbes(id string) []dockerProbe {
	return []dockerProbe{
		{"inspect", "/containers/" + id + "/json", nil},
		{"logs", "/containers/" + id + "/logs", url.Values{"stdout": {"1"}}},
		{"archive", "/containers/" + id + "/archive", url.Values{"path": {"/"}}},
		{"export", "/containers/" + id + "/export", nil},
		{"image inspect", "/images/" + id + "/json", nil},
	}
}

// probeID makes an id that no container or image has: 256 random bits, in
// the shape of a real id so that a proxy rule treats it like one.
func probeID() string {
	b := make([]byte, 32)
	rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

type recheckKey struct{}

// Recheck marks a look the admin asked for (Check now): the socket proxy
// self-test runs again at it, however recent its last result, so a proxy
// just fixed stops warning at once.
func Recheck(ctx context.Context) context.Context {
	return context.WithValue(ctx, recheckKey{}, true)
}

// proxyCheck returns the cached self-test, running it when it is due.
func (d *DockerClient) proxyCheck(ctx context.Context) *ProxyCheck {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	if d.check != nil && ctx.Value(recheckKey{}) == nil {
		wait := recheckOK
		if d.check.Status != OK {
			wait = recheckSoon
		}
		if now.Sub(d.checked) < wait {
			return d.check.copy()
		}
	}
	c := d.selfTest(ctx)
	if ctx.Err() != nil {
		// Cut short by the caller's deadline: the answers that did not
		// come say nothing about the proxy. Keep what was known, and test
		// again at the next read.
		if d.check != nil {
			return d.check.copy()
		}
		return &ProxyCheck{Status: Unknown,
			Summary: "Queue Goblin ran out of time checking what your Docker socket proxy allows. It tries again at the next check."}
	}
	d.check, d.checked = &c, now
	return c.copy()
}

func (c ProxyCheck) copy() *ProxyCheck {
	c.Open = slices.Clone(c.Open)
	return &c
}

type probeResult int

const (
	probeRefused probeResult = iota
	probeOpen
	probeOdd // no answer, or one that says neither
)

// selfTest sends every probe once, all at once, and sums them up.
func (d *DockerClient) selfTest(ctx context.Context) ProxyCheck {
	probes := dockerProbes(probeID())
	results := make([]probeResult, len(probes))
	notes := make([]string, len(probes))
	var wg sync.WaitGroup
	for i, p := range probes {
		wg.Go(func() { results[i], notes[i] = d.probe(ctx, p.path, p.q) })
	}
	wg.Wait()
	var c ProxyCheck
	var odd []string
	for i, p := range probes {
		switch results[i] {
		case probeOpen:
			c.Open = append(c.Open, p.name)
		case probeOdd:
			odd = append(odd, p.name+": "+notes[i])
		}
	}
	switch {
	case len(c.Open) == len(probes):
		c.Status, c.Raw = Warn, true
		c.Summary = "Queue Goblin can read everything on this Docker endpoint: container settings, logs, files and images. " +
			"It looks like the Docker socket itself, which is root on its host. " +
			"Put a socket proxy in front of it (see docs/install.md). " + dockerAllow
	case len(c.Open) > 0:
		c.Status = Warn
		what := "container settings, logs or files"
		if slices.Equal(c.Open, []string{"image inspect"}) {
			what = "more than it needs"
		}
		c.Summary = fmt.Sprintf("Your Docker socket proxy lets Queue Goblin read %s (open: %s). %s",
			what, strings.Join(c.Open, ", "), dockerAllow)
	case len(odd) > 0:
		c.Status = Unknown
		c.Summary = fmt.Sprintf("Queue Goblin could not check what your Docker socket proxy allows (%s). It tries again in %d minutes.",
			strings.Join(odd, "; "), int(recheckSoon/time.Minute))
	default:
		c.Status = OK
		c.Summary = "The Docker endpoint refuses inspect, logs, archive, export and image inspect."
	}
	return c
}

// probe sends one self-test GET and says whether it reached the engine.
// Only a 404 or 500 answer is read, and only its first KiB, to find the
// engine's own words (see engineAnswer). Every other answer is closed unread,
// so even an open inspect call never hands Queue Goblin a container's settings.
func (d *DockerClient) probe(ctx context.Context, p string, q url.Values) (probeResult, string) {
	u := *d.w.base
	u.Path = d.w.base.Path + p
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return probeOdd, "cannot build the request"
	}
	req.Header.Set("Accept", "application/json")
	d.w.auth(req)
	start := time.Now()
	resp, err := d.w.hc.Do(req)
	d.w.trace(req, resp, err, start)
	if err != nil {
		return probeOdd, "no answer"
	}
	defer resp.Body.Close()
	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		return probeOpen, ""
	case code == http.StatusNotFound, code == http.StatusInternalServerError:
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
		if err != nil {
			// The engine's words may be in the part that never came.
			return probeOdd, "the answer was cut off"
		}
		switch {
		case engineAnswer(code, raw):
			return probeOpen, ""
		case code == http.StatusNotFound:
			// A 404 from anything but the engine's lookup: the call is
			// not there.
			return probeRefused, ""
		}
		return probeOdd, fmt.Sprintf("HTTP %d", code)
	case code == http.StatusUnauthorized, code == http.StatusForbidden, code == http.StatusMethodNotAllowed,
		code == http.StatusProxyAuthRequired:
		return probeRefused, ""
	default:
		return probeOdd, fmt.Sprintf("HTTP %d", code)
	}
}

// engineAnswer says whether a probe's 404 or 500 came from the engine itself,
// looking up the probe's id, rather than from a proxy in front of it.
func engineAnswer(code int, raw []byte) bool {
	if code == http.StatusNotFound {
		return noSuch(raw)
	}
	return podmanIDShape(raw)
}

// noSuch says whether a 404 body is the engine's answer for a container or
// image that does not exist, and not a proxy's or a missing route's:
//   - Docker: {"message":"No such container: <id>"} and {"message":"No such
//     image: sha256:<id>"}, or the same words as plain text from old
//     engines;
//   - Podman's Docker API: {"cause":"no such container","message":"no
//     container with name or ID \"<id>\" found: no such container",
//     "response":404} for inspect, logs, archive and export, and "failed to
//     find image <id>: <id>: No such image" for image inspect when
//     compat_api_enforce_docker_hub is off. Sources and the recorded answers
//     are kept with the tests (podmanNoSuchContainer).
//
// Docker puts the words first, Podman last, after the error it wraps.
func noSuch(raw []byte) bool {
	msg := string(raw)
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &m) == nil {
		msg = m.Message
	}
	msg = strings.ToLower(strings.TrimSpace(msg))
	for _, what := range []string{"no such container", "no such image"} {
		if msg == what || strings.HasPrefix(msg, what+":") || strings.HasSuffix(msg, ": "+what) {
			return true
		}
	}
	return false
}

// podmanIDShape says whether a 500 is Podman's image inspect refusing the
// probe's 64-hex id while it normalizes the name, which it does when
// compat_api_enforce_docker_hub is on (the default): {"cause":…,"message":
// "normalizing image: … invalid repository name (<id>), cannot specify
// 64-byte hexadecimal strings","response":500}. Only Podman's image handler
// says this, and it answers an image that exists, so the call is open.
func podmanIDShape(raw []byte) bool {
	var m struct {
		Message  string `json:"message"`
		Response int    `json:"response"`
	}
	return json.Unmarshal(raw, &m) == nil && m.Response == http.StatusInternalServerError &&
		strings.HasPrefix(m.Message, "normalizing image: ") &&
		strings.HasSuffix(m.Message, "), cannot specify 64-byte hexadecimal strings")
}
