package hosts

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/UnixDaemon12/queue-goblin/internal/hidden"
)

const pveName = "Proxmox"

// ProxmoxConfig is how to reach Proxmox VE. It prints as
// "hosts.ProxmoxConfig", for every fmt verb and in log/slog (String,
// GoString, Format, LogValue); where fmt prints the fields instead, the
// token's secret is a hidden.Text.
type ProxmoxConfig struct {
	URL         string      // https://pve.lan:8006
	TokenID     string      // user@realm!tokenname
	TokenSecret hidden.Text // the token's UUID
	TLS         TLS
}

// String gives "hosts.ProxmoxConfig", never the token.
func (c ProxmoxConfig) String() string { return "hosts.ProxmoxConfig" }

// GoString gives the same as String.
func (c ProxmoxConfig) GoString() string { return c.String() }

// Format gives the same as String for every verb and flag.
func (c ProxmoxConfig) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// LogValue gives the same as String in log/slog.
func (c ProxmoxConfig) LogValue() slog.Value { return slog.StringValue(c.String()) }

// ProxmoxClient reads one Proxmox VE cluster (or single node).
type ProxmoxClient struct {
	w web
}

var tokenID = regexp.MustCompile(`^[^\s@!=:]+@[A-Za-z0-9][A-Za-z0-9._-]*![A-Za-z][A-Za-z0-9._-]*$`)

// NewProxmox checks the config and builds a client.
func NewProxmox(cfg ProxmoxConfig) (*ProxmoxClient, error) {
	u, err := url.Parse(strings.TrimSpace(cfg.URL))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("%s: URL must be https with a host, like https://pve.lan:8006", pveName)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%s: URL must not contain credentials", pveName)
	}
	u.RawQuery, u.Fragment = "", ""
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/api2/json")
	id := strings.TrimSpace(cfg.TokenID)
	if !tokenID.MatchString(id) {
		return nil, fmt.Errorf("%s: the token ID must look like user@realm!tokenname", pveName)
	}
	secret := strings.TrimSpace(cfg.TokenSecret.Value())
	switch {
	case secret == "":
		return nil, fmt.Errorf("%s: the token secret is empty", pveName)
	case strings.Contains(secret, "="):
		return nil, fmt.Errorf("%s: the token secret should be the UUID alone, without the token ID", pveName)
	case strings.IndexFunc(secret, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return nil, fmt.Errorf("%s: the token secret has a space or line break", pveName)
	}
	tc, err := cfg.TLS.config(pveName)
	if err != nil {
		return nil, err
	}
	header := "PVEAPIToken=" + id + "=" + secret
	auth := func(r *http.Request) { r.Header.Set("Authorization", header) }
	hints := map[int]string{
		http.StatusUnauthorized: "the API token was refused",
		http.StatusForbidden:    "the token lacks permission; give it the PVEAuditor role on /",
	}
	return &ProxmoxClient{w: newWeb(pveName, u, newTransport(tc), auth, hints)}, nil
}

// Cluster is one read of Proxmox.
type Cluster struct {
	Version string  `json:"version"`
	Nodes   []Node  `json:"nodes"`
	Guests  []Guest `json:"guests"` // templates left out
}

// Node is one Proxmox node.
type Node struct {
	Name   string `json:"name"`
	Status string `json:"status"` // online, offline or unknown
}

