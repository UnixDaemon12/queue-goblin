// Package redact removes secrets from text that came from another service
// (log lines, exception messages, URLs) before Queue Goblin shows or stores it.
//
// It is deliberately blunt: every URL (any scheme, also JSON-escaped) loses
// its query string, fragment, user name and password, long letter-and-digit
// path parts (tracker passkeys), long hex runs (API keys, tokens, hashes)
// and long random-looking base64 runs (keys, session tokens) are replaced,
// and bearer tokens, Authorization and Cookie headers and key=value secrets
// are masked. Host names, paths and names (snake_case, kebab-case, release
// names) stay, because they are the evidence a diagnosis needs.
package redact

import (
	"regexp"
	"strings"
)

// quoted is a quoted value with backslash escapes. One with no closing
// quote runs to the end of the line.
const quoted = `"(?:[^"\\\n]|\\.)*\\?(?:"|$)|'(?:[^'\\\n]|\\.)*\\?(?:'|$)`

// secretName is a name whose value is secret: it ends in one of these
// words, with any prefix (access_token, x-api-key).
const secretName = `[\w-]*?(?:key|token|password|passwd|pass|secret|cookie|auth|sid|session[_-]?id|credentials?)`

// kvPattern is kvRE's pattern.
const kvPattern = `\b(` + secretName + `)("?\s*[=:]\s*)(?:(` + quoted + `)([^\s&,;"'\])}]*)|[^\s&,;"'\])}]+)`

var (
	// A URL runs to the next space, quote, angle bracket or "]". Its path
	// may hold parentheses (Sonarr writes "/(removed)" into paths and
	// "apikey=(removed)" into queries), so they are kept, and only an
	// unbalanced closing one at the end is left to the message. JSON writes
	// "https:\/\/host"; a magnet link has only a query. A scheme can be
	// "***": the bearer rule masks a credential glued to a URL
	// ("Bearer token+ws://user:password@host") before URLs are cleaned.
	urlRE    = regexp.MustCompile(`(?i)(?:\b(?:[a-z][a-z0-9+.-]*:(?://|\\/\\/)|magnet:\?)|\*\*\*:(?://|\\/\\/|\?))[^\s"'<>\]]+`)
	schemeRE = regexp.MustCompile(`(?i)(?:\b(?:[a-z][a-z0-9+.-]*:(?://|\\/\\/)|magnet:\?)|\*\*\*:(?://|\\/\\/|\?))`)
	hexRE    = regexp.MustCompile(`(?i)\b[0-9a-f]{24,}\b`)
	bearerRE = regexp.MustCompile(`(?i)\b(bearer|basic)\s+([A-Za-z0-9._~+/=-]+)`)
	// schemeEndRE is "Bearer" or "Basic" at the end of a masked text;
	// credRE the credential that follows it.
	schemeEndRE = regexp.MustCompile(`(?i)\b(bearer|basic)\z`)
	credRE      = regexp.MustCompile(`\A\s+([A-Za-z0-9._~+/=-]+)`)
	// The whole value of an Authorization or Cookie header is secret. A
	// known scheme word stays, as evidence.
	authRE   = regexp.MustCompile(`(?im)\b((?:proxy-)?authorization"?[ \t]*[=:][ \t]*"?)((?:bearer|basic|token|apikey|api-key|digest|negotiate|ntlm|mediabrowser|key)[ \t]+)?([^\r\n"]+)`)
	cookieRE = regexp.MustCompile(`(?im)\b((?:set-)?cookie"?[ \t]*[=:][ \t]*"?)([^\r\n"]+)`)
	// The name may have a prefix (access_token, x-api-key), may be quoted
	// as in JSON ("password":), and the value may be quoted too. Anything
	// glued to a quoted value goes with it (see named). Groups: 1 the name,
	// 2 the separator, 3 a quoted value, 4 what is glued to it.
	kvRE = regexp.MustCompile(`(?im)` + kvPattern)
	// kvAtRE is kvRE at the start of a text only.
	kvAtRE = regexp.MustCompile(`(?im)\A` + kvPattern)
	// nameSepRE is a secret name with its separator, as in kvRE; sepRE is
	// such a separator at the start of a text.
	nameSepRE = regexp.MustCompile(`(?i)\b` + secretName + `"?\s*[=:]`)
	sepRE     = regexp.MustCompile(`\A"?\s*[=:]`)
	// A run of 40 or more characters from either base64 alphabet, standard
	// ("+" and "/") or URL-safe ("-" and "_"), with its padding; base64Key
	// decides. It never starts with "/", so an absolute path keeps its
	// first "/".
	b64RE = regexp.MustCompile(`[A-Za-z0-9+_-][A-Za-z0-9+/_-]{39,}={0,2}`)
)

