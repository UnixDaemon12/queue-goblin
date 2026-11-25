package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io/fs"
	"os"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/vault"
)

// One secret in two roles. The master key opens every setting saved in the
// web UI, so it is never another setting's secret: not the read token, nor
// an app's key, password or token, nor the alert token, whether set in the
// environment (directly or by a *_FILE) or saved in Settings. The read token
// goes to every scraper (Prometheus, Orbit), so it is never the master key
// or an app's secret either. Two app settings that share one secret are the
// admin's own choice, and are left alone.
//
// Each secret is compared twice: by the file it was read from (os.SameFile
// on the open file, so another spelling of a path, a link, or a
// credential's bare name and its path in $CREDENTIALS_DIRECTORY are one
// file), and by its value as it is used (so a copy is caught too). The
// values compared are the ones read for use: secretReads reads each secret
// once, checks it as it reads it, and hands the loaders that very value, so
// a secret in two roles is never used. A master key the vault refuses (a
// file open to other users, or a key pasted where its file's path belongs)
// is still compared (vault.Mark). Serve and every other command that reads
// the apps' settings check them all before anything is built or called
// (preload). What is refused names the two settings, never a value or a
// path. (The Settings page's refusal tells whoever is signed in whether what
// they typed is one of those secrets: a guess of a random secret, nothing
// more.)

// keyRoles is what every other secret is checked against. The zero value
// checks nothing. It prints as "keyRoles" (secrettext.go).
type keyRoles struct {
	key       vault.Mark  // the master key; the zero Mark when none was read
	token     secretText  // the read token; "" when none
	tokenName string      // QUEUE_GOBLIN_READ_TOKEN_FILE, or QUEUE_GOBLIN_READ_TOKEN when set directly
	tokenFile fs.FileInfo // its file as opened; nil when set directly
}

// roleError is a refusal of a secret in two roles.
type roleError string

func (e roleError) Error() string { return string(e) }

// tokenSetting is the read token's setting, as a refusal names it.
func tokenSetting(getenv func(string) string) string {
	if getenv("QUEUE_GOBLIN_READ_TOKEN_FILE") != "" {
		return "QUEUE_GOBLIN_READ_TOKEN_FILE"
	}
	return "QUEUE_GOBLIN_READ_TOKEN"
}

// checkToken refuses a read token that is the master key.
func (r keyRoles) checkToken() error {
	if r.token.text() == "" {
		return nil
	}
	if sameFile(r.tokenFile, r.key.File()) || r.key.Matches(r.token.text()) {
		return roleError(r.tokenName + " is the same secret as the master key (QUEUE_GOBLIN_MASTER_KEY_FILE). Every scraper holds the read token, so it must never be the master key. Make a new read token" + tokenAdvice + ".")
	}
	return nil
}

// check refuses an app's secret that is the master key or the read token.
func (r keyRoles) check(loaded []loadedSecret) error {
	for _, s := range loaded {
		if s.err != nil || s.value.text() == "" {
			continue
		}
		setting := s.name
		if s.file != nil {
			setting += "_FILE"
		}
		if sameFile(s.file, r.key.File()) || r.key.Matches(s.value.text()) {
			return roleError(setting + " is the same secret as the master key (QUEUE_GOBLIN_MASTER_KEY_FILE), which must never be an app's key, password or token. Set " + setting + " to the app's own.")
		}
		if r.token.text() != "" && (sameFile(s.file, r.tokenFile) || sameValue(s.value.text(), r.token.text())) {
			return roleError(setting + " is the same secret as the read token (" + r.tokenName + "). Every scraper holds the read token, so it must never be an app's key, password or token. Give each its own: a new read token" + tokenAdvice + ", or the app's own key.")
		}
	}
	return nil
}

// refuse is the Settings page's check, before anything is tested or saved:
// the reason, in a sentence, when one of app's secrets in values is the
// master key or the read token, else "".
func (r keyRoles) refuse(app string, values map[string]string) string {
	for _, f := range specFields(app) {
		if v := values[f.Name]; v != "" && vault.IsSecret(f.Name) {
			if r.key.Matches(v) {
				return refusal(app, f.Name, true)
			}
			if r.token.text() != "" && sameValue(v, r.token.text()) {
				return refusal(app, f.Name, false)
			}
		}
	}
	return ""
}

// refusal says, for the Settings page, that app's setting name holds the
// master key (masterly) or the read token.
func refusal(app, name string, masterly bool) string {
	what := "a secret"
	for _, f := range specFields(app) {
		if f.Name == name {
			what, _, _ = strings.Cut(f.Label, " (")
			what = lowerFirst(what)
		}
	}
	owner := kindTitle(app) + "'s"
	if app == "notify" {
		owner = "the alert service's"
	}
	if masterly {
		return "That " + what + " is Queue Goblin's master key, which must never leave Queue Goblin, so it is not sent or saved. Type " + owner + " own " + what + "."
	}
	return "That " + what + " is Queue Goblin's read token, which every scraper holds, so it is not sent or saved. Type " + owner + " own " + what + "."
}

// lowerFirst lowers a label's first letter unless it starts an acronym
// (API key).
func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if next, _ := utf8.DecodeRuneInString(s[n:]); unicode.IsUpper(next) {
		return s
	}
	return string(unicode.ToLower(r)) + s[n:]
}

func sameFile(a, b fs.FileInfo) bool { return a != nil && b != nil && os.SameFile(a, b) }

