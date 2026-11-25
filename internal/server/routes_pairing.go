package server

// s1-wiring: the pairing routes. Paired tools and the Allow screen
// (suite.go), all signed-in only. They follow the core routes in the table.
func init() { registerRoutes("pairing", 100, (*Server).pairingRoutes) }

func (s *Server) pairingRoutes() []routeEntry {
	return []routeEntry{
		routeAdmin("GET /paired", s.pairedPage),
		routeAdmin("GET /pairing", s.pairingPage),
		routeAdmin("POST /pairing/open", s.pairingOpenPost),
		routeAdmin("POST /pairing/close", s.pairingClosePost),
		routeAdmin("POST /pairing/allow", s.pairingAllowPost),
		routeAdmin("POST /pairing/deny", s.pairingDenyPost),
		routeAdmin("POST /paired/revoke", s.pairedRevokePost),
		routeAdmin("POST /paired/resume", s.pairedResumePost),
		routeAdmin("POST /paired/disconnect", s.pairedDisconnectPost),
	}
}
