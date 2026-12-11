package agent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"time"
)

// Bounds on a stop request and a stop command.
const (
	FlyStopTimeout     = time.Minute
	CommandStopTimeout = 5 * time.Minute
)

// Stopper stops the Machine (or asks for it to be stopped).
type Stopper interface {
	Stop(ctx context.Context) error
	String() string
}

// NewStopper returns the stopper for cfg.Stop.
func NewStopper(cfg *Config) Stopper {
	switch cfg.Stop {
	case StopCommand:
		return &CommandStopper{Argv: cfg.StopCommand, Timeout: CommandStopTimeout}
	case StopFlySuspend:
		return &FlyStopper{Socket: cfg.FlyAPISocket, App: cfg.App, Machine: cfg.Machine, Action: "suspend", Timeout: FlyStopTimeout}
	default:
		return &FlyStopper{Socket: cfg.FlyAPISocket, App: cfg.App, Machine: cfg.Machine, Action: "stop", Timeout: FlyStopTimeout}
	}
}

// FlyStopper asks Fly to stop or suspend this Machine through the Machine's
// own Machines API socket, which needs no token.
type FlyStopper struct {
	Socket  string // /.fly/api
	App     string
	Machine string
	Action  string // "stop" or "suspend"
	Timeout time.Duration
}

func (s *FlyStopper) String() string { return "fly-" + s.Action }

// Stop sends POST http://flaps/v1/apps/{app}/machines/{machine}/{action}.
func (s *FlyStopper) Stop(ctx context.Context) error {
	client := &http.Client{
		Timeout: s.Timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", s.Socket)
			},
		},
	}
	defer client.CloseIdleConnections()
	u := "http://flaps/v1/apps/" + url.PathEscape(s.App) + "/machines/" + url.PathEscape(s.Machine) + "/" + s.Action
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %v", s, err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s: Machines API answered %s%s", s, resp.Status, excerpt(text))
	}
	return nil
}

// CommandStopper runs a command (no shell) that shuts the Machine down,
// e.g. a process manager's "down".
type CommandStopper struct {
	Argv    []string
	Timeout time.Duration
}

func (s *CommandStopper) String() string { return fmt.Sprintf("command %q", s.Argv) }

// Stop runs the command; a non-zero exit is a failure.
func (s *CommandStopper) Stop(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, s.Argv[0], s.Argv[1:]...)
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("%s timed out after %s", s, s.Timeout)
		}
		return fmt.Errorf("%s failed: %v%s", s, err, excerpt(out.Bytes()))
	}
	return nil
}
