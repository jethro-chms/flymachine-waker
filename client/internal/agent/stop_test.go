package agent

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// flapsServer serves HTTP on a Unix socket, like the Machine's /.fly/api.
type flapsServer struct {
	socket string
	mu     sync.Mutex
	calls  []string
	code   int
}

func newFlapsServer(t *testing.T) *flapsServer {
	f := &flapsServer{socket: filepath.Join(t.TempDir(), "api"), code: 200}
	ln, err := net.Listen("unix", f.socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls = append(f.calls, r.Method+" "+r.Host+" "+r.URL.Path)
		code := f.code
		f.mu.Unlock()
		w.WriteHeader(code)
		w.Write([]byte(`{"ok":true}`))
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return f
}

func (f *flapsServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func TestFlyStop(t *testing.T) {
	f := newFlapsServer(t)
	cfg := &Config{FlyAPISocket: f.socket, App: "my-app", Machine: "abc123"}
	ctx := context.Background()

	cfg.Stop = StopFly
	if err := NewStopper(cfg).Stop(ctx); err != nil {
		t.Fatal(err)
	}
	cfg.Stop = StopFlySuspend
	if err := NewStopper(cfg).Stop(ctx); err != nil {
		t.Fatal(err)
	}
	got := f.recorded()
	want := []string{"POST flaps /v1/apps/my-app/machines/abc123/stop", "POST flaps /v1/apps/my-app/machines/abc123/suspend"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %q, want %q", got, want)
	}

	f.mu.Lock()
	f.code = 412
	f.mu.Unlock()
	if err := NewStopper(cfg).Stop(ctx); err == nil || !strings.Contains(err.Error(), "412") {
		t.Fatalf("412 accepted: %v", err)
	}
}

func TestFlyStopNoSocket(t *testing.T) {
	s := &FlyStopper{Socket: filepath.Join(t.TempDir(), "missing"), App: "a", Machine: "m", Action: "stop", Timeout: time.Second}
	if err := s.Stop(context.Background()); err == nil {
		t.Fatal("missing socket accepted")
	}
}

func TestCommandStop(t *testing.T) {
	ctx := context.Background()
	if err := (&CommandStopper{Argv: helperArgv(t, "ok"), Timeout: 10 * time.Second}).Stop(ctx); err != nil {
		t.Fatal(err)
	}
	err := (&CommandStopper{Argv: helperArgv(t, "fail"), Timeout: 10 * time.Second}).Stop(ctx)
	if err == nil || !strings.Contains(err.Error(), "database unreachable") {
		t.Fatalf("failing command: %v", err)
	}
	if err := (&CommandStopper{Argv: helperArgv(t, "hang"), Timeout: 200 * time.Millisecond}).Stop(ctx); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("hanging command: %v", err)
	}
}
