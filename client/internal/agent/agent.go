package agent

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"
)

// Agent runs the loop: status, heartbeat, may-sleep, sleep, stop.
type Agent struct {
	cfg     *Config
	out     io.Writer
	now     func() time.Time
	status  func(ctx context.Context) (*Status, error)
	waker   *WakerClient // nil if no waker is configured
	stopper Stopper

	// After a successful stop request the agent stays alive, so it does not
	// race the shutdown; if the Machine is still running after stopGrace, or
	// was suspended and resumed, it starts over.
	stopGrace time.Duration
	pollEvery time.Duration
	clockGap  func(since time.Time) time.Duration // wall-clock time not seen by the monotonic clock

	startedAt     time.Time
	healthSent    bool // a heartbeat has been sent since start (or resume)
	lastHealth    string
	lastHeartbeat time.Time
	lastCode      string
	lastStatusErr string
	lastSleepErr  string
	lastStopErr   string
}

// New returns an agent for cfg that logs to out.
func New(cfg *Config, out io.Writer) *Agent {
	a := &Agent{
		cfg:       cfg,
		out:       out,
		now:       time.Now,
		stopper:   NewStopper(cfg),
		stopGrace: 5 * time.Minute,
		pollEvery: 5 * time.Second,
		clockGap: func(since time.Time) time.Duration {
			return time.Now().Round(0).Sub(since.Round(0)) - time.Since(since)
		},
	}
	a.status = func(ctx context.Context) (*Status, error) {
		if cfg.StatusCmd == nil {
			return &Status{}, nil
		}
		return RunStatus(ctx, cfg.StatusCmd, StatusTimeout)
	}
	if cfg.WakerConfigured() {
		a.waker = NewWakerClient(cfg.WakerURL, cfg.WakerKey, cfg.App, cfg.Machine)
	}
	a.startedAt = a.now()
	return a
}

