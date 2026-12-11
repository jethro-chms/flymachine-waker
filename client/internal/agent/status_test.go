package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestParseStatus(t *testing.T) {
	good := []struct {
		name, in string
		want     Status
	}{
		{"full", `{"next_due_at": "2026-12-11T05:00:00Z", "queued": 2, "running": 1, "problems": ["a", "b"]}`,
			Status{NextDueAt: time.Date(2026, 12, 11, 5, 0, 0, 0, time.UTC), Queued: 2, Running: 1, Problems: []string{"a", "b"}}},
		{"null due, no problems key", `{"next_due_at": null, "queued": 0, "running": 0}`, Status{}},
		{"due absent, offset time, extra keys, whitespace", "\n {\"next_due_at\": \"2026-12-11T06:00:00+01:00\", \"queued\": 0, \"running\": 0, \"problems\": [], \"extra\": true}\n",
			Status{NextDueAt: time.Date(2026, 12, 11, 5, 0, 0, 0, time.UTC)}},
	}
	for _, tt := range good {
		t.Run(tt.name, func(t *testing.T) {
			s, err := ParseStatus([]byte(tt.in))
			if err != nil {
				t.Fatal(err)
			}
			if !s.NextDueAt.Equal(tt.want.NextDueAt) || s.Queued != tt.want.Queued || s.Running != tt.want.Running ||
				strings.Join(s.Problems, ",") != strings.Join(tt.want.Problems, ",") {
				t.Fatalf("got %+v, want %+v", *s, tt.want)
			}
		})
	}

	bad := map[string]string{
		"empty":          ``,
		"not json":       `Warning: foo`,
		"array":          `[]`,
		"null":           `null`,
		"truncated":      `{"queued": 0, "running"`,
		"trailing junk":  `{"queued": 0, "running": 0} extra`,
		"two objects":    `{"queued": 0, "running": 0}{"queued": 0, "running": 0}`,
		"missing queued": `{"running": 0}`,
		"string count":   `{"queued": "0", "running": 0}`,
		"negative":       `{"queued": -1, "running": 0}`,
		"bad time":       `{"next_due_at": "tomorrow", "queued": 0, "running": 0}`,
		"problems type":  `{"queued": 0, "running": 0, "problems": "x"}`,
	}
	for name, in := range bad {
		t.Run(name, func(t *testing.T) {
			if s, err := ParseStatus([]byte(in)); err == nil {
				t.Fatalf("accepted %q as %+v", in, *s)
			}
		})
	}
}

func TestRunStatus(t *testing.T) {
	ctx := context.Background()

	s, err := RunStatus(ctx, helperArgv(t, "good"), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if s.Queued != 1 || !s.Busy() || len(s.Problems) != 1 || stamp(s.NextDueAt) != "2026-12-11T05:00:00Z" {
		t.Fatalf("got %+v", *s)
	}

	if _, err := RunStatus(ctx, helperArgv(t, "junk"), 10*time.Second); err == nil || !strings.Contains(err.Error(), "JSON") {
		t.Fatalf("junk output: %v", err)
	}
	if _, err := RunStatus(ctx, helperArgv(t, "fail"), 10*time.Second); err == nil || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "database unreachable") {
		t.Fatalf("non-zero exit: %v", err)
	}
	start := time.Now()
	if _, err := RunStatus(ctx, helperArgv(t, "hang"), 200*time.Millisecond); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("timeout took %s", d)
	}
	if _, err := RunStatus(ctx, []string{"/nonexistent/status-command"}, time.Second); err == nil {
		t.Fatal("missing command accepted")
	}
}
