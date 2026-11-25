package paths

import (
	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/links"
)

// Reconcile gives the "download clients" links Queue Goblin's own folder verdict
// where it has one. Sonarr and Radarr raise an error for any download
// folder they cannot see, including one the client simply has not created
// yet; when every such warning on a link is about a client Queue Goblin has
// checked, the link takes the checked status instead, with the evidence
// kept. Links with any other evidence (connection errors, log entries) are
// left as they are. links.FolderWarning tells the warnings apart, so the
// words links shows and the reading here stay in one place.
func Reconcile(ls []links.Link, r Report) []links.Link {
	out := make([]links.Link, len(ls))
	copy(out, ls)
	for i, l := range out {
		if l.To != "download clients" || l.Layer != "app" || len(l.Evidence) == 0 {
			continue
		}
		status, explained := OK, true
		for _, e := range l.Evidence {
			if !links.FolderWarning(e) {
				explained = false
				break
			}
			row, ok := rowFor(r, l.From, e)
			if !ok {
				explained = false
				break
			}
			status = worse(status, row.Status)
		}
		if !explained {
			continue
		}
		out[i].Status, out[i].Kind = links.Status(status), FoldersKind
		switch status {
		case OK:
			// The app still shows its warning until it checks again.
			out[i].Status = links.Status(Info)
			out[i].Summary = "Queue Goblin can see the folder now; the app's warning is out of date; see Downloads"
		case Info:
			out[i].Summary = "only a folder the client has not created yet; see Downloads"
		default:
			out[i].Summary = "folder warnings checked by Queue Goblin; see Downloads"
		}
	}
	return out
}

// FoldersKind marks a link whose status comes from Queue Goblin's folder check;
// the downloads findings already describe it, so lists can skip it.
const FoldersKind = "folders"

// rowFor finds the checked row for the client a health message names.
func rowFor(r Report, service, message string) (Row, bool) {
	var clients []arr.DownloadClient
	for _, row := range r.Rows {
		if row.Service == service {
			clients = append(clients, arr.DownloadClient{Name: row.Client})
		}
	}
	name := namedClient(message, clients)
	for _, row := range r.Rows {
		if row.Service == service && name != "" && row.Client == name && row.Status != Unknown {
			return row, true
		}
	}
	return Row{}, false
}
