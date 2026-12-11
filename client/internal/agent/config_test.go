package agent

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadConfigDefaults(t *testing.T) {
	c, err := LoadConfig(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Loop != 30*time.Second || c.HeartbeatEvery != 300*time.Second || c.Lead != 0 || c.Hold != 0 ||
		c.MinUptime != 120*time.Second || c.Idle != 600*time.Second || c.MinSleep != 600*time.Second ||
		c.SilenceAfter != 3600*time.Second || c.HeartbeatWithin != 1800*time.Second {
		t.Errorf("durations: %+v", c)
	}
	if c.Sleep || c.Stop != StopFly || c.StatusCmd != nil || c.Cron != nil || c.Location != time.UTC ||
		c.WakerConfigured() || c.WakeURL != "" || c.FlyAPISocket != "/.fly/api" {
		t.Errorf("defaults: %+v", c)
	}
}

func TestLoadConfigJethro(t *testing.T) {
	c, err := LoadConfig(env(map[string]string{
		"WAKER_URL":           "https://waker.example.com",
		"WAKER_KEY":           "test-key",
		"WAKER_SLEEP":         "1",
		"WAKER_STATUS_CMD":    "php /app/scripts/jobs.php status",
		"WAKER_ACTIVITY_FILE": "/run/jethro/nginx/logs/nginx-user-access.log",
		"WAKER_STOP":          "command:process-compose down",
		"FLY_APP_NAME":        "jethro-demo",
		"FLY_MACHINE_ID":      "e286de4f711e86",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.StatusCmd, []string{"php", "/app/scripts/jobs.php", "status"}) ||
		c.Stop != StopCommand || !slices.Equal(c.StopCommand, []string{"process-compose", "down"}) ||
		!c.Sleep || !c.WakerConfigured() || c.WakeURL != "https://jethro-demo.fly.dev/" {
		t.Fatalf("%+v", c)
	}
}

func TestLoadConfigInvoiceNinja(t *testing.T) {
	c, err := LoadConfig(env(map[string]string{
		"WAKER_URL":              "https://waker.example.com/",
		"WAKER_KEY":              "test-key",
		"WAKER_SLEEP":            "1",
		"WAKER_CRON":             "0 * * * *",
		"WAKER_TZ":               "Australia/Sydney",
		"WAKER_LEAD":             "120",
		"WAKER_HOLD":             "300",
		"WAKER_STOP":             "fly-suspend",
		"WAKER_WAKE_URL":         "https://invoices.example.com/",
		"WAKER_HEARTBEAT_WITHIN": "900",
		"FLY_APP_NAME":           "ninja",
		"FLY_MACHINE_ID":         "148ed193b95948",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Cron == nil || c.Lead != 120*time.Second || c.Hold != 300*time.Second || c.Location.String() != "Australia/Sydney" ||
		c.Stop != StopFlySuspend || c.WakeURL != "https://invoices.example.com/" || c.HeartbeatWithin != 900*time.Second {
		t.Fatalf("%+v", c)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	fly := map[string]string{"FLY_APP_NAME": "app", "FLY_MACHINE_ID": "m1"}
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"bad cron", map[string]string{"WAKER_CRON": "61 * * * *"}, "WAKER_CRON"},
		{"cron with 6 fields", map[string]string{"WAKER_CRON": "0 0 * * * *"}, "5 fields"},
		{"cron descriptor", map[string]string{"WAKER_CRON": "@hourly"}, "WAKER_CRON"},
		{"cron with own time zone", map[string]string{"WAKER_CRON": "TZ=UTC 0 * * * *"}, "WAKER_TZ"},
		{"empty cron entry", map[string]string{"WAKER_CRON": "0 * * * *;;"}, "empty"},
		{"bad TZ", map[string]string{"WAKER_TZ": "Mars/Olympus"}, "WAKER_TZ"},
		{"non-numeric duration", map[string]string{"WAKER_IDLE": "10m"}, "WAKER_IDLE"},
		{"fractional duration", map[string]string{"WAKER_LEAD": "1.5"}, "WAKER_LEAD"},
		{"negative duration", map[string]string{"WAKER_HOLD": "-1"}, "WAKER_HOLD"},
		{"zero loop", map[string]string{"WAKER_LOOP": "0"}, "WAKER_LOOP"},
		{"huge duration", map[string]string{"WAKER_MIN_SLEEP": "99999999999999"}, "too large"},
		{"sleep without fly identity", map[string]string{"WAKER_SLEEP": "1"}, "FLY_APP_NAME and FLY_MACHINE_ID"},
		{"sleep without machine id", map[string]string{"WAKER_SLEEP": "1", "FLY_APP_NAME": "app"}, "FLY_MACHINE_ID"},
		{"waker without fly identity", map[string]string{"WAKER_URL": "https://w.example", "WAKER_KEY": "k"}, "FLY_APP_NAME"},
		{"sleep not 0/1", map[string]string{"WAKER_SLEEP": "yes"}, "WAKER_SLEEP"},
		{"url without key", map[string]string{"WAKER_URL": "https://w.example"}, "WAKER_KEY"},
		{"key without url", map[string]string{"WAKER_KEY": "k"}, "WAKER_URL"},
		{"bad waker url", merge(fly, map[string]string{"WAKER_URL": "waker.example", "WAKER_KEY": "k"}), "WAKER_URL"},
		{"http wake url", map[string]string{"WAKER_WAKE_URL": "http://app.fly.dev/"}, "WAKER_WAKE_URL"},
		{"bad stop", map[string]string{"WAKER_STOP": "halt"}, "WAKER_STOP"},
		{"empty stop command", map[string]string{"WAKER_STOP": "command:  "}, "WAKER_STOP"},
		{"bad app name", merge(fly, map[string]string{"WAKER_SLEEP": "1", "FLY_APP_NAME": "My_App"}), "FLY_APP_NAME"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := LoadConfig(env(tt.env))
			if err == nil {
				t.Fatalf("accepted: %+v", c)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %q lacks %q", err, tt.want)
			}
		})
	}
}

func TestLoadConfigReportsAllErrors(t *testing.T) {
	_, err := LoadConfig(env(map[string]string{"WAKER_IDLE": "x", "WAKER_TZ": "Nowhere/Land", "WAKER_STOP": "halt"}))
	if err == nil {
		t.Fatal("accepted")
	}
	for _, name := range []string{"WAKER_IDLE", "WAKER_TZ", "WAKER_STOP"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q lacks %s", err, name)
		}
	}
}

func merge(a, b map[string]string) map[string]string {
	m := map[string]string{}
	for k, v := range a {
		m[k] = v
	}
	for k, v := range b {
		m[k] = v
	}
	return m
}
