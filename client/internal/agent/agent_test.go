package agent

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeStopper struct {
	calls  int
	err    error
	onStop func()
}

func (s *fakeStopper) Stop(context.Context) error {
	s.calls++
	if s.onStop != nil {
		s.onStop()
	}
	return s.err
}

func (s *fakeStopper) String() string { return "fake" }

type harness struct {
	a       *Agent
	now     time.Time
	status  *Status
	statErr error
	waker   *fakeWaker
	stopper *fakeStopper
	log     *bytes.Buffer
}

// newHarness returns an agent started at 04:00Z with a fake clock, status,
// waker and stopper. cfg changes the configuration before the agent is made.
func newHarness(t *testing.T, cfg func(c *Config)) *harness {
	t.Helper()
	h := &harness{now: time.Date(2026, 12, 11, 4, 0, 0, 0, time.UTC), status: &Status{}, waker: newFakeWaker(t), stopper: &fakeStopper{}, log: &bytes.Buffer{}}
	c, err := LoadConfig(env(map[string]string{
		"WAKER_URL": h.waker.srv.URL, "WAKER_KEY": "test-key", "WAKER_SLEEP": "1",
		"FLY_APP_NAME": "my-app", "FLY_MACHINE_ID": "abc123",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg != nil {
		cfg(c)
	}
	h.a = New(c, h.log)
	h.a.now = func() time.Time { return h.now }
	h.a.startedAt = h.now
	h.a.status = func(context.Context) (*Status, error) {
		if h.statErr != nil {
			return nil, h.statErr
		}
		s := *h.status
		return &s, nil
	}
	h.a.stopper = h.stopper
	return h
}

func (h *harness) step(t *testing.T, at time.Duration) bool {
	t.Helper()
	h.now = time.Date(2026, 12, 11, 4, 0, 0, 0, time.UTC).Add(at)
	return h.a.step(context.Background())
}

func paths(reqs []wakerRequest) string {
	var p []string
	for _, r := range reqs {
		p = append(p, r.Path[strings.LastIndex(r.Path, "/")+1:])
	}
	return strings.Join(p, ",")
}

func TestHeartbeatCadence(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Sleep = false })
	h.step(t, 0)
	h.step(t, 30*time.Second)
	if got := paths(h.waker.requests()); got != "heartbeat" {
		t.Fatalf("first loops: %s", got)
	}
	h.status.Problems = []string{"backup_failed"}
	h.step(t, 60*time.Second)
	h.step(t, 90*time.Second)
	reqs := h.waker.requests()
	if len(reqs) != 2 || reqs[1].Body["healthy"] != false {
		t.Fatalf("on health change: %+v", reqs)
	}
	h.step(t, 359*time.Second)
	if len(h.waker.requests()) != 2 {
		t.Fatal("heartbeat before WAKER_HEARTBEAT_EVERY")
	}
	h.step(t, 360*time.Second)
	if len(h.waker.requests()) != 3 {
		t.Fatal("no heartbeat after WAKER_HEARTBEAT_EVERY")
	}
	h.status.Problems = nil
	h.step(t, 390*time.Second)
	reqs = h.waker.requests()
	if len(reqs) != 4 || reqs[3].Body["healthy"] != true {
		t.Fatalf("recovery: %+v", reqs)
	}
	if !strings.Contains(h.log.String(), "heartbeat: unhealthy: backup_failed") {
		t.Errorf("log:\n%s", h.log)
	}
}

func TestHeartbeatStatusUnavailable(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Sleep = false })
	h.statErr = errors.New("status command failed: exit status 1")
	h.step(t, 0)
	h.step(t, 119*time.Second)
	if n := len(h.waker.requests()); n != 0 {
		t.Fatalf("%d heartbeats while booting", n)
	}
	h.step(t, 120*time.Second)
	reqs := h.waker.requests()
	if len(reqs) != 1 || reqs[0].Body["healthy"] != false {
		t.Fatalf("%+v", reqs)
	}
	if p, _ := reqs[0].Body["problems"].([]any); len(p) != 1 || p[0] != "status_unavailable" {
		t.Fatalf("problems %v", reqs[0].Body["problems"])
	}
	if strings.Count(h.log.String(), "status unavailable") != 1 {
		t.Errorf("status error should be logged once:\n%s", h.log)
	}
}

func TestHeartbeatRetriedAfterFailure(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Sleep = false })
	h.waker.setCode(func(string) int { return 503 })
	h.step(t, 0)
	h.waker.setCode(nil)
	h.step(t, 30*time.Second)
	if n := len(h.waker.requests()); n != 2 {
		t.Fatalf("%d requests, want a retry", n)
	}
	h.step(t, 60*time.Second)
	if n := len(h.waker.requests()); n != 2 {
		t.Fatalf("%d requests after a successful heartbeat", n)
	}
}

func TestSleepThenStop(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Lead = 120 * time.Second })
	h.status.NextDueAt = time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)

	if h.step(t, 0) || h.stopper.calls != 0 {
		t.Fatal("stopped right after start")
	}
	h.waker.setCode(func(p string) int {
		if strings.HasSuffix(p, "/sleep") {
			return 500
		}
		return 200
	})
	if h.step(t, 600*time.Second) || h.stopper.calls != 0 {
		t.Fatal("stopped although the waker refused the sleep")
	}
	h.waker.setCode(nil)
	h.stopper.onStop = func() {
		if got := paths(h.waker.requests()); !strings.HasSuffix(got, "sleep") {
			t.Errorf("stop before a successful sleep call: %s", got)
		}
	}
	if !h.step(t, 630*time.Second) || h.stopper.calls != 1 {
		t.Fatal("did not stop")
	}
	reqs := h.waker.requests()
	last := reqs[len(reqs)-1]
	if last.Body["wake_at"] != "2026-12-11T05:58:00Z" || last.Body["wake_url"] != "https://my-app.fly.dev/" || last.Body["heartbeat_within_s"] != 1800.0 {
		t.Fatalf("sleep body %v", last.Body)
	}
	if !strings.Contains(h.log.String(), "may sleep: due at 2026-12-11T06:00:00Z") {
		t.Errorf("log:\n%s", h.log)
	}
}

