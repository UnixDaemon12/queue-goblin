package server

import (
	"io/fs"
	"net/http"
)

// The core routes: static files, the health probe, sign-in and setup, the
// read token's machine routes, and the signed-in pages and forms. They come
// first in the table.
func init() { registerRoutes("core", 0, (*Server).coreRoutes) }

// staticFiles serves the embedded files under /static/.
type staticFiles struct{ files http.Handler }

// newStaticFiles is the file server over web/static.
func newStaticFiles() staticFiles {
	static, _ := fs.Sub(webFS, "web/static")
	return staticFiles{http.StripPrefix("/static/", http.FileServerFS(static))}
}

// serve is GET /static/. Handler routes only the exact path of an embedded
// file here, plain or hashed (static.go), so a file is served, and only
// that may be cached: a hashed one for a year, a plain one as the browser
// sees fit.
func (sf staticFiles) serve(w http.ResponseWriter, r *http.Request) {
	if a := hashedAssets()[r.URL.EscapedPath()]; a != nil {
		serveAsset(w, r, a)
		return
	}
	w.Header().Del("Cache-Control")
	sf.files.ServeHTTP(w, r)
}

func (s *Server) coreRoutes() []routeEntry {
	return []routeEntry{
		routeOpen("GET /static/", newStaticFiles().serve),
		routeOpen("GET /healthz", s.healthz),
		routeOpen("GET /login", s.loginPage),
		routeForm("POST /login", s.loginPost, s.signInRefused),
		routeOpen("GET /setup", s.setupPage),
		routeForm("POST /setup", s.setupPost, s.signInRefused),
		routeToken("GET /metrics", Token, ScopeMetrics, s.metrics),
		routeToken("GET /api/v1/snapshot", Reader, ScopeSnapshot, s.apiSnapshot),
		routeToken("GET /api/v1/journal", Reader, ScopeJournal, s.apiJournal),
		routeAdmin("POST /logout", s.logoutPost),
		routeAdmin("GET /{$}", s.overview),
		routeAdmin("GET /links", s.linksPage),
		routeAdmin("GET /stuck", s.stuckPage),
		routeAdmin("GET /trace", s.tracePage),
		routeAdmin("GET /indexers", s.indexersPage),
		routeAdmin("GET /profiles", s.profilesPage),
		routeAdmin("GET /library", s.libraryPage),
		routeAdmin("GET /downloads", s.downloadsPage),
		routeAdmin("GET /config", s.configPage),
		routeAdmin("GET /apps", s.appsPage),
		routeAdmin("GET /history", s.historyPage),
		routeAdmin("GET /requests", s.requestsPage),
		routeAdmin("GET /account", s.accountPage),
		routeAdmin("POST /account/password", s.passwordPost),
		routeAdmin("POST /refresh", s.refreshPost),
		routeAdminWrapped("POST /actions", s.withActions, s.actionsPost),
		routeAdminWrapped("GET /settings", s.withSettings, s.settingsPage),
		routeAdmin("GET /settings/support-preview", s.supportPreviewPage),
		routeAdminWrapped("GET /settings/app", s.withSettings, s.settingsAppPage),
		routeAdminWrapped("POST /settings/app", s.withSettings, s.settingsAppPost),
		routeAdminWrapped("POST /settings/remove", s.withSettings, s.settingsRemovePost),
	}
}
