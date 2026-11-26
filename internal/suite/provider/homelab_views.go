package provider

import (
	"net/http"

	"github.com/UnixDaemon12/queue-goblin/internal/kit"
	"github.com/UnixDaemon12/queue-goblin/internal/suite/views"
)

// HomelabViews gives what Config needs to serve the homelab/1 views of
// vs (internal/suite/views): the bundles this version offers, graph=1
// and events=1, and their signed GET routes. Each route runs behind
// serveSigned's checks like every view (an active pair, an allowed
// address, the record's epochs, and a grant for the view's own bundle:
// deny by default), and only then asks vs. Placement is not offered: it
// has no bundle in the descriptor, a grant naming it is refused
// (ErrNotOffered), and its path is the guard's unknown path.
func HomelabViews(vs *views.Server) ([]kit.BundleVersion, []View) {
	if vs == nil {
		return nil, nil
	}
	serve := func(view string) func(ViewRequest) ViewAnswer {
		return func(r ViewRequest) ViewAnswer {
			a := vs.Serve(view, r.Pair, r.Grant.Version, r.Query, r.Body)
			return ViewAnswer{Status: a.Status, Reason: a.Reason, Body: a.Body}
		}
	}
	offered := []kit.BundleVersion{{Name: views.Events, Version: views.ViewV}, {Name: views.Graph, Version: views.ViewV}}
	return offered, []View{
		{Path: views.PathEvents, Method: http.MethodGet, Bundle: views.Events, Serve: serve(views.Events)},
		{Path: views.PathGraph, Method: http.MethodGet, Bundle: views.Graph, Serve: serve(views.Graph)},
	}
}
