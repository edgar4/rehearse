// SPDX-License-Identifier: Apache-2.0

package service

import (
	"slices"
	"strings"
	"time"

	"github.com/edgar4/thawtest/internal/history"
	"github.com/edgar4/thawtest/pkg/spec"
)

// Health tells whether the backup of a registered plan is known to restore.
type Health struct {
	Plan       string         `json:"plan"`
	OK         bool           `json:"ok"`
	Problems   []string       `json:"problems"`
	LastPassed *time.Time     `json:"lastPassed"`
	LastRun    *history.Entry `json:"lastRun"` // the last one that ended
	NextRun    *time.Time     `json:"nextRun"`
}

// Health judges by the stored runs alone, so it also works while no service is
// running. A maxAge of 0 leaves the age of the last passed run to the schedule.
func (s *Service) Health(maxAge time.Duration) ([]Health, error) {
	plans, damaged, err := s.Plans.all()
	if err != nil {
		return nil, err
	}
	runs, err := history.List(s.Engine.Store)
	if err != nil {
		return nil, err
	}
	now := s.Now()
	out := []Health{}
	for _, id := range damaged {
		out = append(out, Health{Plan: id, Problems: []string{"its registration is damaged; register it again"}})
	}
	for _, p := range plans {
		h := Health{Plan: p.ID, Problems: []string{}}
		since := p.scheduledSince()
		for i, r := range runs {
			if r.Plan != p.ID || r.State == history.StateActive {
				continue
			}
			if h.LastRun == nil {
				h.LastRun = &runs[i]
			}
			if r.State == string(spec.OutcomePassed) {
				h.LastPassed, since = &runs[i].StartedAt, r.StartedAt
				break
			}
		}
		if next := p.Schedule.Next(now); !next.IsZero() {
			h.NextRun = &next
		}
		if _, _, err := s.Plans.Ready(p.ID, s.Load); err != nil {
			h.Problems = append(h.Problems, "it cannot run: "+safe(err))
		}
		switch {
		case h.LastPassed == nil:
			h.Problems = append(h.Problems, "no run has passed yet")
		case maxAge > 0 && now.Sub(*h.LastPassed) > maxAge:
			h.Problems = append(h.Problems, "no run has passed in the last "+maxAge.String())
		}
		if h.LastRun != nil && h.LastRun.State != string(spec.OutcomePassed) {
			h.Problems = append(h.Problems, "the last run ended as "+h.LastRun.State+": "+h.LastRun.RunID)
		}
		if overdue(p.Schedule, since, now) {
			h.Problems = append(h.Problems, "no run has passed since the schedule was last due")
		}
		h.OK = len(h.Problems) == 0
		out = append(out, h)
	}
	slices.SortFunc(out, func(a, b Health) int { return strings.Compare(a.Plan, b.Plan) })
	return out, nil
}
