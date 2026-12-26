// SPDX-License-Identifier: Apache-2.0

package service

import (
	"strconv"
	"strings"
	"time"

	"github.com/edgar4/rehearse/pkg/spec"
)

// cron is a five-field cron expression in one time zone.
type cron struct {
	minute, hour, day, month, weekday uint64
	anyDay, anyWeekday                bool
	zone                              *time.Location
}

var errSchedule = spec.NewError(spec.CodeConfigInvalid, "the schedule must have five fields: minute hour day month weekday, with numbers, *, lists, ranges and steps")

func parseCron(expr, zone string) (*cron, error) {
	if zone == "Local" {
		return nil, spec.NewError(spec.CodeConfigInvalid, "name the time zone, for example Europe/Berlin")
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the time zone is unknown; use a name such as Europe/Berlin")
	}
	f := strings.Fields(expr)
	if len(f) != 5 || len(expr) > 200 {
		return nil, errSchedule
	}
	c := &cron{zone: loc, anyDay: f[2] == "*", anyWeekday: f[4] == "*"}
	for i, x := range []struct {
		to       *uint64
		min, max int
	}{{&c.minute, 0, 59}, {&c.hour, 0, 23}, {&c.day, 1, 31}, {&c.month, 1, 12}, {&c.weekday, 0, 7}} {
		if *x.to, err = parseField(f[i], x.min, x.max); err != nil {
			return nil, err
		}
	}
	c.weekday |= c.weekday >> 7 & 1 // 7 is Sunday as well
	if c.next(time.Now()).IsZero() {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the schedule never comes due")
	}
	return c, nil
}

func parseField(s string, low, high int) (uint64, error) {
	var set uint64
	for part := range strings.SplitSeq(s, ",") {
		span, stepText, stepped := strings.Cut(part, "/")
		step := 1
		var err error
		if stepped {
			if step, err = strconv.Atoi(stepText); err != nil || step < 1 || step > high {
				return 0, errSchedule
			}
		}
		from, to := low, high
		if span != "*" {
			a, b, ranged := strings.Cut(span, "-")
			if from, err = strconv.Atoi(a); err != nil {
				return 0, errSchedule
			}
			switch {
			case ranged:
				if to, err = strconv.Atoi(b); err != nil {
					return 0, errSchedule
				}
			case !stepped:
				to = from
			}
		}
		if from < low || to > high || from > to {
			return 0, errSchedule
		}
		for n := from; n <= to; n += step {
			set |= 1 << n
		}
	}
	return set, nil
}

func has(set uint64, n int) bool { return set>>n&1 == 1 }

func (c *cron) onDay(t time.Time) bool {
	day, weekday := has(c.day, t.Day()), has(c.weekday, int(t.Weekday()))
	if !c.anyDay && !c.anyWeekday {
		return has(c.month, int(t.Month())) && (day || weekday)
	}
	return has(c.month, int(t.Month())) && day && weekday
}

// due tells whether the schedule names the minute of t. The key is the local
// time. A local time that is skipped when clocks go forward never comes due,
// and one that is repeated when they go back has the same key both times.
func (c *cron) due(t time.Time) (key string, ok bool) {
	t = t.In(c.zone)
	return t.Format("2006-01-02T15:04"), has(c.minute, t.Minute()) && has(c.hour, t.Hour()) && c.onDay(t)
}

// next is the first minute after t that is due, or zero if there is none.
func (c *cron) next(t time.Time) time.Time {
	last, _ := c.due(t)
	t = t.UTC().Truncate(time.Minute).Add(time.Minute)
	for end := t.AddDate(9, 0, 0); t.Before(end); {
		local := t.In(c.zone)
		if !c.onDay(local) || !has(c.hour, local.Hour()) {
			// Offsets are not always whole hours, so go to the next local one.
			t = t.Add(time.Duration(60-local.Minute()) * time.Minute)
			continue
		}
		if key, ok := c.due(t); ok && key > last {
			return t
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}
}