// Text returns s with secrets removed. Control characters are not touched;
// callers that print to a terminal still need trace.Clean.
//
// One pass of the rules can leave what a second pass would mask, because a
// mask changes what its neighbours look like to the next rule. So Text
// repeats the pass until the text stops changing, and Text(Text(s)) ==
// Text(s). A text with nothing to mask costs one pass, one with a secret
// usually two. A text that still changes after maxPasses passes is withheld
// whole, since a later pass might have masked more of it.
func Text(s string) string {
	out, _ := settle(s, pass)
	return out
}

// Error returns err's text with secrets removed (Text), or "" for nil. Use
// it wherever an error's text goes to a page, an answer, a metric, an
// alert, the journal, a log or the terminal.
func Error(err error) string {
	if err == nil {
		return ""
	}
	return Text(err.Error())
}

// maxPasses bounds Text. Generated test lines settle within three passes.
const maxPasses = 6

// withheld stands for a text whose redaction did not settle, in words an
// operator reading the log understands. No rule changes it, so Text stays
// idempotent.
const withheld = "[text hidden: it may hold a secret]"

// settle applies step until the text stops changing and returns the text
// and the number of passes, the last (unchanging) one included. After
// maxPasses passes that all changed it, it returns withheld.
func settle(s string, step func(string) string) (string, int) {
	for n := 1; n <= maxPasses; n++ {
		next := step(s)
		if next == s {
			return s, n
		}
		s = next
	}
	return withheld, maxPasses + 1
}

// pass applies every rule once.
//
// Headers come first, as the word after "Bearer" can be a header's name
// ("bearer Cookie: a=b; x=y"). Bearer and Basic credentials come before
// URLs are cleaned: "Bearer" can end a URL's query ("?page=1,Bearer x"),
// which goes with the query. A credential that is a URL's scheme
// ("Bearer token+ws://user:password@host") leaves "***" as the scheme,
// which urlRE still reads as one. Named secrets are masked before URLs
// are cleaned too. A URL's query can end in a secret's name whose value
// comes after a space. And masking can remove a character that ends a URL
// ("key=<x"); the URL must then be judged on what is left, the same way a
// second pass would.
func pass(s string) string {
	s = authRE.ReplaceAllString(s, "$1$2***")
	s = cookieRE.ReplaceAllString(s, "$1***")
	s = bearers(s)
	s = named(s)
	s = urlRE.ReplaceAllStringFunc(s, cleanURL)
	s = b64RE.ReplaceAllStringFunc(s, func(m string) string {
		if base64Key(m) {
			return "[base64]"
		}
		return m
	})
	s = hexRE.ReplaceAllString(s, "[hex]")
	return s
}

// named masks the value of each secret-named field (kvRE). What is glued
// to a quoted value goes with it ('abc'TAIL), and so does the value of a
// secret's name the masked text ends with (see mask).
func named(s string) string {
	var b strings.Builder
	for {
		m := kvRE.FindStringSubmatchIndex(s)
		if m == nil {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:m[5]])
		s = s[mask(&b, s, m[5], m[1]):]
	}
}

// mask writes "***" for s[from:to] and returns where the masking ends. A
// masked text can end in something whose secret comes after it: another
// secret's name (in `pass=" {"password":"x"}` the quote opens a JSON
// object, and in "pass= X-Api-Key: x" or "Basic X-Api-Key: x" a header
// follows), or "Bearer" or "Basic" ("token=Bearer x"). Then that secret is
// masked too, and what is between stays. Which is the name and which the
// secret is not always clear ("key: an-api-key : x"), so the masked text
// is never given back (A5 fuzzing, 2026-11-12).
func mask(b *strings.Builder, s string, from, to int) int {
	for {
		b.WriteString("***")
		next, end := following(s, from, to)
		if next < 0 {
			return to
		}
		b.WriteString(s[to:next])
		from, to = next, end
	}
}

