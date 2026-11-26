// Package homelab implements Queue Goblin's side of the homelab/1
// contract (rev 1, vector set 11): the strict reader its
// writers decode their own output with, the graph and events writers, and
// the stale rules for items kept from a paired sibling.
//
// Nothing here talks to the network or to the *arr apps: the writers build
// documents from what the rest of Queue Goblin already read, and the
// reader takes bytes. internal/suite/views serves the graph and events
// views from them, through the provider (internal/suite/provider), only to
// an active pair with a grant for the view's bundle. Placement, which
// Queue Goblin would read from Map Goblin, is not built in 1.0: nothing
// here reads a sibling's view yet.
package homelab
