package agent

import (
	"strings"
	"testing"
	"time"

	_ "time/tzdata"
)

func ts(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func mustCron(t *testing.T, expr, tz string) *CronSet {
	t.Helper()
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseCron(expr, loc)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMaySleep(t *testing.T) {
	now := ts(t, "2026-12-11T04:30:00Z")
	base := Rules{MinUptime: 120 * time.Second, Idle: 600 * time.Second, MinSleep: 600 * time.Second, CanWake: true}
	hourly := mustCron(t, "0 * * * *", "UTC")
	idleFacts := func(at time.Time) Facts {
		return Facts{Now: at, StartedAt: at.Add(-time.Hour), Status: &Status{}}
	}
	at := func(s string) time.Time { return ts(t, s) }

	tests := []struct {
		name     string
		rules    func(r *Rules)
		facts    func(f *Facts)
		sleep    bool
		code     string
		nextDue  string
		wakeAt   string
		reasonIn string
	}{
		{name: "idle, nothing due", sleep: true, code: CodeSleep},
		{name: "status unavailable", facts: func(f *Facts) { f.Status = nil }, code: CodeStatusUnavailable},
		{name: "queued", facts: func(f *Facts) { f.Status.Queued = 2 }, code: CodeBusy},
		{name: "running", facts: func(f *Facts) { f.Status.Running = 1 }, code: CodeBusy},
		{name: "problems do not block sleep", facts: func(f *Facts) { f.Status.Problems = []string{"job_failed"} }, sleep: true, code: CodeSleep},
		{name: "just started", facts: func(f *Facts) { f.StartedAt = now.Add(-119 * time.Second) }, code: CodeJustStarted},
		{name: "min uptime reached, but start counts as activity", facts: func(f *Facts) { f.StartedAt = now.Add(-120 * time.Second) }, code: CodeActive},
		{name: "idle since start", facts: func(f *Facts) { f.StartedAt = now.Add(-600 * time.Second) }, sleep: true, code: CodeSleep},
		{name: "recent activity", facts: func(f *Facts) { f.LastActivity = now.Add(-599 * time.Second) }, code: CodeActive},
		{name: "old activity", facts: func(f *Facts) { f.LastActivity = now.Add(-600 * time.Second) }, sleep: true, code: CodeSleep},
		{name: "activity before start does not shorten idle", facts: func(f *Facts) {
			f.StartedAt = now.Add(-300 * time.Second)
			f.LastActivity = now.Add(-24 * time.Hour)
		}, code: CodeActive},
		{name: "status due later", facts: func(f *Facts) { f.Status.NextDueAt = at("2026-12-11T06:00:00Z") },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T06:00:00Z", wakeAt: "2026-12-11T06:00:00Z"},
		{name: "status due within min sleep", facts: func(f *Facts) { f.Status.NextDueAt = now.Add(599 * time.Second) },
			code: CodeDueSoon, nextDue: "2026-12-11T04:39:59Z", wakeAt: "2026-12-11T04:39:59Z"},
		{name: "status due exactly min sleep away", facts: func(f *Facts) { f.Status.NextDueAt = now.Add(600 * time.Second) },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T04:40:00Z", wakeAt: "2026-12-11T04:40:00Z"},
		{name: "status overdue", facts: func(f *Facts) { f.Status.NextDueAt = now.Add(-time.Hour) }, code: CodeDueSoon},
		{name: "due but no waker", rules: func(r *Rules) { r.CanWake = false }, facts: func(f *Facts) { f.Status.NextDueAt = at("2026-12-11T06:00:00Z") },
			code: CodeNoWaker, nextDue: "2026-12-11T06:00:00Z", wakeAt: "2026-12-11T06:00:00Z"},
		{name: "no waker, nothing due", rules: func(r *Rules) { r.CanWake = false }, sleep: true, code: CodeSleep},
		{name: "no waker, cron due", rules: func(r *Rules) { r.CanWake = false; r.Cron = hourly }, code: CodeNoWaker},
		{name: "busy wins over everything", rules: func(r *Rules) { r.CanWake = false }, facts: func(f *Facts) {
			f.Status.Running = 1
			f.StartedAt = now
		}, code: CodeBusy},

		{name: "cron next hour", rules: func(r *Rules) { r.Cron = hourly },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T05:00:00Z", wakeAt: "2026-12-11T05:00:00Z"},
		{name: "cron with lead", rules: func(r *Rules) { r.Cron = hourly; r.Lead = 120 * time.Second },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T05:00:00Z", wakeAt: "2026-12-11T04:58:00Z"},
		{name: "lead brings the wake within min sleep", rules: func(r *Rules) { r.Cron = hourly; r.Lead = 120 * time.Second },
			facts: func(f *Facts) { *f = idleFacts(at("2026-12-11T04:49:00Z")) },
			code:  CodeDueSoon, nextDue: "2026-12-11T05:00:00Z", wakeAt: "2026-12-11T04:58:00Z"},
		{name: "same time without lead", rules: func(r *Rules) { r.Cron = hourly },
			facts: func(f *Facts) { *f = idleFacts(at("2026-12-11T04:49:00Z")) },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T05:00:00Z", wakeAt: "2026-12-11T05:00:00Z"},
		{name: "lead applies to the status's next due too", rules: func(r *Rules) { r.Lead = 120 * time.Second },
			facts: func(f *Facts) { f.Status.NextDueAt = at("2026-12-11T06:00:00Z") },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T06:00:00Z", wakeAt: "2026-12-11T05:58:00Z"},
		{name: "hold after cron time", rules: func(r *Rules) { r.Cron = hourly; r.Hold = 300 * time.Second },
			facts: func(f *Facts) { *f = idleFacts(at("2026-12-11T05:04:59Z")) },
			code:  CodeHolding, reasonIn: "until 2026-12-11T05:05:00Z"},
		{name: "hold at the cron time itself", rules: func(r *Rules) { r.Cron = hourly; r.Hold = 300 * time.Second },
			facts: func(f *Facts) { *f = idleFacts(at("2026-12-11T05:00:00Z")) }, code: CodeHolding},
		{name: "hold over", rules: func(r *Rules) { r.Cron = hourly; r.Hold = 300 * time.Second; r.Lead = 120 * time.Second },
			facts: func(f *Facts) { *f = idleFacts(at("2026-12-11T05:05:00Z")) },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T06:00:00Z", wakeAt: "2026-12-11T05:58:00Z"},
		{name: "no hold configured", rules: func(r *Rules) { r.Cron = hourly },
			facts: func(f *Facts) { *f = idleFacts(at("2026-12-11T05:00:00Z")) },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T06:00:00Z"},
		{name: "busy reported before hold", rules: func(r *Rules) { r.Cron = hourly; r.Hold = 300 * time.Second },
			facts: func(f *Facts) { *f = idleFacts(at("2026-12-11T05:01:00Z")); f.Status.Queued = 1 }, code: CodeBusy},
		{name: "earliest of status and cron: status", rules: func(r *Rules) { r.Cron = hourly },
			facts: func(f *Facts) { f.Status.NextDueAt = at("2026-12-11T04:45:00Z") },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T04:45:00Z"},
		{name: "earliest of status and cron: cron", rules: func(r *Rules) { r.Cron = hourly },
			facts: func(f *Facts) { f.Status.NextDueAt = at("2026-12-11T09:00:00Z") },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T05:00:00Z"},
		{name: "cron in WAKER_TZ", rules: func(r *Rules) { r.Cron = mustCron(t, "0 9 * * *", "Europe/Berlin") },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T08:00:00Z"},
		{name: "several cron expressions", rules: func(r *Rules) { r.Cron = mustCron(t, "0 9 * * *; 45 4 * * *", "UTC") },
			sleep: true, code: CodeSleep, nextDue: "2026-12-11T04:45:00Z"},
		{name: "cron that never fires", rules: func(r *Rules) { r.Cron = mustCron(t, "0 0 30 2 *", "UTC") },
			sleep: true, code: CodeSleep},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := base
			if tt.rules != nil {
				tt.rules(&r)
			}
			f := idleFacts(now)
			if tt.facts != nil {
				tt.facts(&f)
			}
			d := MaySleep(r, f)
			if d.Sleep != tt.sleep || d.Code != tt.code {
				t.Fatalf("got sleep=%v code=%s (%s), want sleep=%v code=%s", d.Sleep, d.Code, d.Reason, tt.sleep, tt.code)
			}
			if d.Reason == "" {
				t.Error("empty reason")
			}
			if tt.nextDue != "" && stamp(d.NextDue) != tt.nextDue {
				t.Errorf("next due %s, want %s", stamp(d.NextDue), tt.nextDue)
			}
			if tt.wakeAt != "" && stamp(d.WakeAt) != tt.wakeAt {
				t.Errorf("wake at %s, want %s", stamp(d.WakeAt), tt.wakeAt)
			}
			if tt.code == CodeSleep && tt.nextDue == "" && (!d.NextDue.IsZero() || !d.WakeAt.IsZero()) {
				t.Errorf("nothing should be due, got next %v wake %v", d.NextDue, d.WakeAt)
			}
			if tt.reasonIn != "" && !strings.Contains(d.Reason, tt.reasonIn) {
				t.Errorf("reason %q lacks %q", d.Reason, tt.reasonIn)
			}
		})
	}
}
