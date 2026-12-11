package agent

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// CronSet is WAKER_CRON: 5-field cron expressions evaluated in one time zone.
type CronSet struct {
	loc   *time.Location
	exprs []string
	specs []cron.Schedule
}

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// ParseCron parses `;`-separated standard 5-field cron expressions
// (minute hour day-of-month month day-of-week), evaluated in loc.
func ParseCron(raw string, loc *time.Location) (*CronSet, error) {
	cs := &CronSet{loc: loc}
	for i, part := range strings.Split(raw, ";") {
		expr := strings.Join(strings.Fields(part), " ")
		if expr == "" {
			return nil, fmt.Errorf("expression %d is empty", i+1)
		}
		if strings.HasPrefix(expr, "TZ=") || strings.HasPrefix(expr, "CRON_TZ=") {
			return nil, fmt.Errorf("%q: set the time zone with WAKER_TZ, not in the expression", expr)
		}
		if n := len(strings.Fields(expr)); n != 5 {
			return nil, fmt.Errorf("%q: needs 5 fields (minute hour day-of-month month day-of-week), has %d", expr, n)
		}
		spec, err := cronParser.Parse(expr)
		if err != nil {
			return nil, fmt.Errorf("%q: %v", expr, err)
		}
		cs.exprs = append(cs.exprs, expr)
		cs.specs = append(cs.specs, spec)
	}
	return cs, nil
}

// String returns the expressions as configured, normalised.
func (c *CronSet) String() string { return strings.Join(c.exprs, "; ") }

// Next is the earliest cron time strictly after now, or the zero time if no
// expression ever matches again (e.g. "0 0 30 2 *").
func (c *CronSet) Next(now time.Time) time.Time {
	var next time.Time
	if c == nil {
		return next
	}
	local := now.In(c.loc)
	for _, s := range c.specs {
		t := s.Next(local)
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}
	if next.IsZero() {
		return next
	}
	return next.UTC()
}

// LastWithin is the latest cron time t with now-d < t <= now, if any.
func (c *CronSet) LastWithin(now time.Time, d time.Duration) (time.Time, bool) {
	var last time.Time
	if c == nil || d <= 0 {
		return last, false
	}
	local := now.In(c.loc)
	from := local.Add(-d)
	for _, s := range c.specs {
		for t := s.Next(from); !t.IsZero() && !t.After(local); t = s.Next(t) {
			if t.After(last) {
				last = t
			}
		}
	}
	if last.IsZero() {
		return last, false
	}
	return last.UTC(), true
}
