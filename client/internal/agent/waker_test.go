package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type wakerRequest struct {
	Method, Path, Auth, ContentType string
	Body                            map[string]any
}

// fakeWaker records requests and answers with the status its code
// function returns (200 when nil).
type fakeWaker struct {
	mu   sync.Mutex
	reqs []wakerRequest
	code func(path string) int
	srv  *httptest.Server
}

func newFakeWaker(t *testing.T) *fakeWaker {
	f := &fakeWaker{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("body %q: %v", raw, err)
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, wakerRequest{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), body})
		code := f.code
		f.mu.Unlock()
		if code != nil {
			if c := code(r.URL.Path); c != 200 {
				http.Error(w, `{"error":"nope"}`, c)
				return
			}
		}
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeWaker) requests() []wakerRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]wakerRequest(nil), f.reqs...)
}

func (f *fakeWaker) setCode(code func(path string) int) {
	f.mu.Lock()
	f.code = code
	f.mu.Unlock()
}

func TestWakerHeartbeat(t *testing.T) {
	f := newFakeWaker(t)
	w := NewWakerClient(f.srv.URL+"/", "secret-test-key", "my-app", "abc123")
	ctx := context.Background()
	if err := w.Heartbeat(ctx, true, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := w.Heartbeat(ctx, false, []string{"status_unavailable"}, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	reqs := f.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests", len(reqs))
	}
	r := reqs[0]
	if r.Method != "POST" || r.Path != "/v1/machines/my-app/abc123/heartbeat" || r.Auth != "Bearer secret-test-key" || r.ContentType != "application/json" {
		t.Fatalf("request %+v", r)
	}
	if r.Body["healthy"] != true || r.Body["silence_after_s"] != 3600.0 {
		t.Fatalf("body %v", r.Body)
	}
	if p, ok := r.Body["problems"].([]any); !ok || len(p) != 0 {
		t.Fatalf("problems %v", r.Body["problems"])
	}
	b := reqs[1].Body
	if b["healthy"] != false || b["silence_after_s"] != 90.0 {
		t.Fatalf("body %v", b)
	}
	if p, _ := b["problems"].([]any); len(p) != 1 || p[0] != "status_unavailable" {
		t.Fatalf("problems %v", b["problems"])
	}
}

func TestWakerSleep(t *testing.T) {
	f := newFakeWaker(t)
	w := NewWakerClient(f.srv.URL+"/prefix", "k", "my-app", "abc123")
	ctx := context.Background()
	wake := time.Date(2026, 12, 11, 15, 58, 0, 500, time.FixedZone("AEDT", 11*3600))
	if err := w.Sleep(ctx, wake, "https://my-app.fly.dev/", 1800*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := w.Sleep(ctx, time.Time{}, "https://my-app.fly.dev/", 60*time.Second); err != nil {
		t.Fatal(err)
	}
	reqs := f.requests()
	if reqs[0].Path != "/prefix/v1/machines/my-app/abc123/sleep" || reqs[0].Auth != "Bearer k" {
		t.Fatalf("request %+v", reqs[0])
	}
	b := reqs[0].Body
	if b["wake_at"] != "2026-12-11T04:58:00Z" || b["wake_url"] != "https://my-app.fly.dev/" || b["heartbeat_within_s"] != 1800.0 {
		t.Fatalf("body %v", b)
	}
	b = reqs[1].Body
	if v, present := b["wake_at"]; !present || v != nil || b["heartbeat_within_s"] != 60.0 {
		t.Fatalf("body %v", b)
	}
}

func TestWakerErrors(t *testing.T) {
	f := newFakeWaker(t)
	w := NewWakerClient(f.srv.URL, "k", "my-app", "abc123")
	ctx := context.Background()
	for _, code := range []int{400, 401, 404, 500, 503} {
		f.setCode(func(string) int { return code })
		err := w.Heartbeat(ctx, true, nil, time.Hour)
		if err == nil || !strings.Contains(err.Error(), http.StatusText(code)) {
			t.Errorf("HTTP %d: %v", code, err)
		}
		if err := w.Sleep(ctx, time.Time{}, "https://my-app.fly.dev/", time.Hour); err == nil {
			t.Errorf("HTTP %d accepted for sleep", code)
		}
	}
	f.srv.Close()
	if err := w.Heartbeat(ctx, true, nil, time.Hour); err == nil {
		t.Error("unreachable waker accepted")
	}
}

func TestWakerTimeout(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	w := NewWakerClient(srv.URL, "k", "my-app", "abc123")
	if w.HTTP.Timeout != 15*time.Second {
		t.Fatalf("timeout %s", w.HTTP.Timeout)
	}
	w.HTTP.Timeout = 100 * time.Millisecond
	if err := w.Heartbeat(context.Background(), true, nil, time.Hour); err == nil {
		t.Fatal("hung waker accepted")
	}
}