// sameValue reports whether two secrets are one as they are used: a byte
// order mark and the space around each aside. It compares digests, in the
// same time whatever the values.
func sameValue(a, b string) bool {
	a = strings.TrimSpace(strings.TrimPrefix(a, "\ufeff"))
	b = strings.TrimSpace(strings.TrimPrefix(b, "\ufeff"))
	if a == "" || b == "" {
		return false
	}
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

// masterMark is the master key's Mark for the commands other than serve:
// the key file read, never made, or the key pasted in its setting. It is
// the zero Mark when the setting is not set or the file cannot be read (a
// setting naming that file cannot be read either).
func masterMark(getenv func(string) string) vault.Mark {
	path := getenv("QUEUE_GOBLIN_MASTER_KEY_FILE")
	switch {
	case path == "":
		return vault.Mark{}
	case vault.IsKeyText(path):
		return vault.TextMark(path)
	}
	path, err := credentialPath(getenv, "QUEUE_GOBLIN_MASTER_KEY", path)
	if err != nil {
		return vault.Mark{}
	}
	_, mark, _, _ := vault.LoadKeyFile(path, false)
	return mark
}

// cliRoles is what the commands other than serve check every secret
// against: the master key (masterMark) and the read token, when it can be
// read. Neither is used for anything else.
func cliRoles(getenv func(string) string) keyRoles {
	r := keyRoles{key: masterMark(getenv)}
	if tok, file, _, err := secretFile(getenv, "QUEUE_GOBLIN_READ_TOKEN"); err == nil {
		r.token, r.tokenFile, r.tokenName = hideText(tok), file, tokenSetting(getenv)
	}
	return r
}

// secretNames is every secret setting of an app (the apps the web UI
// knows): QUEUE_GOBLIN_<APP>_API_KEY, _PASSWORD and _TOKEN.
var secretNames = func() []string {
	var out []string
	for _, app := range vault.Apps {
		for _, s := range []string{"API_KEY", "PASSWORD", "TOKEN"} {
			out = append(out, "QUEUE_GOBLIN_"+app+"_"+s)
		}
	}
	return out
}()

// loadedSecret is one secret setting as secretReads read it. It prints as
// "loadedSecret" (secrettext.go).
type loadedSecret struct {
	name  string      // the setting, without _FILE
	value secretText  // as secret returns it
	file  fs.FileInfo // the file as opened; nil for a value set directly or saved in Settings
	warn  func()      // the file's warning (secretFile), given when the value is handed out
	err   error       // why it cannot be used: a read's error, or a roleError
}

// readFailed starts what secretReads answers for NAME_FILE when NAME cannot
// be used, followed by the reason (through redact.Text, as all error text
// that leaves where it is made): secretFile gives that reason as its
// error, so a loader fails with it as if it had read the file itself,
// without a second read. No environment value or saved setting holds a
// NUL.
const readFailed = "\x00"

// secretReads gives the loaders a getenv (get) that reads every secret
// setting of an app (vault.IsSecret, but the read token) itself, once,
// with secretFile, checks it against roles as it reads it, and keeps it.
// It answers NAME_FILE with "" and NAME with the value read, so the
// loaders' secret takes that value as if set directly, and every value
// used was checked, with the file it came from. A secret that cannot be
// used (unreadable, or in two roles) is answered with readFailed and the
// reason, which the loader that reads it fails with.
type secretReads struct {
	getenv func(string) string
	roles  keyRoles
	mu     sync.Mutex
	got    map[string]loadedSecret
}

func newSecretReads(getenv func(string) string, roles keyRoles) *secretReads {
	return &secretReads{getenv: getenv, roles: roles, got: map[string]loadedSecret{}}
}

// owns reports whether get reads name itself.
func owns(name string) bool { return vault.IsSecret(name) && name != "QUEUE_GOBLIN_READ_TOKEN" }

func (r *secretReads) get(name string) string {
	if base, ok := strings.CutSuffix(name, "_FILE"); ok && owns(base) {
		if s := r.load(base); s.err != nil {
			if s.warn != nil {
				s.warn()
			}
			return readFailed + redact.Text(s.err.Error())
		}
		return ""
	}
	if owns(name) {
		s := r.load(name)
		if s.warn != nil {
			s.warn()
		}
		return s.value.text()
	}
	return r.getenv(name)
}

func (r *secretReads) load(name string) loadedSecret {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.got[name]; ok {
		return s
	}
	v, file, warn, err := secretFile(r.getenv, name)
	s := loadedSecret{name: name, value: hideText(v), file: file, warn: warn, err: err}
	if err != nil {
		s = loadedSecret{name: name, warn: warn, err: err}
	} else if rerr := r.roles.check([]loadedSecret{s}); rerr != nil {
		s = loadedSecret{name: name, err: rerr}
	}
	r.got[name] = s
	return s
}

// preload reads every secret setting of an app (secretNames) that getenv
// sets, and gives the first refusal of one in two roles: before anything
// is built or called. One that cannot be read is said by the loader that
// reads it, as before, and only by one that does.
func (r *secretReads) preload() error {
	for _, name := range secretNames {
		if r.getenv(name) == "" && r.getenv(name+"_FILE") == "" {
			continue
		}
		var re roleError
		if s := r.load(name); errors.As(s.err, &re) {
			return s.err
		}
	}
	return nil
}
