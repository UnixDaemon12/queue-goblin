package provider

import (
	"net/http"

	"github.com/UnixDaemon12/queue-goblin/internal/kit"
)

// The suite's routes (4.2, 6.2 to 6.6, 3.5, 3.10). They have their own
// authorization model: a pairing code proven by its gate, a live session,
// a pending key's signature, or a signed request from a paired key with
// 6.2's nine checks, never a session cookie, the CSRF token or the read
// token. So they live here, on the guard's own exact-path table, and
// never in the server's session/token route registry: a server route
// under /api/suite fails the live route inventory (internal/server's
// tests), and the guard claims its path first anyway. Every route here
// has a row in the provider's inventory and in the server's.

// Suite paths.
const (
	PathStart      = "/api/suite/v1/pair/start"
	PathFinish     = "/api/suite/v1/pair/finish"
	PathStatus     = "/api/suite/v1/pair/status"
	PathRevoke     = "/api/suite/v1/revoke"
	PathRotate     = "/api/suite/v1/rotate"
	PathIdentity   = "/api/suite/v1/identity"
	PathDescriptor = "/api/suite/v1/descriptor"
	PathBundles    = "/api/suite/v1/bundles"
	PathReverse    = "/api/suite/v1/reverse"
)

// routeTable is the suite's exact-path table: the pairing routes, the
// signed routes and the views. It refuses, at New, a view whose path is
// not canonical, whose method is not GET or POST, that has no Serve or no
// bundle this version offers (a view always needs a grant), or that is
// routed twice.
func (st *state) routeTable() (map[string]route, error) {
	t := map[string]route{
		PathStart:      {http.MethodPost, (*state).serveStart},
		PathFinish:     {http.MethodPost, (*state).serveFinish},
		PathStatus:     {http.MethodGet, (*state).serveStatus},
		PathRevoke:     {http.MethodPost, (*state).serveRevoke},
		PathRotate:     {http.MethodPost, (*state).serveRotate},
		PathIdentity:   {http.MethodGet, (*state).serveIdentity},
		PathDescriptor: {http.MethodGet, (*state).serveDescriptor},
		PathBundles:    {http.MethodPost, (*state).serveBundles},
		PathReverse:    {http.MethodPost, (*state).serveReverse},
	}
	for _, v := range st.cfg.Views {
		v := v
		p, q, err := kit.CanonicalTarget(v.Path)
		_, offered := st.offered(v.Bundle)
		_, dup := t[v.Path]
		if err != nil || p != v.Path || q != "" || (v.Method != http.MethodGet && v.Method != http.MethodPost) ||
			v.Serve == nil || v.Bundle == "" || !offered || dup {
			return nil, ErrView
		}
		t[v.Path] = route{v.Method, func(st *state, c *call, r *http.Request) { st.serveView(c, r, v) }}
	}
	return t, nil
}

// The signed routes' rows of 6.2 check 9.
func (st *state) serveRevoke(c *call, r *http.Request) {
	st.serveSigned(c, r, signedRoute{revoke: true, handle: (*state).handleRevoke})
}

func (st *state) serveRotate(c *call, r *http.Request) {
	st.serveSigned(c, r, signedRoute{states: activeStates, epoch: true, handle: (*state).handleRotate})
}

func (st *state) serveIdentity(c *call, r *http.Request) {
	st.serveSigned(c, r, signedRoute{states: identityStates, handle: (*state).handleIdentity})
}

func (st *state) serveDescriptor(c *call, r *http.Request) {
	st.serveSigned(c, r, signedRoute{states: identityStates, handle: (*state).handleDescriptor})
}

func (st *state) serveBundles(c *call, r *http.Request) {
	st.serveSigned(c, r, signedRoute{states: activeStates, epoch: true, handle: (*state).handleBundles})
}

func (st *state) serveReverse(c *call, r *http.Request) {
	st.serveSigned(c, r, signedRoute{states: activeStates, epoch: true, handle: (*state).handleReverse})
}

func (st *state) serveView(c *call, r *http.Request, v View) {
	st.serveSigned(c, r, signedRoute{states: activeStates, epoch: true, grant: true, bundle: v.Bundle,
		handle: func(st *state, sc *signedCall, _ *http.Request) { st.handleView(sc, v) }})
}
