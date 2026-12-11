package agent

import (
	"fmt"
	"time"
)

// Rules are the fixed inputs of the may-sleep decision.
type Rules struct {
	MinUptime time.Duration
	Idle      time.Duration
	MinSleep  time.Duration
	Lead      time.Duration
	Hold      time.Duration
	Cron      *CronSet // nil if WAKER_CRON is unset
	CanWake   bool     // a waker is configured
}

// Facts are the changing inputs of the may-sleep decision.
type Facts struct {
	Now          time.Time
	StartedAt    time.Time // when the agent started (or resumed)
	Status       *Status   // nil if unavailable
	LastActivity time.Time // mtime of WAKER_ACTIVITY_FILE, zero if unset or missing
}

// Decision codes; a change of code is logged.
const (
	CodeStatusUnavailable = "status_unavailable"
	CodeBusy              = "busy"
	CodeHolding           = "holding"
	CodeJustStarted       = "just_started"
	CodeActive            = "active"
	CodeDueSoon           = "due_soon"
	CodeNoWaker           = "no_waker"
	CodeSleep             = "sleep"
)

// Decision is whether the Machine may sleep now, and why.
type Decision struct {
	Sleep   bool
	Code    string
	Reason  string
	NextDue time.Time // earliest of the status's next_due_at and the next cron time; zero if nothing is due
	WakeAt  time.Time // NextDue - Lead; zero if nothing is due
}

// MaySleep decides whether the Machine may sleep. It is pure: everything it
// depends on is in r and f.
func MaySleep(r Rules, f Facts) Decision {
	no := func(code, format string, args ...any) Decision {
		return Decision{Code: code, Reason: fmt.Sprintf(format, args...)}
	}
	if f.Status == nil {
		return no(CodeStatusUnavailable, "the status is unavailable")
	}
	if f.Status.Busy() {
		return no(CodeBusy, "%d queued, %d running", f.Status.Queued, f.Status.Running)
	}
	if t, ok := r.Cron.LastWithin(f.Now, r.Hold); ok {
		return no(CodeHolding, "holding for the cron time %s until %s", stamp(t), stamp(t.Add(r.Hold)))
	}
	if up := f.Now.Sub(f.StartedAt); up < r.MinUptime {
		return no(CodeJustStarted, "up for %s, less than %s", up.Round(time.Second), r.MinUptime)
	}
	last := f.StartedAt
	if f.LastActivity.After(last) {
		last = f.LastActivity
	}
	if f.Now.Sub(last) < r.Idle {
		return no(CodeActive, "activity at %s, not idle for %s yet", stamp(last), r.Idle)
	}

	d := Decision{NextDue: f.Status.NextDueAt}
	if c := r.Cron.Next(f.Now); !c.IsZero() && (d.NextDue.IsZero() || c.Before(d.NextDue)) {
		d.NextDue = c
	}
	if d.NextDue.IsZero() {
		d.Sleep, d.Code, d.Reason = true, CodeSleep, "nothing is due"
		return d
	}
	d.WakeAt = d.NextDue.Add(-r.Lead)
	if d.WakeAt.Sub(f.Now) < r.MinSleep {
		d.Code = CodeDueSoon
		d.Reason = fmt.Sprintf("due at %s (wake at %s), within %s", stamp(d.NextDue), stamp(d.WakeAt), r.MinSleep)
		return d
	}
	if !r.CanWake {
		d.Code = CodeNoWaker
		d.Reason = fmt.Sprintf("due at %s but no waker is configured (WAKER_URL, WAKER_KEY)", stamp(d.NextDue))
		return d
	}
	d.Sleep, d.Code = true, CodeSleep
	d.Reason = fmt.Sprintf("due at %s, wake at %s", stamp(d.NextDue), stamp(d.WakeAt))
	return d
}

// stamp formats t for logs and the API: RFC 3339, UTC, whole seconds.
func stamp(t time.Time) string { return t.UTC().Truncate(time.Second).Format(time.RFC3339) }
