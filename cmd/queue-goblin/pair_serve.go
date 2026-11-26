package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
	"github.com/UnixDaemon12/queue-goblin/internal/kit"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/server"
	"github.com/UnixDaemon12/queue-goblin/internal/suite/provider"
	"github.com/UnixDaemon12/queue-goblin/internal/suite/store"
	"github.com/UnixDaemon12/queue-goblin/internal/suite/views"
	"github.com/UnixDaemon12/queue-goblin/internal/vault"
)

// Pairing with the suite's other tools (homelab/1), serve's side:
// the provider on its sealed records file in the data directory, its
// audit, QUEUE_GOBLIN_ALLOWED_HOSTS, and the admin socket the CLI uses
// (pair_socket.go). Pairing is off, and Queue Goblin runs on without suite
// links, when there is no usable master key, when the master key file sits
// inside the data directory (6.7: a backup would hold both), or when the
// records do not read back; the pairing pages then say why, and the log
// says it once at start. A setting Queue Goblin cannot read stops the start, so
// a typo never quietly changes what pairing allows.

// suitePeer is the admin socket's peer check: the platform's
// (platformPeer); tests set their own.
var suitePeer = platformPeer

// suiteWiring is what serve keeps of pairing.
type suiteWiring struct {
	p    *provider.Provider // nil: pairing is off
	log  *server.SuiteLog
	off  string // why pairing is off, for the pages; "" when on
	sock *adminSocket
	// views serves the homelab/1 graph and events views to granted pairs
	// (nil: not offered, as while pairing is off or its key file does not
	// load); observe feeds it each published look.
	views *views.Server
	// closed: close has run (serve's finish, then its deferred call).
	closed atomic.Bool
}

// Fixed texts for pairing being off (the pages show them, the log too).
// Each is one short line; the pages fold away why (pairing spec 13.8).
const (
	suiteOffNoKey   = "Pairing is off: Queue Goblin has no master key file (QUEUE_GOBLIN_MASTER_KEY_FILE)."
	suiteOffInside  = "Pairing is off: the master key file is inside the data directory. Move it out, then restart."
	suiteOffBadKey  = "Pairing is off: Queue Goblin cannot use its master key. See the log at start."
	suiteOffRecords = "Pairing is off: the pairing records do not open. See the log at start."
)

