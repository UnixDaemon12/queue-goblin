package journey

import (
	"context"
	"slices"
	"sort"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/media"
)

// ServerProof is evidence for one current default non-4K server. It is never
// persisted or exposed through JSON. Evidence from a previous look is not reused.
type ServerProof struct {
	ServerID   int `json:"-"`
	Matched    int `json:"-"`
	Mismatched int `json:"-"`
}

// Proven requires two distinct item identities and no conflicting evidence.
// The caller must additionally compare ServerID with the live default at run time.
func (p ServerProof) Proven() bool { return p.ServerID >= 0 && p.Matched >= 2 && p.Mismatched == 0 }

func proofDefault(in Input, kind string) (int, bool) {
	if in.Seerr == nil || in.Seerr.ServersFailed[kind] != "" {
		return 0, false
	}
	id, n := 0, 0
	for _, s := range in.Seerr.Servers[kind] {
		if s.Default && !s.Is4K {
			id, n = s.ID, n+1
		}
	}
	return id, n == 1 && id >= 0
}

// serverProof reuses normal journey reads. Optional top-ups use no more than
// three additional reads per kind and never exceed the shared per-look limit.
func serverProof(ctx context.Context, in Input, apps map[string]Apps, items []*arr.ItemSummary, used int, rows []Journey) map[string]ServerProof {
	out := map[string]ServerProof{}
	for _, kind := range []string{"radarr", "sonarr"} {
		id, ok := proofDefault(in, kind)
		if !ok {
			continue
		}
		p := ServerProof{ServerID: id}
		seen := map[int]bool{}
		eligible := func(q media.Request) bool {
			return (q.Type == "movie" || q.Type == "tv") && appFor(q.Type) == kind && !q.Is4K && q.Media.ServiceID != nil && *q.Media.ServiceID == id && q.Media.ExternalID != nil && *q.Media.ExternalID > 0
		}
		observe := func(q media.Request, it *arr.ItemSummary) {
			if it == nil {
				return
			}
			ext := *q.Media.ExternalID
			expected, actual := q.Media.TmdbID, it.TmdbID
			if kind == "sonarr" {
				expected, actual = q.Media.TvdbID, it.TvdbID
			}
			// Absent identity is not evidence. An unexpected returned app id is
			// conflicting evidence, never a match, even if its external id agrees.
			if expected <= 0 || actual <= 0 {
				return
			}
			if expected != actual || it.ID != ext {
				p.Mismatched++
				return
			}
			if !seen[ext] {
				p.Matched++
				seen[ext] = true
			}
		}
		for i, q := range in.Seerr.Recent {
			if eligible(q) && i < len(items) {
				observe(q, items[i])
			}
		}
		if in.RequestProofTopUp && p.Matched < 2 && p.Mismatched == 0 && apps[kind] != nil && !in.Down[kind] &&
			slices.ContainsFunc(rows, func(j Journey) bool { return j.Service == kind && j.RetryCandidate() }) {
			order := make([]int, len(in.Seerr.Recent))
			for i := range order {
				order[i] = i
			}
			sort.SliceStable(order, func(i, j int) bool { return in.Seerr.Recent[order[i]].Created.After(in.Seerr.Recent[order[j]].Created) })
			attempts := map[int]bool{}
			n := 0
			for _, i := range order {
				q := in.Seerr.Recent[i]
				if !eligible(q) {
					continue
				}
				ext := *q.Media.ExternalID
				if attempts[ext] || seen[ext] || (i < len(items) && items[i] != nil) {
					continue
				}
				if n >= 3 || used >= maxLookups || p.Matched >= 2 || p.Mismatched > 0 || ctx.Err() != nil {
					break
				}
				attempts[ext] = true
				n++
				used++
				it, err := apps[kind].Item(ctx, ext)
				if err == nil {
					observe(q, &it)
				}
			}
		}
		out[kind] = p
	}
	return out
}