// following returns where the secret that comes after the masked text
// s[from:to] starts and ends (see mask), or -1, -1.
func following(s string, from, to int) (int, int) {
	w := to // the masked text and a separator after it
	if m := sepRE.FindStringIndex(s[to:]); m != nil {
		w += m[1]
	}
	for _, n := range nameSepRE.FindAllStringIndex(s[from:w], -1) {
		if from+n[1] < to {
			continue
		}
		at := from + n[0]
		if v := kvAtRE.FindStringSubmatchIndex(s[at:]); v != nil && at+v[5] >= to {
			return at + v[5], at + v[1]
		}
		break
	}
	if m := schemeEndRE.FindStringSubmatch(s[from:to]); m != nil {
		if c := credRE.FindStringSubmatchIndex(s[to:]); c != nil &&
			(!strings.EqualFold(m[1], "basic") || base64ish(s[to+c[2]:to+c[3]])) {
			return to + c[2], to + c[3]
		}
	}
	return -1, -1
}

// bearers masks the credential after "Bearer" or "Basic" (see mask).
// "Basic authentication failed" is a sentence, not a credential: a Basic
// credential is base64, so it mixes cases or has digits, "+", "/" or "=".
// After such a "Basic" the search goes on from the next word, so in "Basic
// Bearer x" the bearer token is still found.
func bearers(s string) string {
	var b strings.Builder
	for {
		m := bearerRE.FindStringSubmatchIndex(s)
		if m == nil {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:m[3]])
		if strings.EqualFold(s[m[2]:m[3]], "basic") && !base64ish(s[m[4]:m[5]]) {
			s = s[m[3]:]
			continue
		}
		b.WriteString(" ")
		s = s[mask(&b, s, m[4], m[5]):]
	}
}

func cleanURL(m string) string {
	// Sentence punctuation right after a URL ("...&limit=100: Connection
	// refused") and a closing parenthesis around it ("failed (https://...)")
	// belong to the message, not the URL. Parentheses in a query that goes
	// do not count, so a second pass reads the result the same way.
	m = noUserinfo(m)
	q := strings.IndexAny(m, "?#")
	if q < 0 {
		cut := len(m)
		opens, closes := strings.Count(m, "("), strings.Count(m, ")")
		for cut > 0 {
			last := m[cut-1]
			if last == ')' && closes > opens {
				closes--
			} else if !strings.ContainsRune(".,:;!", rune(last)) {
				break
			}
			cut--
		}
		return noPathKeys(m[:cut]) + m[cut:]
	}
	base := m[:q]
	closed := strings.Count(base, ")") >= strings.Count(base, "(")
	cut := len(m)
	for cut > q {
		last := m[cut-1]
		if !(last == ')' && closed) && !strings.ContainsRune(".,:;!", rune(last)) {
			break
		}
		cut--
	}
	return noPathKeys(base) + "?…" + m[cut:]
}

func base64ish(t string) bool {
	if len(t) < 8 {
		return false
	}
	if strings.ContainsAny(t, "0123456789+/=") {
		return true
	}
	rest := t[1:] // a capitalised word is not mixed case
	return strings.ToLower(rest) != rest && strings.ToUpper(rest) != rest
}

// base64Key judges a b64RE run; it is masked whole when this says yes. A
// key is written in one alphabet, never both, so the run is judged in
// pieces of 40 characters or more: cut at "-" and "_", each piece is
// judged as standard base64 (standardKey); cut at "+" and "/", as URL-safe
// (urlSafeKey).
//
// It is a heuristic, judged by how random the letters and digits look
// (random). Measured by a test (fixed seed, 5000
// keys a case), about 0.6 to 1.6 in 100 random 32-byte keys slip through,
// bare, glued or inside a path, and up to about 2.7 in 100 keys of 40
// characters; the rates are in that test's log. A key under 40 characters
// is not judged by shape.
func base64Key(run string) bool {
	run = strings.TrimRight(run, "=")
	return somePiece(run, "-_", standardKey) || somePiece(run, "+/", urlSafeKey)
}

// somePiece reports whether key holds for a piece of run of 40 characters
// or more, the pieces being cut at the bytes in cuts.
func somePiece(run, cuts string, key func(string) bool) bool {
	for _, p := range strings.FieldsFunc(run, func(r rune) bool { return strings.ContainsRune(cuts, r) }) {
		if len(p) >= 40 && key(p) {
			return true
		}
	}
	return false
}

