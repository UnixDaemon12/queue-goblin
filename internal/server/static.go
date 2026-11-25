package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// asset is one embedded static file under the name pages link it by:
// its own name with a hash of its content in it ("style.<hash>.css"). A
// new build has new names, so a browser may keep a file for a year without
// asking again (perf fix 6, ux.md B12). The file's plain name keeps
// working, uncached, as before.
type asset struct {
	name   string // "style.css"
	hashed string // "style.0123456789abcdef.css"
	ctype  string
	body   []byte
	gz     []byte // the body gzipped once at start; nil when that is no smaller
}

// assetTypes are the static files' types, fixed here rather than taken
// from the system's table, which on some systems names CSS text/plain.
var assetTypes = map[string]string{".css": "text/css; charset=utf-8", ".svg": "image/svg+xml"}

// assetHashLen is how many hex digits of the SHA-256 a hashed name holds.
const assetHashLen = 16

// assets are the embedded static files, by plain name, made once.
var assets = sync.OnceValue(func() map[string]*asset {
	out := map[string]*asset{}
	err := fs.WalkDir(webFS, "web/static", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		body, err := webFS.ReadFile(p)
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(p, "web/static/")
		sum := sha256.Sum256(body)
		ext := path.Ext(name)
		a := &asset{name: name, hashed: strings.TrimSuffix(name, ext) + "." + hex.EncodeToString(sum[:])[:assetHashLen] + ext,
			ctype: assetTypes[ext], body: body}
		if a.ctype == "" {
			a.ctype = mime.TypeByExtension(ext)
		}
		if a.ctype == "" {
			a.ctype = "application/octet-stream"
		}
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		zw.Write(body)
		zw.Close()
		if buf.Len() < len(body) {
			a.gz = buf.Bytes()
		}
		out[name] = a
		return nil
	})
	if err != nil {
		panic("server: static files: " + redact.Error(err))
	}
	return out
})

// assetPath is the path a page links an embedded static file by; an error
// for a name that is not one, so a typo in a template fails its render.
func assetPath(name string) (string, error) {
	a, ok := assets()[name]
	if !ok {
		return "", fmt.Errorf("no static file %q", name)
	}
	return "/static/" + a.hashed, nil
}

// hashedAssets are the embedded static files by their hashed request path.
var hashedAssets = sync.OnceValue(func() map[string]*asset {
	out := map[string]*asset{}
	for _, a := range assets() {
		out["/static/"+a.hashed] = a
	}
	return out
})

// serveAsset answers a hashed static path: immutable, and gzipped for a
// browser that accepts it. The router sends only the exact hashed paths
// here, so anything else under /static/ never reaches it.
func serveAsset(w http.ResponseWriter, r *http.Request, a *asset) {
	h := w.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("Vary", "Accept-Encoding")
	body := a.body
	if a.gz != nil && acceptsGzip(r.Header.Values("Accept-Encoding")) {
		h.Set("Content-Encoding", "gzip")
		body = a.gz
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}

// acceptsGzip reports whether Accept-Encoding lists gzip with a weight
// above zero (RFC 9110 12.5.3; the coding's name in any case). A weight
// outside the qvalue grammar counts as zero.
func acceptsGzip(lines []string) bool {
	for _, line := range lines {
		for _, item := range strings.Split(line, ",") {
			coding, params, _ := strings.Cut(item, ";")
			if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
				continue
			}
			positive := true
			for _, p := range strings.Split(params, ";") {
				k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
				if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
					positive = qvaluePositive(strings.TrimSpace(v))
				}
			}
			return positive
		}
	}
	return false
}

// qvaluePositive reports whether v is a qvalue (RFC 9110 12.4.2: "0"
// or "1", then a dot and up to three digits, at most 1) above zero.
func qvaluePositive(v string) bool {
	whole, frac, dot := strings.Cut(v, ".")
	if (whole != "0" && whole != "1") || (dot && len(frac) > 3) || strings.Trim(frac, "0123456789") != "" {
		return false
	}
	if whole == "1" {
		return strings.Trim(frac, "0") == ""
	}
	return strings.Trim(frac, "0") != ""
}