// startSuite builds pairing for serve: QUEUE_GOBLIN_ALLOWED_HOSTS (a bad value
// stops the start), the journal as the audit's durable home (jr, nil for
// none), then the master key's place and bytes, the records
// file and the provider. Anything that turns pairing off is logged once
// and kept for the pages; it never stops Queue Goblin.
func startSuite(getenv func(string) string, dir string, certs *certReloader, lockdown bool, proxies []netip.Prefix,
	logf func(level, format string, args ...any), jr *journal.Journal) (*suiteWiring, error) {
	allowed, err := allowedHosts(getenv("QUEUE_GOBLIN_ALLOWED_HOSTS"))
	if err != nil {
		return nil, err
	}
	sw := &suiteWiring{log: server.NewSuiteLog(logf, time.Now)}
	// P7: the audit records' durable home is the journal, from before the
	// provider's first record; Needs you and its dismissal come back from it.
	sw.log.UseJournal(jr)
	off := func(why string) (*suiteWiring, error) {
		sw.off = why
		logf("warn", "%s", why)
		return sw, nil
	}
	keyPath, err := suiteKeyPath(getenv)
	if err != nil {
		return off(suiteOffNoKey)
	}
	place := store.Place{KeyFile: keyPath, DataDir: dir}
	if err := store.CheckPlace(place); errors.Is(err, store.ErrKeyInsideData) {
		return off(suiteOffInside)
	} else if err != nil {
		return off(suiteOffBadKey)
	}
	master, err := masterKeyBytes(keyPath)
	if err != nil {
		logf("error", "pairing: %v", err)
		return off(suiteOffBadKey)
	}
	st, err := store.Open(filepath.Join(dir, store.FileName), master, place)
	clear(master)
	if err != nil {
		logf("error", "pairing: %s", redact.Error(err))
		return off(suiteOffRecords)
	}
	cfg := provider.Config{Store: st, Name: "Queue Goblin", Software: suiteSoftware, Version: suiteVersion(version), Allowed: allowed,
		TrustedProxies: proxies, Lockdown: lockdown, Audit: sw.log, Health: "/healthz"} // the descriptor's data-free probe (6.4)
	// The homelab/1 views (graph=1, events=1), on their own per-install
	// key file in the data directory; a key file that does not load leaves
	// them not offered, never pairing off.
	var vs *views.Server
	if raw, err := server.LoadSuiteViewsKey(dir); err != nil {
		logf("warn", "pairing: the graph and events views are not offered: %s", redact.Error(err))
	} else {
		// H28: the graph withheld (over its cap, or failing its
		// self-test) is journalled once per condition.
		vs, err = views.New(views.Config{Secret: hidden.New(string(raw)), Withheld: sw.log.GraphWithheld})
		clear(raw)
		if err == nil {
			cfg.Offered, cfg.Views = provider.HomelabViews(vs)
		}
	}
	if certs != nil {
		cfg.ServedSPKI = certs.spki
	}
	p, err := provider.New(cfg)
	if err != nil {
		logf("error", "pairing: %s", redact.Error(err))
		return off(suiteOffRecords)
	}
	sw.p, sw.views = p, vs
	if sw.views != nil {
		logf("info", "pairing: offers the graph and events views (homelab/1) to tools granted them")
	}
	sock, err := openAdminSocket(socketDir(getenv), dir, p, suitePeer, logf)
	switch {
	case err == nil:
		sw.sock = sock
		logf("info", "admin socket listening for queue-goblin pairs (in %s)", filepath.Dir(sock.path))
	case suitePeer == nil:
		logf("info", "%v", err)
	default:
		logf("warn", "%v", err)
	}
	if len(allowed) > 0 {
		logf("info", "pairing: windows open only for %s (QUEUE_GOBLIN_ALLOWED_HOSTS)", strings.Join(p.Addresses(), ", "))
	}
	return sw, nil
}

// observe feeds a published look to the views (no call of its own: the
// snapshot and the configured addresses only). Nothing while the views
// are not offered.
func (sw *suiteWiring) observe(snap *server.Snapshot, svc *services) {
	if sw == nil || sw.views == nil || snap == nil {
		return
	}
	sw.views.Observe(server.SuiteViewInput(snap, suiteEndpoints(svc), time.Now()))
}

// suiteEndpoints are the configured apps and clients, host and port only
// (server.SuiteEndpointOf), read from the clients the look used: their
// settings, never a call.
func suiteEndpoints(svc *services) []server.SuiteEndpoint {
	if svc == nil || svc.st == nil {
		return nil
	}
	var out []server.SuiteEndpoint
	for _, c := range svc.st.clients {
		out = append(out, server.SuiteEndpointOf(server.EndpointArr, string(c.Flavor()), c.URL()))
	}
	for _, c := range svc.st.dlClients {
		out = append(out, server.SuiteEndpointOf(server.EndpointClient, string(c.Kind()), c.URL()))
	}
	for _, c := range svc.st.appClients {
		out = append(out, server.SuiteEndpointOf(server.EndpointApp, string(c.Kind()), c.URL()))
	}
	return out
}

// close stops the admin socket and waits for the audit records queued so
// far (provider.FlushAudit). Only the first call does anything; a second
// returns at once.
func (sw *suiteWiring) close() {
	if sw == nil || !sw.closed.CompareAndSwap(false, true) {
		return
	}
	if sw.sock != nil {
		sw.sock.close()
	}
	if sw.p != nil {
		sw.p.FlushAudit()
	}
}

