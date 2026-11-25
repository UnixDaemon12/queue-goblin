package notify

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/UnixDaemon12/queue-goblin/internal/digest"
	"github.com/UnixDaemon12/queue-goblin/internal/journal"
)

// The weekly digest is a message type of its own, like the security
// summary. Its budget is fixed, not a setting: at most one digest in
// DigestEvery. It is outside MaxPerHour, so it never takes a slot a failure
// needs and a full cap never holds it back, and it never reads or changes
// the open problems that recovery alerts rely on. It goes through the
// usual retries (after 2 s and 5 s), and follows the same brief rules as
// every alert.

// DigestEvery is the digest budget: at most one weekly digest in this time.
// A guarantee, not a setting.
const DigestEvery = 6 * 24 * time.Hour

// ErrDigestBudget is returned when a digest was delivered less than
// DigestEvery ago: nothing is sent.
var ErrDigestBudget = errors.New("notify: weekly digest not sent: one went out less than 6 days ago")

// digestSent is when each alert budget last delivered a digest, by budget,
// so it follows the budget through Carry (a notifier built from saved
// settings takes the budget over whole). Guarded by the budget's mu.
var digestSent sync.Map // *budget -> time.Time

// DigestSent is when this alert budget last delivered a weekly digest (as
// the send began), or zero.
func (n *Notifier) DigestSent() time.Time {
	n.mu.Lock()
	defer n.mu.Unlock()
	if t, ok := digestSent.Load(n.budget); ok {
		return t.(time.Time)
	}
	return time.Time{}
}

// SendDigest sends a weekly digest: full (names, reasons, problem texts
// and the link to Queue Goblin) or brief (counts only), as every alert. It
// returns ErrDigestBudget, sending nothing, when a digest went out less
// than DigestEvery ago. A digest that is not delivered leaves the budget as
// it was, so it can be tried again.
func (n *Notifier) SendDigest(ctx context.Context, d *digest.Digest) error {
	brief := n.brief(ctx)
	n.mu.Lock()
	prev, had := digestSent.Load(n.budget)
	if had && n.now().Sub(prev.(time.Time)) < DigestEvery {
		n.mu.Unlock()
		return ErrDigestBudget
	}
	// Held from here, so two digests at once cannot both pass.
	mine := n.now()
	digestSent.Store(n.budget, mine)
	n.mu.Unlock()

	link := ""
	if n.link != nil && !brief {
		link = n.link.String()
	}
	title, body := d.Text(digest.Options{Brief: brief, Clean: n.clean, Link: link})
	m := Message{Title: n.clean(title), Body: body, Status: journal.Info, Priority: 2, Href: link}
	err := n.retry(ctx, m)
	if err != nil {
		// Not delivered: give the budget back, unless another digest has
		// taken it since.
		n.mu.Lock()
		if cur, ok := digestSent.Load(n.budget); ok && cur.(time.Time).Equal(mine) {
			if had {
				digestSent.Store(n.budget, prev)
			} else {
				digestSent.Delete(n.budget)
			}
		}
		n.mu.Unlock()
	}
	return err
}
