package server

// The support bundle's route (support_bundle.go): the signed-in admin's
// download, refused to everyone else as every admin page is. It ranks
// before snooze, whose forms the route inventory's tests use as the last
// feature's.
func init() { registerRoutes("support", 105, (*Server).supportRoutes) }

func (s *Server) supportRoutes() []routeEntry {
	return []routeEntry{
		routeAdmin("GET /settings/support-bundle", s.supportBundle),
	}
}