// standardKey judges a piece of letters, digits, "+" and "/". With "+" and
// fewer than three plain words between the signs, a piece that mixes upper
// case, lower case and digits is a key; three plain words or more read as
// a name or a path ("Some+Show+S01E02"), judged as below. Without "/", the
// piece is a key when it looks random. With "/", it may be a path: it is a
// key only when something of 16 characters or more looks random, either a
// part between slashes or the parts between two words taken together (a
// key's own "/" cuts it into parts). A word here is a part of 3 or more
// characters (pathWord). So a path with a short random-looking folder name
// between words stays, and so does a media path ("S01E02/BluRay/tv" and
// "Disc1/Part2/Vol3" look random taken together).
func standardKey(p string) bool {
	if strings.Contains(p, "+") && mixed(p) && plainWords(p, "+/") < 3 {
		return true
	}
	if !strings.Contains(p, "/") {
		return random(p)
	}
	var between []string // the parts since the last word
	judge := func() bool {
		g := strings.Join(between, "/")
		between = between[:0]
		return len(g) >= 16 && random(g)
	}
	for _, part := range strings.Split(p, "/") {
		if len(part) >= 16 && random(part) {
			return true
		}
		if !pathWord(part) {
			between = append(between, part)
		} else if judge() {
			return true
		}
	}
	return judge()
}

// pathWord reports whether a part between slashes is a word (see
// standardKey). It has 3 characters or more and is one of:
//   - one class ("srv", "backups", "001");
//   - two classes that change at most three times: CamelCase or a release
//     token ("BluRay", "S01E02", "x264", "1080p"; Phase R review);
//   - letters as above, then one number ("Disc1", "Season01", "TrueHD71";
//     second Phase R review).
//
// A number inside the letters ("HDR10Plus") is not a word. Each kind
// costs a little key detection, as a key's own short parts can pass for
// one (the measured rates are at base64Key).
func pathWord(part string) bool {
	if len(part) < 3 {
		return false
	}
	switch classes(part) {
	case 0, 1:
		return true
	case 2:
		return changes(part) <= 3
	}
	w := strings.TrimRight(part, "0123456789")
	return len(w) >= 3 && classes(w) == 2 && changes(w) <= 3
}

// urlSafeKey judges a piece of letters, digits, "-" and "_", where "-" and
// "_" separate words. Plain words at either end are left out, so a key
// glued to a word, a number, a date or a hex number of zeros is judged on
// its own; what is left, 16 characters or more, is a key when it looks
// random. A snake_case or kebab-case name, or a release name, has nothing
// random left.
func urlSafeKey(p string) bool {
	core := trimPlainWords(p)
	return len(core) >= 16 && random(core)
}

// trimPlainWords returns p from its first word that is not plain to the
// end of its last one ("" when every word is plain), words being cut at
// "-" and "_".
func trimPlainWords(p string) string {
	first, last := -1, -1
	for i := 0; i <= len(p); {
		j := i
		for j < len(p) && p[j] != '-' && p[j] != '_' {
			j++
		}
		if !plainWord(p[i:j]) {
			if first < 0 {
				first = i
			}
			last = j
		}
		i = j + 1
	}
	if first < 0 {
		return ""
	}
	return p[first:last]
}

// plainWord reports whether w (letters and digits) is plain: it has at
// most one class of upper case, lower case and digits, or fewer than 40 in
// 100 of its neighbouring characters differ in class. Words, numbers, a
// word with a date or a version ("backup20241112"), CamelCase names and a
// hex number of zeros are plain; random base64 (about 62 in 100) mostly is
// not. The bound is under random's 45, so a word random would pass is never
// left out as plain.
func plainWord(w string) bool {
	if classes(w) < 2 {
		return true
	}
	return changes(w)*100 < 40*(len(w)-1)
}

// changes counts the neighbouring characters of w that differ in class.
func changes(w string) int {
	n := 0
	for i := 1; i < len(w); i++ {
		if charClass(w[i-1]) != charClass(w[i]) {
			n++
		}
	}
	return n
}

// plainWords counts the plain words of 3 characters or more in p, words
// being cut at the bytes in cuts.
func plainWords(p, cuts string) int {
	n := 0
	for _, w := range strings.FieldsFunc(p, func(r rune) bool { return strings.ContainsRune(cuts, r) }) {
		if len(w) >= 3 && plainWord(w) {
			n++
		}
	}
	return n
}

