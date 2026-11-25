package main

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/arr"
	"github.com/UnixDaemon12/queue-goblin/internal/redact"
	"github.com/UnixDaemon12/queue-goblin/internal/setup"
	"github.com/UnixDaemon12/queue-goblin/internal/trace"
)

const setupInterval = 30 * time.Minute

// setupCadence belongs to one immutable services stack. It retains only a
// sanitized diagnostic report and opaque client identities, never HTTP bodies,
// settings structs, keys or client pointers. It is not action authorization.
type setupCadence struct {
	mu             sync.Mutex
	clientIdentity string
	report         *setup.Report
}

func setupClientIdentity(clients []*arr.Client) string {
	ids := make([]string, len(clients))
	for i, c := range clients {
		ids[i] = fmt.Sprintf("%p", c)
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func cloneSetupReport(r setup.Report) setup.Report {
	r.Checks = slices.Clone(r.Checks)
	r.Apps = slices.Clone(r.Apps)
	r.Errors = slices.Clone(r.Errors)
	if r.Guide != nil {
		g := *r.Guide
		r.Guide = &g
	}
	return r
}

func cleanSetupReport(r setup.Report) setup.Report {
	r = cloneSetupReport(r)
	// App/Area/Status/Key are semantic identifiers; do not redact or change them.
	// All upstream-facing display strings are scrubbed before cache retention.
	for i := range r.Checks {
		c := &r.Checks[i]
		c.Name = trace.Clean(redact.Text(c.Name))
		c.Have = trace.Clean(redact.Text(c.Have))
		c.Want = trace.Clean(redact.Text(c.Want))
		c.Why = trace.Clean(redact.Text(c.Why))
		c.Where = trace.Clean(redact.Text(c.Where))
		c.Source = trace.Clean(redact.Text(c.Source))
	}
	for i := range r.Errors {
		r.Errors[i] = redact.Text(r.Errors[i])
	}
	return r
}

func (c *setupCadence) read(ctx context.Context, clients []*arr.Client, now time.Time, read func(context.Context, []*arr.Client) setup.Report) setup.Report {
	if c == nil {
		r := cleanSetupReport(read(ctx, clients))
		r.CheckedAt = now
		return r
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		return setup.Report{Worst: setup.Unknown, Errors: []string{"Settings check was canceled."}}
	}
	identity := setupClientIdentity(clients)
	if c.report != nil && identity == c.clientIdentity && !setup.RecheckRequested(ctx) {
		age := now.Sub(c.report.CheckedAt)
		if age >= 0 && age < setupInterval {
			return cloneSetupReport(*c.report)
		}
	}
	// Never retain an expired success behind an unsuccessful forced/due check.
	c.report = nil
	c.clientIdentity = ""
	r := cleanSetupReport(read(ctx, clients))
	r.CheckedAt = now
	known := r.Counts.Unknown == 0 && r.Worst != setup.Unknown
	for _, check := range r.Checks {
		if check.Status == setup.Unknown {
			known = false
		}
	}
	if ctx.Err() == nil && !now.IsZero() && len(r.Errors) == 0 && known {
		saved := cloneSetupReport(r)
		c.report = &saved
		c.clientIdentity = identity
	}
	return r
}

func (c *setupCadence) clear() {
	if c != nil {
		c.mu.Lock()
		c.report = nil
		c.clientIdentity = ""
		c.mu.Unlock()
	}
}
