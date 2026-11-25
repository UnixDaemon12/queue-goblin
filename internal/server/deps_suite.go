package server

import "github.com/UnixDaemon12/queue-goblin/internal/suite/provider"

// SuiteDeps are pairing's collaborators (homelab/1), in a file of
// their own so pairing changes never edit server.go's Deps (H1). Deps
// embeds them, so s.deps.Suite and the rest read as before.
type SuiteDeps struct {
	// Suite is the homelab/1 provider, mounted in front of every route
	// (suite.go); nil while pairing is off, when every canonical suite
	// path is unknown. Its routes are its own (provider routes_suite.go),
	// never in this server's session/token route registry.
	Suite *provider.Provider
	// SuiteOff says why pairing is off, for the pairing pages.
	SuiteOff string
	// SuiteLog holds the provider's audit and its Needs-you items (nil:
	// none).
	SuiteLog *SuiteLog
}
