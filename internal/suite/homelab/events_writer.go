package homelab

import (
	"sort"
	"time"
)

// EventsComplete is the cold-start rule for events: only a complete fetch
// counts, at a cold start and after it, since an events item has no member
// a writer marks stale. A source behind the view whose latest fetch
// failed or was incomplete, or that has not been read since its last
// restore, keeps the answer at complete: false. A paused or disabled
// source is not behind the view.
func EventsComplete(sources []Source) bool {
	for _, s := range sources {
		if s.Paused {
			continue
		}
		if latest, _ := s.state(); latest != FetchComplete {
			return false
		}
	}
	return true
}

// Held is one event the writer holds, in its recording order.
type Held struct {
	Event
	Seq      uint64    // recording order: a counter that never goes back
	Recorded time.Time // only for the resolution window's age
	Bytes    int       // its encoded size in a page, separator included (0: no byte cap)
}

// WindowOptions are the window's settings.
type WindowOptions struct {
	Now              time.Time
	ResolutionWindow time.Duration // 0: 24 hours (never less)
	MaxEvents        int           // 0: 500
	MaxBytes         int           // 0: 262,144 (applies when events carry Bytes)
	PageOverhead     int           // a page's bytes besides its events
	PerPage          int           // events per page; 0: one page
	// Since is the position a since stands for: the Seq of the first held
	// event at or after it. HasSince false serves as if absent.
	Since    uint64
	HasSince bool
	Partial  bool // the writer's sources are partial
}

// Window is what one events answer serves.
type Window struct {
	Served    []Held // in recording order
	Truncated int    // admitted events the caps cut
	Complete  bool   // false when an open event or an admitted resolution was cut, or the sources are partial
	// StandsAt is the position the answer's snapshot stands for: the Seq of
	// the oldest resolution cut, or End when none was.
	StandsAt uint64
	End      bool
}

func openLike(state string) bool { return state != "resolved" && state != "once" }

// EventsWindow chooses what an events answer serves: every open event
// (and one whose state reads unknown), the resolutions recorded within
// the resolution window, and every once-event; with since, the
// resolutions and once-events at or after its position instead, and still
// every open event. Over a cap it cuts once-events oldest first, then
// resolutions oldest first (newest first with since), then open events
// least severe first, first recorded first. Order is recording order,
// never time.
func EventsWindow(held []Held, o WindowOptions) Window {
	rw := o.ResolutionWindow
	if rw < 24*time.Hour {
		rw = 24 * time.Hour
	}
	maxEv := o.MaxEvents
	if maxEv <= 0 {
		maxEv = 500
	}
	maxBytes := o.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 262144
	}
	h := append([]Held(nil), held...)
	sort.SliceStable(h, func(i, j int) bool { return h[i].Seq < h[j].Seq })
	var opens, res, once []int
	byteCap := false
	for i, e := range h {
		if e.Bytes > 0 {
			byteCap = true
		}
		switch {
		case openLike(e.State):
			opens = append(opens, i)
		case e.State == "resolved":
			if o.HasSince {
				if e.Seq >= o.Since {
					res = append(res, i)
				}
			} else if o.Now.Sub(e.Recorded) <= rw {
				res = append(res, i)
			}
		default: // once
			if !o.HasSince || e.Seq >= o.Since {
				once = append(once, i)
			}
		}
	}
	// The cut order.
	var order []int
	order = append(order, once...)
	if o.HasSince {
		for i := len(res) - 1; i >= 0; i-- {
			order = append(order, res[i])
		}
	} else {
		order = append(order, res...)
	}
	op := append([]int(nil), opens...)
	sort.SliceStable(op, func(a, b int) bool {
		ea, eb := h[op[a]], h[op[b]]
		if ea.Severity != eb.Severity {
			return ea.Severity < eb.Severity
		}
		return ea.Seq < eb.Seq
	})
	order = append(order, op...)

	kept := map[int]bool{}
	bytes := 0
	for _, i := range order {
		kept[i] = true
		bytes += h[i].Bytes
	}
	n := len(order)
	fits := func() bool {
		if n > maxEv {
			return false
		}
		if !byteCap {
			return true
		}
		pages := 1
		if o.PerPage > 0 && n > 0 {
			pages = (n + o.PerPage - 1) / o.PerPage
		}
		return bytes+pages*o.PageOverhead <= maxBytes
	}
	w := Window{Complete: !o.Partial, End: true}
	var cutRes []uint64
	for _, i := range order {
		if fits() {
			break
		}
		kept[i] = false
		n--
		bytes -= h[i].Bytes
		w.Truncated++
		if openLike(h[i].State) {
			w.Complete = false
		} else if h[i].State == "resolved" {
			w.Complete = false
			cutRes = append(cutRes, h[i].Seq)
		}
	}
	if len(cutRes) > 0 {
		oldest := cutRes[0]
		for _, s := range cutRes {
			if s < oldest {
				oldest = s
			}
		}
		w.StandsAt, w.End = oldest, false
	}
	for i := range h {
		if kept[i] {
			w.Served = append(w.Served, h[i])
		}
	}
	return w
}

// EventsPage is one events answer a writer means to send.
type EventsPage struct {
	Head      Head
	Events    []Event
	Truncated uint64
}

// WriteEvents writes an events page: complete from the header and the
// cold-start rule over sources (when sources is not nil, complete stays
// true only when it was and every source is read), then self-tests the
// output with the strict reader.
func WriteEvents(p EventsPage, sources []Source) ([]byte, error) {
	if sources != nil {
		p.Head.Complete = p.Head.Complete && EventsComplete(sources)
	}
	v := headerValue(p.Head)
	ea := make([]Value, 0, len(p.Events))
	for _, e := range p.Events {
		ea = append(ea, writeEvent(e))
	}
	v = v.Add("events", Arr(ea...))
	if p.Truncated > 0 {
		v = v.Add("truncated", Num(p.Truncated))
	}
	b := Encode(v)
	if len(b) > MaxPageBytes {
		return nil, ErrPageTooLarge
	}
	if c := SelfTest(b, "events"); c != "" {
		return nil, ErrSelfTest
	}
	return b, nil
}

func writeEvent(e Event) Value {
	v := Obj().Add("id", Str(e.ID)).Add("tool", Str(e.Tool)).Add("type", Str(e.Type)).Add("state", Str(e.State)).
		Add("severity", Str(e.Severity.String())).Add("code", Str(e.CodeName))
	if e.Entity != "" {
		v = v.Add("entity", Str(e.Entity))
	}
	if e.App != "" {
		v = v.Add("app", Str(e.App))
	}
	if len(e.Counts) > 0 {
		keys := make([]string, 0, len(e.Counts))
		for k := range e.Counts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		cv := Obj()
		for _, k := range keys {
			cv = cv.Add(k, Num(e.Counts[k]))
		}
		v = v.Add("counts", cv)
	}
	return v.Add("time", Str(e.Time))
}

// EventBytes gives an event's encoded size in a page, its separator
// included, for the window's byte cap.
func EventBytes(e Event) int { return len(Encode(writeEvent(e))) + 1 }
