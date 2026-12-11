package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// StatusTimeout is how long the status command may run.
const StatusTimeout = 30 * time.Second

// Status is what the status command reports.
type Status struct {
	NextDueAt time.Time // zero if nothing is due
	Queued    int
	Running   int
	Problems  []string
}

// Busy reports whether work is queued or running.
func (s *Status) Busy() bool { return s.Queued > 0 || s.Running > 0 }

// ParseStatus parses the status command's output: one JSON object
// {"next_due_at": RFC 3339 | null, "queued": n, "running": n, "problems": [codes]}.
func ParseStatus(out []byte) (*Status, error) {
	var raw struct {
		NextDueAt *string  `json:"next_due_at"`
		Queued    *int     `json:"queued"`
		Running   *int     `json:"running"`
		Problems  []string `json:"problems"`
	}
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("output is not a JSON object")
	}
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, fmt.Errorf("output is not valid JSON: %v", err)
	}
	if raw.Queued == nil || raw.Running == nil {
		return nil, errors.New(`output lacks "queued" or "running"`)
	}
	if *raw.Queued < 0 || *raw.Running < 0 {
		return nil, errors.New(`"queued" and "running" must not be negative`)
	}
	s := &Status{Queued: *raw.Queued, Running: *raw.Running}
	if raw.NextDueAt != nil {
		t, err := time.Parse(time.RFC3339, *raw.NextDueAt)
		if err != nil {
			return nil, fmt.Errorf(`"next_due_at" %q is not RFC 3339`, *raw.NextDueAt)
		}
		s.NextDueAt = t.UTC()
	}
	for _, p := range raw.Problems {
		if p = strings.TrimSpace(p); p != "" {
			s.Problems = append(s.Problems, p)
		}
	}
	return s, nil
}

// RunStatus runs argv (no shell) with a timeout and parses its output. Any
// failure means the status is unavailable.
func RunStatus(ctx context.Context, argv []string, timeout time.Duration) (*Status, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// A child left holding the pipes must not keep us waiting.
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("status command timed out after %s", timeout)
	}
	if err != nil {
		return nil, fmt.Errorf("status command failed: %v%s", err, excerpt(stderr.Bytes()))
	}
	s, err := ParseStatus(stdout.Bytes())
	if err != nil {
		return nil, fmt.Errorf("status command: %v", err)
	}
	return s, nil
}

// excerpt formats the start of a command's output for a log line.
func excerpt(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if s == "" {
		return ""
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return ": " + s
}
