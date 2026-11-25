package vault

import "strings"

// Since the rename to Queue Goblin (1.0) settings are named QUEUE_GOBLIN_X,
// but settings.json keeps the names it has always held (GLUARR_X): the
// file's names are stored identifiers, like its format. A file written
// before the upgrade opens unchanged, and one written after it still opens
// in the release before it.
const (
	namePrefix   = "QUEUE_GOBLIN_"
	storedPrefix = "GLUARR_"
)

// toStored gives values under the names the file holds.
func toStored(values map[string]string) map[string]string {
	out := make(map[string]string, len(values))
	for name, v := range values {
		if rest, ok := strings.CutPrefix(name, namePrefix); ok {
			name = storedPrefix + rest
		}
		out[name] = v
	}
	return out
}

// fromStored gives the file's values under the setting names. It reports
// false when one setting is there under both names.
func fromStored(m map[string]string) (map[string]string, bool) {
	out := make(map[string]string, len(m))
	for name, v := range m {
		if rest, ok := strings.CutPrefix(name, storedPrefix); ok {
			name = namePrefix + rest
		}
		if _, dup := out[name]; dup {
			return nil, false
		}
		out[name] = v
	}
	return out, true
}