// Guest is one VM or LXC container.
type Guest struct {
	Kind    string   `json:"kind"` // "vm" or "lxc"
	VMID    int      `json:"vmid"`
	Name    string   `json:"name,omitempty"`
	Node    string   `json:"node"`
	Status  string   `json:"status"` // running, stopped, paused, unknown, …
	Uptime  int64    `json:"uptime,omitempty"`
	Lock    string   `json:"lock,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	HAState string   `json:"haState,omitempty"`
	// NodeOffline is set when the guest's node is offline, so its status
	// is not known.
	NodeOffline bool `json:"nodeOffline,omitempty"`
}

// pveResource is one entry of /cluster/resources. Only these fields are
// decoded.
type pveResource struct {
	Type     string   `json:"type"`
	Node     string   `json:"node"`
	VMID     flexInt  `json:"vmid"`
	Name     *string  `json:"name"`
	Status   string   `json:"status"`
	Uptime   flexInt  `json:"uptime"`
	Template flexBool `json:"template"`
	Lock     string   `json:"lock"`
	Tags     *string  `json:"tags"`
	HAState  string   `json:"hastate"`
}

// Read asks Proxmox for its version, nodes and guests.
func (p *ProxmoxClient) Read(ctx context.Context) (Cluster, error) {
	var ver struct {
		Data struct {
			Version string `json:"version"`
		} `json:"data"`
	}
	if err := p.w.get(ctx, "/api2/json/version", nil, &ver); err != nil {
		return Cluster{}, err
	}
	var nodes, guests struct {
		Data []pveResource `json:"data"`
	}
	if err := p.w.get(ctx, "/api2/json/cluster/resources", url.Values{"type": {"node"}}, &nodes); err != nil {
		return Cluster{}, err
	}
	if err := p.w.get(ctx, "/api2/json/cluster/resources", url.Values{"type": {"vm"}}, &guests); err != nil {
		return Cluster{}, err
	}
	// Without the role, Proxmox answers with empty lists rather than 403.
	if len(nodes.Data) == 0 && len(guests.Data) == 0 {
		return Cluster{}, fmt.Errorf("%s: the token sees no nodes or guests; give it the PVEAuditor role on /", pveName)
	}
	return buildCluster(ver.Data.Version, nodes.Data, guests.Data), nil
}

func buildCluster(version string, nodes, guests []pveResource) Cluster {
	c := Cluster{Version: clean(version, 40), Nodes: []Node{}, Guests: []Guest{}}
	offline := map[string]bool{}
	for _, n := range nodes {
		if n.Type != "node" || n.Node == "" {
			continue
		}
		st := lower(n.Status, "unknown")
		c.Nodes = append(c.Nodes, Node{Name: clean(n.Node, 64), Status: st})
		offline[n.Node] = st == "offline"
	}
	sort.Slice(c.Nodes, func(i, j int) bool { return c.Nodes[i].Name < c.Nodes[j].Name })
	for _, r := range guests {
		kind := map[string]string{"qemu": KindVM, "lxc": KindLXC}[r.Type]
		if kind == "" || bool(r.Template) || r.VMID <= 0 {
			continue
		}
		g := Guest{Kind: kind, VMID: int(r.VMID), Node: clean(r.Node, 64), Status: lower(r.Status, "unknown"),
			Uptime: int64(r.Uptime), Lock: lower(r.Lock, ""), HAState: lower(r.HAState, ""), NodeOffline: offline[r.Node]}
		if r.Name != nil {
			g.Name = clean(*r.Name, 64)
		}
		if r.Tags != nil {
			for _, t := range strings.FieldsFunc(*r.Tags, func(r rune) bool { return r == ';' || r == ',' || unicode.IsSpace(r) }) {
				g.Tags = append(g.Tags, clean(strings.ToLower(t), 64))
			}
		}
		if g.Status != "running" {
			g.Uptime = 0
		}
		c.Guests = append(c.Guests, g)
	}
	sort.Slice(c.Guests, func(i, j int) bool { return c.Guests[i].VMID < c.Guests[j].VMID })
	return c
}

func lower(s, empty string) string {
	s = clean(strings.ToLower(s), 32)
	if s == "" {
		return empty
	}
	return s
}

// label is how a guest is named in a sentence: "VM 101 (sonarr)".
func (g Guest) label() string {
	kind := "VM"
	if g.Kind == KindLXC {
		kind = "LXC"
	}
	if g.Name == "" {
		return fmt.Sprintf("%s %d", kind, g.VMID)
	}
	return fmt.Sprintf("%s %d (%s)", kind, g.VMID, g.Name)
}

// lockPhrase says why a guest is locked: "locked for a backup".
func lockPhrase(lock string) string {
	switch lock {
	case "backup":
		return "locked for a backup"
	case "migrate":
		return "locked for a migration"
	case "snapshot":
		return "locked for a snapshot"
	case "snapshot-delete":
		return "locked while a snapshot is removed"
	case "rollback":
		return "locked for a rollback"
	case "clone":
		return "locked for a clone"
	case "create":
		return "locked while it is created"
	}
	return "locked (" + lock + ")"
}

func guestPlacement(s Service, g Guest, how string) Placement {
	p := Placement{Service: s.Kind, Source: SourceProxmox, Kind: g.Kind, ID: fmt.Sprint(g.VMID), Name: g.Name,
		Node: g.Node, State: g.Status, Uptime: g.Uptime, Lock: g.Lock, Match: how}
	at := ""
	if g.Node != "" {
		at = " on " + g.Node
	}
	switch {
	case g.NodeOffline:
		p.Status, p.Summary = Unknown, fmt.Sprintf("Node %s is offline, so Queue Goblin cannot see %s.", g.Node, g.label())
	case g.Status == "running" && g.Lock != "":
		p.Status, p.Summary = Info, fmt.Sprintf("%s is %s.", g.label(), lockPhrase(g.Lock))
	case g.Status == "running" && g.HAState == "error":
		p.Status, p.Summary = Warn, fmt.Sprintf("HA reports an error for %s.", g.label())
	case g.Status == "running":
		p.Status, p.Summary = OK, fmt.Sprintf("%s%s is running.", g.label(), at)
	case g.Status == "paused" || g.Status == "suspended":
		p.Status, p.Summary = Warn, fmt.Sprintf("%s%s is %s.", g.label(), at, g.Status)
	case g.Status == "stopped" && g.Lock != "":
		p.Status, p.Summary = Warn, fmt.Sprintf("%s is stopped and %s.", g.label(), lockPhrase(g.Lock))
	case g.Status == "stopped":
		p.Status, p.Summary = Fail, fmt.Sprintf("%s%s is stopped.", g.label(), at)
	default:
		p.Status, p.Summary = Unknown, fmt.Sprintf("Proxmox does not know the state of %s.", g.label())
	}
	return p
}
