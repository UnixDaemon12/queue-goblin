package links

import (
	"fmt"

	"github.com/UnixDaemon12/queue-goblin/internal/probe"
)

// hint is a read-only suggestion of where to look. Queue Goblin never changes
// anything itself.
func hint(kind, from, to string) string {
	from, to = Display(from), Display(to)
	switch kind {
	case KindDNS:
		return fmt.Sprintf("%s cannot look up %s. Check the DNS server %s uses (in a container, the container's own) and that the name has a record.", from, to, from)
	case KindTimeout:
		return fmt.Sprintf("Traffic from %s to %s is dropped, or %s is down. Check each firewall between them: the hypervisor's for %s's VM, the host's (ufw, nftables), and Docker's DOCKER-USER chain. Test from %s itself: another machine takes another path.", from, to, to, to, from)
	case KindRefused:
		return fmt.Sprintf("Nothing accepted %s's connection to %s. Check that %s is running on that address and port, and that no firewall rejects it.", from, to, to)
	case KindUnreachable:
		return fmt.Sprintf("%s has no route to %s. Check the network or VLAN %s is on, its gateway, and whether %s is up.", from, to, from, to)
	case KindTLS:
		return fmt.Sprintf("%s does not trust %s's certificate. A self-signed or private-CA certificate needs that CA trusted in %s; a name mismatch needs the name on the certificate.", from, to, from)
	case KindBadKey:
		return badKeyHint(from, to, toApp)
	case KindForbidden:
		return fmt.Sprintf("A reverse proxy or access rule in front of %s refused %s. Check its allow rules and that it accepts the Host name %s uses.", to, from, from)
	case KindNotFound:
		return fmt.Sprintf("%s is calling a path %s does not serve: check the URL base (for example /sonarr) on both sides.", from, to)
	case KindDuplicate:
		return fmt.Sprintf("%s already has an indexer with the name Prowlarr wants. In %s → Settings → Indexers, remove or rename the old \"(Prowlarr)\" entry, then run Sync App Indexers in Prowlarr.", to, to)
	case KindConflict:
		return fmt.Sprintf("%s refused the change. Its own log at the same time usually names the reason.", to)
	case KindRateLimit:
		return fmt.Sprintf("%s is limiting %s's requests. Lower the query rate or check the account's API limit.", to, from)
	case KindCDNOrigin:
		return "The site's own server is down behind its CDN. Nothing to fix locally; it usually recovers on its own."
	case KindServerError:
		return fmt.Sprintf("%s returned a server error. If it keeps happening, check %s's logs or status page.", to, to)
	case KindBadResponse:
		return fmt.Sprintf("%s sent a broken response. Usually temporary; if it repeats, check any proxy in between.", to)
	}
	return ""
}

// target is what is at the other end of a link: it decides where a key
// or login lives.
type target int

const (
	toApp    target = iota // Sonarr, Radarr or Prowlarr
	toClient               // a download client
	toSite                 // an indexer site or other outside service
)

// badKeyHint says where to fix a rejected key or login. Only the *arr apps
// have a key under Settings → General.
func badKeyHint(from, to string, t target) string {
	from, to = Display(from), Display(to)
	switch t {
	case toClient:
		return fmt.Sprintf("The download client refused %s's login. Check the user name, password or API key in %s → Settings → Download Clients.", from, from)
	case toSite:
		return fmt.Sprintf("%s refused %s's API key or login. Check the key or login %s has for it; an indexer's is in Prowlarr or under Settings → Indexers.", to, from, from)
	}
	return fmt.Sprintf("%s has a wrong or old API key for %s. Copy the current key from %s → Settings → General.", from, to, to)
}

func probeHint(s probe.Step, svc string) string {
	switch s.Kind {
	case "config":
		return "Fix the configured URL: http(s)://host[:port][/urlbase], with no user name or password in it."
	case "nxdomain", "dns_error", "dns_timeout":
		return hint(KindDNS, "Queue Goblin's machine", svc)
	case "timeout":
		return hint(KindTimeout, "Queue Goblin's machine", svc)
	case "refused", "reset":
		return hint(KindRefused, "Queue Goblin's machine", svc)
	case "unreachable":
		return hint(KindUnreachable, "Queue Goblin's machine", svc)
	case "untrusted", "name_mismatch", "expired", "tls_error":
		return hint(KindTLS, "Queue Goblin's machine", svc)
	case "expiring":
		return "Renew the certificate before it expires; every app that calls " + svc + " over HTTPS will fail once it does."
	case "forbidden":
		return hint(KindForbidden, "Queue Goblin", svc)
	case "not_found":
		return hint(KindNotFound, "Queue Goblin", svc)
	case "redirect":
		return "Configure the address the redirect points to, so no request (and no API key) depends on a redirect."
	case "proxy_error":
		return "The reverse proxy answers but " + Display(svc) + " behind it does not. Check that " + Display(svc) + " is running and the proxy points at the right port."
	}
	return ""
}
