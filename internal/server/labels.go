package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sync"

	"github.com/UnixDaemon12/queue-goblin/internal/hosts"
)

// What /metrics may name (decision D7: minimal by default, richer opt-in).
//
// Every label value /metrics writes comes from one of three places:
//
//   - Queue Goblin's own words: app kinds ("sonarr", "qbittorrent"), status
//     words, stuck causes, request stages and states, item kinds, and
//     Queue Goblin's own version. These name nothing and are always shown.
//   - Names that people or the apps chose: root folder paths and mounts,
//     indexer names, outside sites' host names, the names people give their
//     apps in Prowlarr ("Sonarr 4K", or the host it runs on) and their
//     download clients in Sonarr and Radarr. These can name media or
//     infrastructure. With minimal labels (the default) each becomes a
//     stable opaque ID: "id-" and the first 12 hex characters of
//     HMAC-SHA256(per-install key, label name + ":" + value).
//   - Versions the apps report: shown when they look like a version, an ID
//     otherwise.
//
// A label that holds an app kind is shown only when its value is one of
// Queue Goblin's own kind words, exactly; any other value there is a name someone
// chose and becomes an ID. Full labels (QUEUE_GOBLIN_METRICS_LABELS=full) show
// every value as it is, as Queue Goblin did before label modes existed.

// MetricLabels says how /metrics writes label values that can name media
// or infrastructure. The zero value is minimal labels with a key made for
// this process only; queue-goblin serve sets Key from metrics-labels.key so the
// IDs stay the same across restarts.
type MetricLabels struct {
	// Full shows every label value as it is (QUEUE_GOBLIN_METRICS_LABELS=full).
	Full bool
	// Key makes the IDs that minimal labels show.
	Key LabelKey
}

// LabelKey is the per-install key behind minimal label IDs. It never
// prints: String, GoString, Format, MarshalJSON and MarshalText give
// "[hidden]", and the key itself is held only inside a function, which fmt
// and reflection print as an address even in a struct field they cannot
// call methods on. The zero LabelKey is no key; minimal labels then use a
// key made for this process.
type LabelKey struct {
	id func(label, value string) string
}

// newLabelKey makes a LabelKey from raw, which must be 32 bytes; raw is
// copied.
func newLabelKey(raw []byte) LabelKey {
	var k [32]byte
	copy(k[:], raw)
	return LabelKey{id: func(label, value string) string {
		m := hmac.New(sha256.New, k[:])
		m.Write([]byte(label + ":" + value))
		return "id-" + hex.EncodeToString(m.Sum(nil))[:12]
	}}
}

// hiddenKey is what a LabelKey prints as.
const hiddenKey = "[hidden]"

// String gives "[hidden]".
func (LabelKey) String() string { return hiddenKey }

// GoString gives "[hidden]".
func (LabelKey) GoString() string { return hiddenKey }

// Format gives "[hidden]" for every verb and flag.
func (LabelKey) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, hiddenKey) }

// MarshalJSON gives the JSON string "[hidden]".
func (LabelKey) MarshalJSON() ([]byte, error) { return []byte(`"` + hiddenKey + `"`), nil }

// MarshalText gives "[hidden]".
func (LabelKey) MarshalText() ([]byte, error) { return []byte(hiddenKey), nil }

// processKey is the key minimal labels use when none was given: random,
// and the same for the life of the process.
var processKey = sync.OnceValue(func() LabelKey {
	raw := make([]byte, 32)
	defer clear(raw)
	_, _ = rand.Read(raw) // never fails: crypto/rand crashes the program instead
	return newLabelKey(raw)
})

// kindWords are the values a kind label shows as they are: Queue Goblin's own
// names for the apps (kindNames), the apps Prowlarr can sync to, the two
// fixed link ends that are not apps, and the two host sources.
var kindWords = func() map[string]bool {
	m := map[string]bool{
		"download clients": true, "apps": true,
		"readarr": true, "whisparr": true, "mylar": true, "lazylibrarian": true,
		hosts.SourceProxmox: true, hosts.SourceDocker: true,
	}
	for k := range kindNames {
		m[k] = true
	}
	return m
}()

// labeler writes label values for one /metrics response.
type labeler struct {
	full bool
	key  LabelKey
}

func (ml MetricLabels) labeler() labeler {
	l := labeler{full: ml.Full, key: ml.Key}
	if l.key.id == nil {
		l.key = processKey()
	}
	return l
}

// kind writes a label that holds an app kind: as it is when it is one of
// Queue Goblin's kind words, an ID otherwise.
func (l labeler) kind(label, value string) string {
	if l.full || kindWords[value] {
		return labelValue(value)
	}
	return l.id(label, value)
}

// name writes a label that holds a name people or the apps chose (a path,
// a mount, an indexer): an ID unless labels are full.
func (l labeler) name(label, value string) string {
	if l.full {
		return labelValue(value)
	}
	return l.id(label, value)
}

// version writes a version an app reported: as it is when it looks like a
// version, an ID otherwise.
func (l labeler) version(label, value string) string {
	if l.full || versionLike(value) {
		return labelValue(value)
	}
	return l.id(label, value)
}

// id is the opaque ID for a value: "id-" and the first 12 hex characters
// of HMAC-SHA256 under the key, over the label name, ":" and the value.
// The label name keeps the IDs of one value under two labels apart.
func (l labeler) id(label, value string) string { return l.key.id(label, value) }

// versionLike accepts what apps report as versions ("4.0.9.2244",
// "1.2.3-beta+5"): a digit, then at most 63 letters, digits, dots, plus
// signs, underscores and hyphens.
func versionLike(v string) bool {
	if v == "" || len(v) > 64 || v[0] < '0' || v[0] > '9' {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '.' || c == '+' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
