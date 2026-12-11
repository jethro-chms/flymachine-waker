package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// WakerTimeout bounds each request to the waker.
const WakerTimeout = 15 * time.Second

// WakerClient talks to the waker's machine endpoints.
type WakerClient struct {
	BaseURL string // WAKER_URL
	Key     string // WAKER_KEY
	App     string
	Machine string
	HTTP    *http.Client
}

// NewWakerClient returns a client with the standard timeout.
func NewWakerClient(baseURL, key, app, machine string) *WakerClient {
	return &WakerClient{BaseURL: baseURL, Key: key, App: app, Machine: machine, HTTP: &http.Client{Timeout: WakerTimeout}}
}

type heartbeatBody struct {
	Healthy       bool     `json:"healthy"`
	Problems      []string `json:"problems"`
	SilenceAfterS int64    `json:"silence_after_s"`
}

type sleepBody struct {
	WakeAt           *string `json:"wake_at"`
	WakeURL          string  `json:"wake_url"`
	HeartbeatWithinS int64   `json:"heartbeat_within_s"`
}

// Heartbeat records that the Machine is awake.
func (w *WakerClient) Heartbeat(ctx context.Context, healthy bool, problems []string, silenceAfter time.Duration) error {
	if problems == nil {
		problems = []string{}
	}
	return w.post(ctx, "heartbeat", heartbeatBody{Healthy: healthy, Problems: problems, SilenceAfterS: int64(silenceAfter / time.Second)})
}

// Sleep records that the Machine is stopping and when to wake it; a zero
// wakeAt means nothing to wake for.
func (w *WakerClient) Sleep(ctx context.Context, wakeAt time.Time, wakeURL string, heartbeatWithin time.Duration) error {
	b := sleepBody{WakeURL: wakeURL, HeartbeatWithinS: int64(heartbeatWithin / time.Second)}
	if !wakeAt.IsZero() {
		s := stamp(wakeAt)
		b.WakeAt = &s
	}
	return w.post(ctx, "sleep", b)
}

func (w *WakerClient) post(ctx context.Context, action string, body any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	u := strings.TrimRight(w.BaseURL, "/") + "/v1/machines/" + url.PathEscape(w.App) + "/" + url.PathEscape(w.Machine) + "/" + action
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("%s: %v", action, err)
	}
	req.Header.Set("Authorization", "Bearer "+w.Key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "flymachine-waker")
	resp, err := w.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %v", action, err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s: waker answered %s%s", action, resp.Status, excerpt(text))
	}
	return nil
}
