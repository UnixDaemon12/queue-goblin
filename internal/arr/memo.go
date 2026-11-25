package arr

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
)

// A look memo lets one look read each answer once: several checks read the
// same paths (indexers, health, disk space, root folders, download
// clients), and without it each read went to the app again.
//
// Safety rules:
//   - only getOnce reads through a memo, and only the look's repeated reads
//     may call it (the memo guard's memoizedReads list, where a reviewer
//     sees it). get, the read every other function uses, never memoizes,
//     so a fix-it action's live read never takes an answer the look read
//     earlier, even if a look's context reached it;
//   - it lives only in a context made by WithLookMemo, so a context
//     without one (a page, a trace, a fix-it action) never memoizes;
//   - an entry is keyed on the Client itself (its base URL, app and key
//     never change), the method (always GET), the path and the query as
//     url.Values.Encode writes it (keys sorted), so two apps, or two
//     clients of one app, never share an answer;
//   - calls made at the same moment share one read and its outcome, a
//     failure included; a failure is never kept: the next call reads again;
//   - streamed library listings (each) are never memoized, and an answer
//     read through the memo is read whole (it is kept as bytes);
//   - raw configuration bodies may contain credentials excluded by decoded
//     allowlists. They stay private to this bounded memo until the look ends;
//     they are never attached to a snapshot or logged;
//   - after end, the context memoizes nothing and retains no answer. Dropping
//     these references is not secure heap erasure; in-flight callers finish
//     under their own contexts.

// maxMemo bounds the bytes of answers one look keeps; past it, an answer is
// passed to the callers waiting for it but not kept. A variable so tests
// can lower it.
var maxMemo = 16 << 20

type memoKey struct {
	c      *Client
	method string
	path   string
	query  string
}

// memoEntry is one read, in flight or done.
type memoEntry struct {
	done    chan struct{} // closed when the read ended
	body    []byte        // the answer, when err is nil
	err     error
	retry   bool // the reader's own context ended: a waiter reads again
	waiting int  // callers waiting on done (under lookMemo.mu)
}

type lookMemo struct {
	mu      sync.Mutex
	ended   bool
	size    int // bytes of answers kept
	entries map[memoKey]*memoEntry
}

type memoCtxKey struct{}

// WithLookMemo returns a context under which a Client's getOnce reads are
// sent to the app once per client, path and query: calls at the same time
// share the read in flight and its outcome, and later calls take its
// answer. A failure is never kept. Reads by get are never memoized. end
// drops the answers; after it, the context memoizes nothing. Each look
// makes its own: a memo is never shared between looks.
func WithLookMemo(ctx context.Context) (context.Context, func()) {
	m := &lookMemo{entries: map[memoKey]*memoEntry{}}
	return context.WithValue(ctx, memoCtxKey{}, m), m.end
}

func memoFrom(ctx context.Context) *lookMemo {
	m, _ := ctx.Value(memoCtxKey{}).(*lookMemo)
	return m
}

func (m *lookMemo) end() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ended, m.entries, m.size = true, nil, 0
}

// getOnce is get through the look memo in ctx, when there is one (see the
// safety rules above). Without one it is get.
func (c *Client) getOnce(ctx context.Context, path string, q url.Values, out any) error {
	if m := memoFrom(ctx); m != nil {
		return m.answer(ctx, c, path, q, out)
	}
	return c.get(ctx, path, q, out)
}

// answer is get through the memo. A kept answer decodes as a fresh read
// would. Callers waiting on a read share its outcome: a failure the reader
// got is theirs too, unless the reader's own context ended, when each
// waiter reads for itself. A failure is never kept, so a later call reads
// again.
func (m *lookMemo) answer(ctx context.Context, c *Client, path string, q url.Values, out any) error {
	key := memoKey{c: c, method: http.MethodGet, path: path, query: q.Encode()}
	for {
		m.mu.Lock()
		if m.ended {
			m.mu.Unlock()
			return c.get(ctx, path, q, out)
		}
		e, inFlight := m.entries[key]
		if !inFlight {
			e = &memoEntry{done: make(chan struct{})}
			m.entries[key] = e
			m.mu.Unlock()
			return m.read(ctx, c, path, q, key, e, out)
		}
		e.waiting++
		m.mu.Unlock()
		select {
		case <-e.done:
		case <-ctx.Done():
			m.leave(e)
			return fmt.Errorf("%s: GET %s failed: %w", c.flavor, path, ctx.Err())
		}
		m.leave(e)
		if e.err == nil {
			return c.unmarshal(path, e.body, out)
		}
		if !e.retry || ctx.Err() != nil {
			return e.err
		}
		// The reader gave up for its own reason; this caller may not have.
	}
}

func (m *lookMemo) leave(e *memoEntry) {
	m.mu.Lock()
	e.waiting--
	m.mu.Unlock()
}

// read makes the read for key, decodes it into out, then hands the answer
// to the callers waiting for it. The answer is kept only when it is JSON
// and fits maxMemo; an error never is.
func (m *lookMemo) read(ctx context.Context, c *Client, path string, q url.Values, key memoKey, e *memoEntry, out any) error {
	body, err := c.readWhole(ctx, path, q)
	if err == nil {
		// Wrong-shaped JSON is a failed read too: do not retain it and
		// suppress a later recovery for the rest of this look.
		if decodeErr := json.Unmarshal(body, target(out)); decodeErr != nil {
			body, err = nil, c.notJSON(path)
		}
	}
	m.mu.Lock()
	e.body, e.err = body, err
	e.retry = err != nil && ctx.Err() != nil
	if err == nil && !m.ended && m.size+len(body) <= maxMemo {
		m.size += len(body)
	} else if m.entries[key] == e {
		delete(m.entries, key)
	}
	m.mu.Unlock()
	close(e.done)
	if err != nil {
		return err
	}
	return nil
}

// readWhole reads one answer whole, at most maxBody bytes, with get's
// errors.
func (c *Client) readWhole(ctx context.Context, path string, q url.Values) ([]byte, error) {
	resp, err := c.open(ctx, c.hc, path, q)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, c.readFailure(path, err)
	}
	if len(body) > maxBody {
		return nil, c.tooLarge(path)
	}
	return body, nil
}

// unmarshal decodes a kept answer into out.
func (c *Client) unmarshal(path string, body []byte, out any) error {
	if err := json.Unmarshal(body, target(out)); err != nil {
		return c.notJSON(path)
	}
	return nil
}
