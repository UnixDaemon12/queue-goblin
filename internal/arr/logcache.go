package arr

import (
	"encoding/binary"
	"hash/maphash"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/UnixDaemon12/queue-goblin/internal/redact"
)

// Redacting log records was most of a look's CPU (perf audit, 1.4): every
// look reads the newest 200 error records of each app, each exception with
// its whole stack trace, and redacted all of it. Two changes, both here:
//
//   - only an exception's first line is redacted, since it is the only line
//     shown (redact.FirstLine). The lines under it are never given to the
//     redaction and never reach a caller. This is never less safe than
//     redacting the whole exception: every rule that matches across a line
//     break starts before it, so it masks the same text on the first line,
//     and what it masked after the line break was never shown, except
//     where the mask itself pulled the next line's text into the shown line;
//   - each record is redacted once: Logs keeps each client's last redacted
//     entries by record id and redacts only the records it has not seen.
//
// Safety rules for the cache:
//   - it holds only redacted, shortened text, never what the app sent, not
//     even memory shared with it (redactLog copies): it outlives the look,
//     so it must never hold a secret, nor keep a raw stack trace alive. A
//     record is recognised by its id and a hash of the two texts the
//     redaction reads (the message and the exception's first line), with a
//     seed made for this process (hash/maphash), so a record whose text
//     changed under the same id (an app whose log was cleared and
//     refilled) is redacted again; a change below the first line is never
//     shown, so it is not redacted again. Two different texts with one hash
//     would show the other record's redacted text: a wrong line, never a
//     secret;
//   - it is bounded: each read replaces it with the first maxLogEntries
//     records that read returned;
//   - it belongs to one Client and goes when the Client goes (a weak
//     pointer and a cleanup), so a client built by a settings save starts
//     empty and two clients never share entries;
//   - a map is never changed once it is kept, so reads at the same time
//     need no lock: each builds its own and the last one kept wins.

// redactLogText is redact.Text. A variable so tests can see each text the
// log redaction is given; nothing else changes it.
var redactLogText = redact.Text

// rawLog is one record of /log as the app sends it.
type rawLog struct {
	ID            int       `json:"id"`
	Time          time.Time `json:"time"`
	Level         string    `json:"level"`
	Logger        string    `json:"logger"`
	Message       string    `json:"message"`
	ExceptionType string    `json:"exceptionType"`
	Exception     string    `json:"exception"`
}

// logCaches maps a weak pointer to each Client that has read logs to its
// *logCache.
var logCaches sync.Map

// logCache is one Client's last redacted log entries.
type logCache struct {
	last atomic.Pointer[map[int]cachedLog]
}

// cachedLog is one record's redacted text and the hash of what it was
// redacted from.
type cachedLog struct {
	sum                uint64
	message, exception string
}

// logCacheOf returns c's cache, made on first use. The entry is removed
// when c is collected.
func logCacheOf(c *Client) *logCache {
	k := weak.Make(c)
	if v, ok := logCaches.Load(k); ok {
		return v.(*logCache)
	}
	v, loaded := logCaches.LoadOrStore(k, &logCache{})
	if !loaded {
		runtime.AddCleanup(c, func(k weak.Pointer[Client]) { logCaches.Delete(k) }, k)
	}
	return v.(*logCache)
}

// shown returns the entries Logs shows for records, in their order. A
// record the last read returned with the same id and text takes its
// redacted text from then; every other record is redacted. The first
// maxLogEntries records are kept for the next read.
func (lc *logCache) shown(records []rawLog) []LogEntry {
	var prev map[int]cachedLog
	if p := lc.last.Load(); p != nil {
		prev = *p
	}
	next := make(map[int]cachedLog, min(len(records), maxLogEntries))
	out := make([]LogEntry, 0, len(records))
	for i, r := range records {
		sum := logSum(r.Message, firstLine(r.Exception))
		got, ok := prev[r.ID]
		if !ok || got.sum != sum {
			got = cachedLog{sum: sum}
			got.message, got.exception = redactLog(r.Message, r.Exception)
		}
		if i < maxLogEntries {
			next[r.ID] = got
		}
		out = append(out, LogEntry{Time: r.Time, Level: r.Level, Logger: r.Logger, Message: got.message, Exception: got.exception})
	}
	lc.last.Store(&next)
	return out
}

// redactLog is what Logs shows of a record's message and exception: the
// message joined into one line, and the exception's first line, each
// redacted and shortened, and each a copy. Where nothing needed masking
// the redaction gives back its input, and FirstLine and flatten slice it,
// so without the copy a kept line would keep the whole raw text alive, the
// stack trace under it included.
func redactLog(message, exception string) (string, string) {
	m := strings.Clone(redact.FirstLine(redactLogText(flatten(message)), maxLogText))
	var e string
	if line := firstLine(exception); line != "" {
		e = strings.Clone(redact.FirstLine(redactLogText(line), maxLogText))
	}
	return m, e
}

// firstLine is s up to its first line break, where redact.FirstLine cuts.
func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// logSeed is this process's seed for logSum.
var logSeed = maphash.MakeSeed()

// logSum is the hash of a record's message and exception's first line,
// each after its length, so where one ends and the other starts counts.
func logSum(message, exception string) uint64 {
	var h maphash.Hash
	h.SetSeed(logSeed)
	var n [16]byte
	binary.LittleEndian.PutUint64(n[:8], uint64(len(message)))
	binary.LittleEndian.PutUint64(n[8:], uint64(len(exception)))
	_, _ = h.Write(n[:])
	_, _ = h.WriteString(message)
	_, _ = h.WriteString(exception)
	return h.Sum64()
}
