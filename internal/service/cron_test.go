// SPDX-License-Identifier: Apache-2.0

package service

import (
	"strings"
	"testing"
	"time"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	x, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestNext(t *testing.T) {
	for _, tt := range []struct{ cron, zone, after, want string }{
		{"30 3 * * *", "UTC", "2026-01-31T03:30:00Z", "2026-02-01T03:30:00Z"},
		{"*/20 * * * *", "UTC", "2026-01-01T00:41:10Z", "2026-01-01T01:00:00Z"},
		{"0 9-17/4 * * 1-5", "UTC", "2026-01-02T17:00:00Z", "2026-01-05T09:00:00Z"},
		{"0 0 13 * 5", "UTC", "2026-02-07T00:00:00Z", "2026-02-13T00:00:00Z"},
		{"0 0 1 * 5", "UTC", "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z"},
		{"0 0 * * 7", "UTC", "2026-01-01T00:00:00Z", "2026-01-04T00:00:00Z"},
		{"0 0 29 2 *", "UTC", "2026-01-01T00:00:00Z", "2028-02-29T00:00:00Z"},
		{"15 6 * * *", "Asia/Kathmandu", "2026-01-01T00:00:00Z", "2026-01-01T00:30:00Z"},
		// Clocks go from 02:00 to 03:00, so 02:30 does not exist on March 29.
		{"30 2 * * *", "Europe/Berlin", "2026-03-28T12:00:00Z", "2026-03-30T00:30:00Z"},
		// Clocks go from 03:00 back to 02:00, so 02:30 exists twice.
		{"30 2 * * *", "Europe/Berlin", "2026-10-24T12:00:00Z", "2026-10-25T00:30:00Z"},
		{"30 2 * * *", "Europe/Berlin", "2026-10-25T00:30:00Z", "2026-10-26T01:30:00Z"},
	} {
		c, err := parseCron(tt.cron, tt.zone)
		if err != nil {
			t.Errorf("%s: %v", tt.cron, err)
			continue
		}
		if got := c.next(at(t, tt.after)).Format(time.RFC3339); got != tt.want {
			t.Errorf("%s %s after %s = %s, want %s", tt.cron, tt.zone, tt.after, got, tt.want)
		}
	}
}

func TestRefusedSchedules(t *testing.T) {
	for _, s := range []string{"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "5-1 * * * *",
		"*/0 * * * *", "-1 * * * *", "a * * * *", "1,,2 * * * *", "@daily", "0 0 30 2 *", strings.Repeat("1,", 200) + "1 * * * *"} {
		if _, err := parseCron(s, "UTC"); err == nil {
			t.Errorf("%q was accepted", s)
		}
	}
	for _, z := range []string{"Local", "Mars/Base", "../etc/passwd"} {
		if _, err := parseCron("* * * * *", z); err == nil {
			t.Errorf("zone %q was accepted", z)
		}
	}
}

func FuzzCron(f *testing.F) {
	f.Add("*/5 1-3 * * 1,3", int64(1774742400))
	f.Add("30 2 29 2 7", int64(0))
	f.Fuzz(func(t *testing.T, s string, at int64) {
		c, err := parseCron(s, "Europe/Berlin")
		if err != nil {
			return
		}
		from := time.Unix(at%(1<<33), 0)
		if next := c.next(from); !next.IsZero() {
			if _, ok := c.due(next); !ok || !next.After(from) {
				t.Errorf("%q after %s: %s", s, from, next)
			}
		}
	})
}
