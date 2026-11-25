package server

import (
	"github.com/UnixDaemon12/queue-goblin/internal/action"
	"github.com/UnixDaemon12/queue-goblin/internal/journey"
)

// requestRetryView is display-only. Eligibility always comes from the backend's
// current offers; presentation never infers permission from journey metadata.
type requestRetryView struct {
	Offered bool
	Message string
}

func (v *fixitView) RequestRetry(j journey.Journey) requestRetryView {
	if !v.On || !v.s.cfg.Actions.Has(action.Requests) || j.ID <= 0 || j.ID > 1<<31-1 || j.Stage != journey.StageNotSent {
		return requestRetryView{}
	}
	if v.Blocked != "" {
		return requestRetryView{Message: v.Blocked}
	}
	if recent := v.Recent("seerr", "request", j.ID); recent != "" {
		return requestRetryView{Message: recent}
	}
	if gate := v.Gate("seerr"); gate != "" {
		return requestRetryView{Message: gate}
	}
	if j.Note != "" {
		return requestRetryView{Message: "Not checked now. Retry in Seerr."}
	}
	if v.Offered("requests", "seerr", "request", j.ID, 0, 0) {
		return requestRetryView{Offered: true}
	}
	return requestRetryView{Message: "Retry safety is unknown. Check in Seerr."}
}