func TestStopFailureHeartbeatsAgain(t *testing.T) {
	h := newHarness(t, nil)
	h.stopper.err = errors.New("Machines API answered 500")
	h.step(t, 0)
	if h.step(t, 600*time.Second) || h.stopper.calls != 1 {
		t.Fatal("stop failure reported as stopped")
	}
	h.stopper.err = nil
	h.status.Running = 1
	h.step(t, 630*time.Second)
	if got := paths(h.waker.requests()); got != "heartbeat,heartbeat,sleep,heartbeat" {
		t.Fatalf("requests %s", got)
	}
}

func TestNoWakerNothingDueStops(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.WakerURL, c.WakerKey = "", "" })
	h.a.waker = nil
	if !h.step(t, 600*time.Second) || h.stopper.calls != 1 {
		t.Fatal("did not stop")
	}
	if n := len(h.waker.requests()); n != 0 {
		t.Fatalf("%d waker requests without a waker", n)
	}
}

func TestNoWakerSomethingDueStaysUp(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.WakerURL, c.WakerKey = "", "" })
	h.a.waker = nil
	h.status.NextDueAt = time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	if h.step(t, 600*time.Second) || h.stopper.calls != 0 {
		t.Fatal("stopped with something due and no waker")
	}
	if !strings.Contains(h.log.String(), "no waker is configured") {
		t.Errorf("log:\n%s", h.log)
	}
}

func TestSleepDisabled(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Sleep = false })
	if h.step(t, 600*time.Second) || h.stopper.calls != 0 {
		t.Fatal("stopped with WAKER_SLEEP unset")
	}
	if got := paths(h.waker.requests()); got != "heartbeat" {
		t.Fatalf("requests %s", got)
	}
	if !strings.Contains(h.log.String(), "may sleep: nothing is due (stopping disabled)") {
		t.Errorf("log:\n%s", h.log)
	}
}

func TestActivityFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "access.log")
	h := newHarness(t, func(c *Config) { c.ActivityFile = file })
	if err := os.WriteFile(file, []byte("GET /\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 11, 4, 0, 0, 0, time.UTC)
	if err := os.Chtimes(file, start.Add(500*time.Second), start.Add(500*time.Second)); err != nil {
		t.Fatal(err)
	}
	if h.step(t, 1000*time.Second) {
		t.Fatal("stopped 500 s after a user request")
	}
	if !h.step(t, 1100*time.Second) {
		t.Fatal("did not stop 600 s after the last user request")
	}

	// A missing file falls back to the agent's start.
	os.Remove(file)
	h.a.restart()
	if h.step(t, 1100*time.Second+599*time.Second) {
		t.Fatal("stopped before WAKER_IDLE after start")
	}
}

func TestDecisionLoggedOnChange(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Sleep = false })
	for i := range 4 {
		h.step(t, time.Duration(i)*30*time.Second)
	}
	if n := strings.Count(h.log.String(), "may not sleep"); n != 1 {
		t.Fatalf("%d decision lines:\n%s", n, h.log)
	}
	line := strings.SplitN(h.log.String(), "\n", 2)[0]
	if !strings.HasPrefix(line, "2026-12-11T04:00:00Z flymachine-waker: ") {
		t.Fatalf("line %q", line)
	}
}

func TestWaitAfterStop(t *testing.T) {
	t.Run("signal", func(t *testing.T) {
		h := newHarness(t, nil)
		h.a.stopGrace = time.Hour
		h.a.pollEvery = time.Millisecond
		ctx, cancel := context.WithCancel(context.Background())
		h.a.stopper.(*fakeStopper).onStop = cancel
		h.step(t, 600*time.Second)
		started := h.a.startedAt
		h.a.waitAfterStop(ctx)
		if !h.a.startedAt.Equal(started) {
			t.Fatal("restarted after the shutdown signal")
		}
	})
	t.Run("still running", func(t *testing.T) {
		h := newHarness(t, nil)
		h.a.stopGrace = 10 * time.Millisecond
		h.step(t, 600*time.Second)
		h.now = h.now.Add(time.Minute)
		h.a.waitAfterStop(context.Background())
		if !h.a.startedAt.Equal(h.now) || h.a.healthSent {
			t.Fatal("did not start over")
		}
		if h.step(t, 700*time.Second) {
			t.Fatal("stopped again before WAKER_MIN_UPTIME")
		}
		if got := paths(h.waker.requests()); got != "heartbeat,sleep,heartbeat" {
			t.Fatalf("requests %s", got)
		}
	})
	t.Run("resumed", func(t *testing.T) {
		h := newHarness(t, func(c *Config) { c.Stop = StopFlySuspend })
		h.a.stopGrace = time.Hour
		h.a.pollEvery = time.Millisecond
		h.a.clockGap = func(time.Time) time.Duration { return time.Hour }
		done := make(chan struct{})
		go func() { h.a.waitAfterStop(context.Background()); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("did not notice the resume")
		}
		if !strings.Contains(h.log.String(), "resumed after a suspension") {
			t.Errorf("log:\n%s", h.log)
		}
	})
}

func TestRunExitsOnSignal(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Sleep = false })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.a.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}