// Run loops every WAKER_LOOP until ctx is cancelled (SIGTERM/SIGINT).
func (a *Agent) Run(ctx context.Context) {
	a.logf("started: %s", a.summary())
	for {
		if a.step(ctx) {
			a.waitAfterStop(ctx)
		}
		t := time.NewTimer(a.cfg.Loop)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// step runs one iteration; it reports whether the Machine was stopped.
func (a *Agent) step(ctx context.Context) bool {
	now := a.now()
	st := a.readStatus(ctx)
	if ctx.Err() != nil {
		return false
	}
	a.heartbeat(ctx, now, st)

	d := MaySleep(a.rules(), Facts{Now: now, StartedAt: a.startedAt, Status: st, LastActivity: a.lastActivity()})
	if d.Code != a.lastCode {
		a.lastCode = d.Code
		verb, note := "may not sleep", ""
		if d.Sleep {
			verb = "may sleep"
		}
		if !a.cfg.Sleep {
			note = " (stopping disabled)"
		}
		a.logf("%s: %s%s", verb, d.Reason, note)
	}
	if !d.Sleep || !a.cfg.Sleep || ctx.Err() != nil {
		return false
	}

	if a.waker != nil {
		if err := a.waker.Sleep(ctx, d.WakeAt, a.cfg.WakeURL, a.cfg.HeartbeatWithin); err != nil {
			if msg := err.Error(); msg != a.lastSleepErr {
				a.lastSleepErr = msg
				a.logf("not stopping, the waker was not told: %v (retrying every %s)", err, a.cfg.Loop)
			}
			return false
		}
		a.lastSleepErr = ""
		if d.WakeAt.IsZero() {
			a.logf("waker told: sleeping, nothing to wake for")
		} else {
			a.logf("waker told: sleeping, wake at %s", stamp(d.WakeAt))
		}
	}
	if err := a.stopper.Stop(ctx); err != nil {
		if msg := err.Error(); msg != a.lastStopErr {
			a.lastStopErr = msg
			a.logf("stop failed, staying up: %v", err)
		}
		// The waker now believes the Machine is asleep: correct that.
		a.healthSent = false
		return false
	}
	a.lastStopErr = ""
	a.logf("stop requested (%s)", a.stopper)
	return true
}

func (a *Agent) rules() Rules {
	return Rules{
		MinUptime: a.cfg.MinUptime,
		Idle:      a.cfg.Idle,
		MinSleep:  a.cfg.MinSleep,
		Lead:      a.cfg.Lead,
		Hold:      a.cfg.Hold,
		Cron:      a.cfg.Cron,
		CanWake:   a.waker != nil,
	}
}

func (a *Agent) readStatus(ctx context.Context) *Status {
	st, err := a.status(ctx)
	msg := ""
	if err != nil {
		msg = err.Error()
		st = nil
	}
	if msg != a.lastStatusErr {
		if err != nil {
			a.logf("status unavailable: %v", err)
		} else {
			a.logf("status available again")
		}
		a.lastStatusErr = msg
	}
	return st
}

// heartbeat tells the waker the Machine is awake, on a change of health and
// every WAKER_HEARTBEAT_EVERY. A failed heartbeat is retried next loop.
func (a *Agent) heartbeat(ctx context.Context, now time.Time, st *Status) {
	if a.waker == nil {
		return
	}
	// Right after boot the status may be unreadable because the app is still
	// starting (e.g. its database): that alone is not reported.
	if st == nil && now.Sub(a.startedAt) < a.cfg.MinUptime {
		return
	}
	var problems []string
	if st == nil {
		problems = []string{CodeStatusUnavailable}
	} else {
		problems = st.Problems
	}
	healthy := len(problems) == 0
	health := strings.Join(problems, ", ")
	changed := !a.healthSent || health != a.lastHealth
	if !changed && now.Sub(a.lastHeartbeat) < a.cfg.HeartbeatEvery {
		return
	}
	if err := a.waker.Heartbeat(ctx, healthy, problems, a.cfg.SilenceAfter); err != nil {
		a.logf("heartbeat failed: %v", err)
		return
	}
	if changed {
		if healthy {
			a.logf("heartbeat: healthy")
		} else {
			a.logf("heartbeat: unhealthy: %s", health)
		}
	}
	a.healthSent, a.lastHealth, a.lastHeartbeat = true, health, now
}

func (a *Agent) lastActivity() time.Time {
	if a.cfg.ActivityFile == "" {
		return time.Time{}
	}
	fi, err := os.Stat(a.cfg.ActivityFile)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// waitAfterStop keeps the agent alive after a stop request until the
// shutdown signals it (ctx done). If the Machine is still running after
// stopGrace, or comes back from a suspension, the agent starts over.
func (a *Agent) waitAfterStop(ctx context.Context) {
	since := time.Now()
	grace := time.NewTimer(a.stopGrace)
	defer grace.Stop()
	poll := time.NewTicker(a.pollEvery)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-grace.C:
			a.logf("still running %s after the stop request; starting over", a.stopGrace)
			a.restart()
			return
		case <-poll.C:
			if a.clockGap(since) > 30*time.Second {
				a.logf("resumed after a suspension; starting over")
				a.restart()
				return
			}
		}
	}
}

// restart treats the agent as freshly started: uptime and idleness count
// from now, and the next loop sends a heartbeat and logs its decision.
func (a *Agent) restart() {
	a.startedAt = a.now()
	a.healthSent = false
	a.lastCode = ""
}

func (a *Agent) summary() string {
	c := a.cfg
	var parts []string
	if c.Sleep {
		stop := string(c.Stop)
		if c.Stop == StopCommand {
			stop = fmt.Sprintf("command %q", c.StopCommand)
		}
		parts = append(parts, "stopping enabled ("+stop+")")
	} else {
		parts = append(parts, "stopping disabled")
	}
	if a.waker != nil {
		host := c.WakerURL
		if u, err := url.Parse(c.WakerURL); err == nil {
			host = u.Host
		}
		parts = append(parts, fmt.Sprintf("waker %s for %s/%s, wake URL %s", host, c.App, c.Machine, c.WakeURL))
	} else {
		parts = append(parts, "no waker")
	}
	if c.StatusCmd != nil {
		parts = append(parts, fmt.Sprintf("status command %q", c.StatusCmd))
	}
	if c.Cron != nil {
		parts = append(parts, fmt.Sprintf("cron %q in %s (lead %s, hold %s)", c.Cron.String(), c.Location, c.Lead, c.Hold))
	}
	if c.Sleep && a.waker == nil && (c.StatusCmd != nil || c.Cron != nil) {
		parts = append(parts, "warning: without a waker the Machine never sleeps while anything is due")
	}
	return strings.Join(parts, "; ")
}

func (a *Agent) logf(format string, args ...any) {
	fmt.Fprintf(a.out, "%s flymachine-waker: %s\n", a.now().UTC().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

// Logf writes one log line, as the agent does.
func (a *Agent) Logf(format string, args ...any) { a.logf(format, args...) }