// allowedHosts reads QUEUE_GOBLIN_ALLOWED_HOSTS: addresses the other tools use
// to reach Queue Goblin, scheme://host[:port] each, comma-separated. A window
// opens only for one of them, exactly (pairing spec 2). Unset is no
// list. An empty item, or one that is not an http:// or https:// address
// with a host and an optional port and nothing else, stops the start; the
// error names the item's position, never its text.
func allowedHosts(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out []string
	for i, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		scheme, rest, ok := strings.Cut(item, "://")
		if ok {
			_, err := kit.NormalizeAuthority(scheme, rest)
			ok = err == nil
		}
		if !ok {
			return nil, fmt.Errorf("QUEUE_GOBLIN_ALLOWED_HOSTS: item %d is not an address such as https://queue-goblin.example.com or https://queue-goblin.example.com:8484", i+1)
		}
		out = append(out, item)
	}
	return out, nil
}

// suiteKeyPath is the master key file's path, as openVaultKey reads it.
func suiteKeyPath(getenv func(string) string) (string, error) {
	path := getenv("QUEUE_GOBLIN_MASTER_KEY_FILE")
	if path == "" || vault.IsKeyText(path) {
		return "", errors.New("no master key file")
	}
	return credentialPath(getenv, "QUEUE_GOBLIN_MASTER_KEY", path)
}

// maxSuiteKeyFile is the most a master key file may hold, as the vault
// reads it.
// suiteSoftware is the software name Queue Goblin gives paired tools. It
// is a wire value pinned by the homelab/1 pairing spec and its vectors, so
// it stays "gluarr" after the rename (a test guards it).
const suiteSoftware = "gluarr"

const maxSuiteKeyFile = 4 << 10

// masterKeyBytes is the master key's 32 bytes, for the pairing records and
// identity seals (6.7). The vault reads the file first and judges it (its
// mode, its form, a key of all zeros); the bytes read here must then be
// that very key (vault.Mark), so pairing never seals under another one. The
// file is never made here. The caller clears the bytes.
func masterKeyBytes(path string) ([]byte, error) {
	_, mark, _, err := vault.LoadKeyFile(path, false)
	if err != nil {
		return nil, errors.New("the master key file does not load")
	}
	text, _, err := readRegular(path, maxSuiteKeyFile)
	if err != nil {
		return nil, errors.New("the master key file cannot be read")
	}
	defer clear(text)
	raw, ok := keyFileBytes(text)
	if !ok || !mark.Matches(string(text)) {
		clear(raw)
		return nil, errors.New("the master key file changed while Queue Goblin read it; start Queue Goblin again")
	}
	return raw, nil
}

// keyFileBytes is the 32 bytes a key file holds: exactly 44 characters of
// standard base64 or 64 of hex, after an optional UTF-8 byte order mark
// and surrounding ASCII white space, as the vault reads it.
func keyFileBytes(b []byte) ([]byte, bool) {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	b = bytes.Trim(b, " \t\r\n\v\f")
	switch len(b) {
	case 44:
		raw := make([]byte, base64.StdEncoding.DecodedLen(len(b)))
		n, err := base64.StdEncoding.Strict().Decode(raw, b)
		if err != nil || n != 32 {
			clear(raw)
			return nil, false
		}
		return raw[:32], true
	case 64:
		raw := make([]byte, 32)
		if _, err := hex.Decode(raw, b); err != nil {
			clear(raw)
			return nil, false
		}
		return raw, true
	}
	return nil, false
}

// suiteVersion is the version box_p carries (3.4): printable text of at
// most 32 bytes, or "unknown".
func suiteVersion(v string) string {
	if v == "" || len(v) > kit.MaxSoftware || !utf8.ValidString(v) {
		return "unknown"
	}
	for _, r := range v {
		if !unicode.IsPrint(r) {
			return "unknown"
		}
	}
	return v
}

// spki is the TLS identity of the certificate Queue Goblin serves (3.5): one
// certificate for every name, so serverName does not change it.
func (c *certReloader) spki(string) (kit.TLSIdentity, bool) {
	cert := c.cert.Load()
	if cert == nil || len(cert.Certificate) == 0 {
		return kit.TLSIdentity{}, false
	}
	return spkiOf(cert)
}

func spkiOf(cert *tls.Certificate) (kit.TLSIdentity, bool) {
	leaf := cert.Leaf
	if leaf == nil {
		var err error
		if leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return kit.TLSIdentity{}, false
		}
	}
	return kit.TLSOfCert(leaf), true
}