// random reports whether s looks random: it mixes upper case, lower case
// and digits, and at least 45 in 100 pairs of neighbouring letters and
// digits differ in class (random base64 averages about 64; names and words
// far less). A pair across any other character ("-", "_", "/", "+") is not
// counted, as that character separates words.
func random(s string) bool {
	if !mixed(s) {
		return false
	}
	pairs, n := 0, 0
	for i := 1; i < len(s); i++ {
		a, b := charClass(s[i-1]), charClass(s[i])
		if a == other || b == other {
			continue
		}
		pairs++
		if a != b {
			n++
		}
	}
	return pairs > 0 && n*100 >= 45*pairs
}

const other = 3 // charClass of anything but a letter or a digit

// charClass is 0 for upper case, 1 for lower case, 2 for a digit and other
// for anything else.
func charClass(c byte) int {
	switch {
	case c >= 'A' && c <= 'Z':
		return 0
	case c >= 'a' && c <= 'z':
		return 1
	case c >= '0' && c <= '9':
		return 2
	}
	return other
}

// mixed reports whether s has upper case, lower case and digits.
func mixed(s string) bool { return classes(s) == 3 }

// classes counts the classes of upper case, lower case and digits in s.
func classes(s string) int {
	var seen [other + 1]bool
	for i := 0; i < len(s); i++ {
		seen[charClass(s[i])] = true
	}
	n := 0
	for _, b := range seen[:other] {
		if b {
			n++
		}
	}
	return n
}

// noUserinfo replaces the user and password in scheme://user:pass@host,
// also in URLs written with no space after another
// ("http://a.example/x,http://user:pass@b.example/").
func noUserinfo(u string) string {
	starts := schemeRE.FindAllStringIndex(u, -1)
	if len(starts) <= 1 {
		return noUserinfoOne(u)
	}
	var b strings.Builder
	b.WriteString(noUserinfoOne(u[:starts[1][0]]))
	for i := 1; i < len(starts); i++ {
		end := len(u)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		b.WriteString(noUserinfoOne(u[starts[i][0]:end]))
	}
	return b.String()
}

// noUserinfoOne does it for one URL. A password may hold "/", "?" or "#"
// by mistake, so a "user:..." that is not "host:port" runs to the last "@".
func noUserinfoOne(u string) string {
	i, n := strings.Index(u, "://"), 3
	if j := strings.Index(u, `:\/\/`); j >= 0 && (i < 0 || j < i) {
		i, n = j, 5
	}
	if i < 0 {
		return u
	}
	head, rest := u[:i+n], u[i+n:]
	end := strings.IndexAny(rest, `/?#\`)
	if end < 0 {
		end = len(rest)
	}
	if at := strings.LastIndexByte(rest[:end], '@'); at >= 0 {
		return head + "***@" + rest[at+1:]
	}
	auth := rest[:end]
	if c := strings.IndexByte(auth, ':'); c >= 0 && !strings.HasPrefix(auth, "[") && !digits(auth[c+1:]) {
		if at := strings.LastIndexByte(rest, '@'); at >= 0 {
			return head + "***@" + rest[at+1:]
		}
	}
	return u
}

func digits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// noPathKeys replaces path parts of 20 or more letters and digits, mixing
// both: trackers put passkeys there. Words, numbers and release names (with
// dots) stay.
func noPathKeys(base string) string {
	parts := strings.Split(base, "/")
	if len(parts) < 4 {
		return base
	}
	for i := 3; i < len(parts); i++ { // after "scheme:", "" and the host
		p, esc := strings.CutSuffix(parts[i], `\`)
		if passkey(p) {
			parts[i] = "[key]"
			if esc {
				parts[i] += `\`
			}
		}
	}
	return strings.Join(parts, "/")
}

func passkey(p string) bool {
	if len(p) < 20 || hexRE.MatchString(p) { // long hex becomes [hex] later
		return false
	}
	letter, digit := false, false
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case c >= '0' && c <= '9':
			digit = true
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
			letter = true
		default:
			return false
		}
	}
	return letter && digit
}

// FirstLine returns the first line of s, trimmed, at most max bytes long
// (cut on a rune boundary). Exceptions carry long stack traces; only the
// first line is evidence.
func FirstLine(s string, max int) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
