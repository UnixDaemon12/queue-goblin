package hosts

import (
	"bytes"
	"encoding/json"
	"path"
	"strings"
	"unicode"
)

// Only a single engine read and explicit container mappings can establish
// provenance. Display names, image guesses and abbreviated display IDs cannot.
type mount struct{ Type, Source, Destination string }

func validMountPath(s string) bool {
	return len(s) <= 4096 && strings.HasPrefix(s, "/") && path.Clean(s) == s &&
		!strings.ContainsAny(s, "\\\uFFFD") && strings.IndexFunc(s, unicode.IsControl) < 0
}

func decodeMounts(raw json.RawMessage) []mount {
	if len(raw) == 0 || len(raw) > 64<<10 {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, _ := d.Token(); tok != json.Delim('[') {
		return nil
	}
	var result []mount
	seen := map[string]bool{}
	for d.More() {
		var m mount
		if len(result) == 64 || d.Decode(&m) != nil || !validMountPath(m.Destination) || seen[m.Destination] {
			return nil
		}
		seen[m.Destination] = true
		result = append(result, m)
	}
	return result
}

// containing selects the deepest component-boundary mount, including mounts
// with unsupported storage types so they cannot expose a parent as evidence.
func containing(ms []mount, folder string) (mount, bool) {
	var best mount
	if !validMountPath(folder) {
		return best, false
	}
	for _, m := range ms {
		if suffix, ok := strings.CutPrefix(folder, m.Destination); ok && len(m.Destination) > len(best.Destination) && (suffix == "" || suffix[0] == '/' || m.Destination == "/") {
			best = m
		}
	}
	return best, (best.Type == "bind" || best.Type == "volume") && validMountPath(best.Source)
}

// MountEvidence holds the explicitly mapped containers from one engine read.
type MountEvidence struct{ containers map[string]*Container }

// TakeMountEvidence detaches the private sources before snapshot publication.
func (r *Report) TakeMountEvidence() MountEvidence {
	e := MountEvidence{r.mountContainers}
	r.mountContainers = nil
	return e
}

// Compare reports source agreement only. Separate source strings can share a filesystem.
func (e MountEvidence) Compare(app, client, remote, local string, roots []string) string {
	a, c := e.containers[app], e.containers[client]
	if a == nil || c == nil || a == c || (a.mountID != "" && a.mountID == c.mountID) {
		return "unknown"
	}
	from, ok := containing(c.mounts, remote)
	to, found := containing(a.mounts, local)
	if !ok || !found {
		return "unknown"
	}
	if path.Join(from.Source, strings.TrimPrefix(remote, from.Destination)) != path.Join(to.Source, strings.TrimPrefix(local, to.Destination)) {
		return "handoff-conflict"
	}
	if from.Source != to.Source || from.Type != to.Type || len(roots) == 0 || len(roots) > 64 {
		return "unknown"
	}
	incomplete := false
	verdict := ""
	for _, root := range roots {
		m, ok := containing(a.mounts, root)
		if !ok {
			incomplete = true
			continue
		}
		v := "split"
		if m.Source == to.Source {
			if m.Type != to.Type {
				return "conflict"
			}
			v = "same"
		}
		if verdict != "" && verdict != v {
			return "conflict"
		}
		verdict = v
	}
	if incomplete {
		return "unknown"
	}
	return verdict
}

// Select on the original exact name or ID. A non-unique selector is unusable.
func mappedMountContainers(services []Service, selectors map[string]string, e *Engine) map[string]*Container {
	var out map[string]*Container
	for _, s := range services {
		id := selectors[s.Kind]
		if id == "" || id == None {
			continue
		}
		var match *Container
		for i := range e.Containers {
			c := &e.Containers[i]
			if id != c.mountName && id != c.mountID && !(len(id) == 12 && strings.HasPrefix(c.mountID, id)) {
				continue
			}
			if match != nil {
				match = nil
				break
			}
			match = c
		}
		if match != nil && match.State == "running" && len(match.mounts) != 0 {
			if out == nil {
				out = make(map[string]*Container)
			}
			out[s.Kind] = match
		}
	}
	return out
}
