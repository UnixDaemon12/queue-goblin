package profile

import (
	"fmt"
	"sort"
	"strings"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
)

// Finding is one profile setting that cannot work as intended. Status is
// fail (nothing can ever pass), warn (it works, but not as the setting
// suggests) or info (worth knowing).
type Finding struct {
	Service string `json:"service"`
	Profile string `json:"profile,omitempty"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
}

// Warn is the middle severity for findings.
const Warn = "warn"

// MaxScore is the highest custom format score any release could reach in
// the profile: every positive score added together. Formats often exclude
// each other, so the real maximum can be lower; a setting above this one
// is unreachable for certain.
func MaxScore(p arr.QualityProfile) int {
	total := 0
	for _, fi := range p.FormatItems {
		if fi.Score > 0 {
			total += fi.Score
		}
	}
	return total
}

// Audit checks one application's profiles for settings that can never
// work, using only the profiles and custom formats (no library read).
func Audit(service string, profiles []arr.QualityProfile, formats []arr.Format) []Finding {
	var out []Finding
	add := func(prof, status, format string, args ...any) {
		out = append(out, Finding{Service: service, Profile: prof, Status: status, Summary: fmt.Sprintf(format, args...)})
	}
	for _, p := range profiles {
		// The apps look only at the top-level item's flag: a quality in an
		// allowed group is allowed whatever its own flag says.
		anyAllowed := false
		for _, it := range p.Items {
			anyAllowed = anyAllowed || it.Allowed
		}
		if !anyAllowed {
			add(p.Name, Fail, "No quality is allowed, so nothing can ever be grabbed.")
			continue
		}
		if p.UpgradeAllowed {
			rank, name, found := p.CutoffRank()
			switch {
			case !found:
				add(p.Name, Warn, "The upgrade cutoff points at a quality the profile does not list.")
			case !p.Items[rank].Allowed:
				add(p.Name, Warn, "The upgrade cutoff, %s, is not an allowed quality, so files only stop upgrading once they pass it.", name)
			}
		}
		max := MaxScore(p)
		if p.MinFormatScore > max {
			add(p.Name, Fail, "The minimum custom format score (%d) is higher than every positive score added together (%d), so no release can pass.", p.MinFormatScore, max)
		}
		if p.UpgradeAllowed && p.CutoffFormatScore > max {
			add(p.Name, Warn, "The score cutoff (%d) is higher than every positive score added together (%d), so files never meet it and the search for better-scored releases never ends.", p.CutoffFormatScore, max)
		}
		if p.UpgradeAllowed && max > 0 && p.CutoffFormatScore <= p.MinFormatScore {
			add(p.Name, Note, "Same-quality upgrades for a better score never happen: every file that passes the minimum score (%d) already meets the score cutoff (%d).", p.MinFormatScore, p.CutoffFormatScore)
		}
	}
	if len(profiles) > 0 {
		var idle []string
		for _, f := range formats {
			if f.Renaming {
				continue // a zero-scored format can still name files
			}
			used := false
			for _, p := range profiles {
				if p.FormatScore(f.ID) != 0 {
					used = true
					break
				}
			}
			if !used {
				idle = append(idle, f.Name)
			}
		}
		if len(idle) > 0 {
			sort.Strings(idle)
			text := "%d custom formats score 0 in every profile and are not used in file names, so they change nothing: %s."
			if len(idle) == 1 {
				text = "%d custom format scores 0 in every profile and is not used in file names, so it changes nothing: %s."
			}
			add("", Note, text, len(idle), strings.Join(idle, ", "))
		}
	}
	return out
}

// Worst returns the most severe status among the findings, or ok.
func Worst(fs []Finding) string {
	order := map[string]int{Pass: 0, Note: 1, Warn: 3, Fail: 4}
	w := Pass
	for _, f := range fs {
		if order[f.Status] > order[w] {
			w = f.Status
		}
	}
	return w
}
