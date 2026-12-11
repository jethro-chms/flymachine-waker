// Package agent is the flymachine-waker agent: it runs inside a Fly.io
// Machine, decides when the Machine may stop, tells the waker when to wake
// it, stops it, and sends heartbeats.
package agent

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// StopMode is how the agent stops its Machine (WAKER_STOP).
type StopMode string

const (
	StopFly        StopMode = "fly-stop"
	StopFlySuspend StopMode = "fly-suspend"
	StopCommand    StopMode = "command"
)

// DefaultFlyAPISocket is the Machine's own Machines API socket.
const DefaultFlyAPISocket = "/.fly/api"

// Config is the agent's configuration, read from the environment.
type Config struct {
	Loop           time.Duration // WAKER_LOOP
	HeartbeatEvery time.Duration // WAKER_HEARTBEAT_EVERY

	StatusCmd []string // WAKER_STATUS_CMD, nil if unset
	Cron      *CronSet // WAKER_CRON in WAKER_TZ, nil if unset
	Location  *time.Location
	Lead      time.Duration // WAKER_LEAD
	Hold      time.Duration // WAKER_HOLD

	MinUptime    time.Duration // WAKER_MIN_UPTIME
	Idle         time.Duration // WAKER_IDLE
	MinSleep     time.Duration // WAKER_MIN_SLEEP
	ActivityFile string        // WAKER_ACTIVITY_FILE, "" if unset

	Sleep       bool     // WAKER_SLEEP=1
	Stop        StopMode // WAKER_STOP
	StopCommand []string // argv of WAKER_STOP=command:<argv>

	WakerURL        string // WAKER_URL, "" if unset
	WakerKey        string // WAKER_KEY, "" if unset
	WakeURL         string // WAKER_WAKE_URL
	SilenceAfter    time.Duration
	HeartbeatWithin time.Duration

	App     string // FLY_APP_NAME
	Machine string // FLY_MACHINE_ID

	FlyAPISocket string // not configurable; tests override it
}

// WakerConfigured reports whether a waker is configured (WAKER_URL and WAKER_KEY).
func (c *Config) WakerConfigured() bool { return c.WakerURL != "" && c.WakerKey != "" }

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// LoadConfig reads the configuration through getenv (os.Getenv in
// production). It reports every invalid value at once.
func LoadConfig(getenv func(string) string) (*Config, error) {
	c := &Config{FlyAPISocket: DefaultFlyAPISocket}
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	seconds := func(name string, def int64, min int64) time.Duration {
		raw := strings.TrimSpace(getenv(name))
		if raw == "" {
			return time.Duration(def) * time.Second
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			fail("%s: %q is not a whole number of seconds", name, raw)
			return time.Duration(def) * time.Second
		}
		if n < min {
			fail("%s: %d must be at least %d", name, n, min)
			return time.Duration(def) * time.Second
		}
		if n > math.MaxInt64/int64(time.Second) {
			fail("%s: %d seconds is too large", name, n)
			return time.Duration(def) * time.Second
		}
		return time.Duration(n) * time.Second
	}

	c.Loop = seconds("WAKER_LOOP", 30, 1)
	c.HeartbeatEvery = seconds("WAKER_HEARTBEAT_EVERY", 300, 1)
	c.Lead = seconds("WAKER_LEAD", 0, 0)
	c.Hold = seconds("WAKER_HOLD", 0, 0)
	c.MinUptime = seconds("WAKER_MIN_UPTIME", 120, 0)
	c.Idle = seconds("WAKER_IDLE", 600, 0)
	c.MinSleep = seconds("WAKER_MIN_SLEEP", 600, 0)
	c.SilenceAfter = seconds("WAKER_SILENCE_AFTER", 3600, 1)
	c.HeartbeatWithin = seconds("WAKER_HEARTBEAT_WITHIN", 1800, 1)

	c.StatusCmd = strings.Fields(getenv("WAKER_STATUS_CMD"))
	if len(c.StatusCmd) == 0 {
		c.StatusCmd = nil
	}

	tz := strings.TrimSpace(getenv("WAKER_TZ"))
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		fail("WAKER_TZ: unknown time zone %q", tz)
		loc = time.UTC
	}
	c.Location = loc

	if raw := strings.TrimSpace(getenv("WAKER_CRON")); raw != "" {
		cs, err := ParseCron(raw, loc)
		if err != nil {
			fail("WAKER_CRON: %v", err)
		}
		c.Cron = cs
	}

	c.ActivityFile = strings.TrimSpace(getenv("WAKER_ACTIVITY_FILE"))

	switch s := strings.TrimSpace(getenv("WAKER_SLEEP")); s {
	case "1":
		c.Sleep = true
	case "", "0":
	default:
		fail("WAKER_SLEEP: %q must be 1 (stop the Machine) or 0/unset (heartbeats only)", s)
	}

	stop := strings.TrimSpace(getenv("WAKER_STOP"))
	switch {
	case stop == "" || stop == string(StopFly):
		c.Stop = StopFly
	case stop == string(StopFlySuspend):
		c.Stop = StopFlySuspend
	case strings.HasPrefix(stop, "command:"):
		c.Stop = StopCommand
		c.StopCommand = strings.Fields(strings.TrimPrefix(stop, "command:"))
		if len(c.StopCommand) == 0 {
			fail("WAKER_STOP: command: needs a command, e.g. command:process-compose down")
		}
	default:
		fail("WAKER_STOP: %q must be fly-stop, fly-suspend or command:<argv>", stop)
	}

	c.App = strings.TrimSpace(getenv("FLY_APP_NAME"))
	c.Machine = strings.TrimSpace(getenv("FLY_MACHINE_ID"))

	c.WakerURL = strings.TrimSpace(getenv("WAKER_URL"))
	c.WakerKey = strings.TrimSpace(getenv("WAKER_KEY"))
	switch {
	case c.WakerURL != "" && c.WakerKey == "":
		fail("WAKER_URL is set but WAKER_KEY is not")
	case c.WakerURL == "" && c.WakerKey != "":
		fail("WAKER_KEY is set but WAKER_URL is not")
	}
	if c.WakerURL != "" {
		if u, err := url.Parse(c.WakerURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			fail("WAKER_URL: %q is not an http(s) URL", c.WakerURL)
		}
	}

	c.WakeURL = strings.TrimSpace(getenv("WAKER_WAKE_URL"))
	if c.WakeURL == "" && c.App != "" {
		c.WakeURL = "https://" + c.App + ".fly.dev/"
	}
	if c.WakeURL != "" {
		if u, err := url.Parse(c.WakeURL); err != nil || u.Scheme != "https" || u.Host == "" {
			fail("WAKER_WAKE_URL: %q is not an https URL", c.WakeURL)
		}
	}

	if c.Sleep || c.WakerConfigured() {
		why := "WAKER_SLEEP=1"
		if !c.Sleep {
			why = "a waker (WAKER_URL)"
		}
		if c.App == "" || c.Machine == "" {
			fail("%s needs FLY_APP_NAME and FLY_MACHINE_ID (set by Fly.io in every Machine)", why)
		} else {
			if !namePattern.MatchString(c.App) {
				fail("FLY_APP_NAME: %q is not a valid app name", c.App)
			}
			if !namePattern.MatchString(c.Machine) {
				fail("FLY_MACHINE_ID: %q is not a valid Machine ID", c.Machine)
			}
		}
	}

	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return c, nil
}
