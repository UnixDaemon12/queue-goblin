package homelab

// ReadEnum gives a vocabulary value's reading: the value itself when the
// rev-1 vocabulary holds it, else that vocabulary's safe reading. known
// is false for a value outside the vocabulary (counted unknown), and for
// an enum this function does not know.
func ReadEnum(enum, v string) (reading string, known bool) {
	pick := func(m map[string]bool, unknown string) (string, bool) {
		if m[v] {
			return v, true
		}
		return unknown, false
	}
	switch enum {
	case "kind":
		if KindDenied(v) {
			return "denied", true
		}
		if KnownKind(v) {
			return v, true
		}
		return "unknown", false
	case "rel":
		if KnownRel(v) {
			return v, true
		}
		return "unknown", false
	case "need":
		return pick(needs, "hard")
	case "confidence":
		if KnownConfidence(v) {
			return v, true
		}
		return "inferred", false
	case "status":
		s, ok := ReadStatus(v)
		return s.String(), ok
	case "effect":
		return pick(effects, "unknown")
	case "event-type":
		return pick(eventTypes, "unknown")
	case "event-state":
		return pick(eventStates, "unknown")
	case "family":
		f := CodeFamily(v)
		return f, f != "unknown"
	case "dir":
		return pick(dirs, "unknown")
	case "mode":
		return pick(modes, "unknown")
	case "firm":
		return pick(firms, "")
	case "run":
		return pick(runs, "unknown")
	case "app":
		return ReadApp(v)
	case "count-key-display":
		if countKeys[v] {
			return "shown", true
		}
		return "hidden", true
	}
	return "", false
}

// EffectiveNeed gives the need an edge of rel has when its evidence says
// need ("" when absent): "" when the relation carries no need, the
// relation's default when absent, and hard for a value outside the
// vocabulary.
func EffectiveNeed(rel, need string) string {
	def, ok := relNeed[rel]
	if !ok || def == "" {
		return ""
	}
	if rel == "runs-on" || rel == "served-by" || rel == "proxies-to" {
		return "hard"
	}
	if need == "" {
		return def
	}
	if needs[need] {
		return need
	}
	return "hard"
}
