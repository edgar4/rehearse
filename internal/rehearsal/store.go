// SPDX-License-Identifier: Apache-2.0

package rehearsal

import (
	"encoding/json"
	"errors"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

var rehearsalID = regexp.MustCompile(`^rehearsal-[a-z2-7]{26}$`)

func file(id string) string { return "rehearsals/" + id + ".json" }

// IsID tells a rehearsal from a run.
func IsID(id string) bool { return rehearsalID.MatchString(id) }

// Read returns the stored report exactly as it was written.
func Read(s *journal.Store, id string) ([]byte, *spec.RehearsalReport, error) {
	if !IsID(id) {
		return nil, nil, journal.ErrNoRun
	}
	b, err := s.ReadFile(file(id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, spec.NewError(spec.CodeReferenceInvalid, "there is no rehearsal with this ID")
	}
	var r spec.RehearsalReport
	if err != nil || schemas.Validate(schemas.RehearsalReport, b) != nil || json.Unmarshal(b, &r) != nil || r.RehearsalID != id || !validMembers(b) {
		return nil, nil, spec.NewError(spec.CodeJournalError, "the report of the rehearsal is damaged")
	}
	return b, &r, nil
}

// validMembers checks the reports inside of a report.
func validMembers(b []byte) bool {
	type member struct {
		Status spec.Status
		Report json.RawMessage
	}
	var r struct{ Members []member }
	return json.Unmarshal(b, &r) == nil && !slices.ContainsFunc(r.Members, func(m member) bool {
		return m.Report == nil && m.Status == spec.StatusPassed || m.Report != nil && schemas.ValidateReport(m.Report) != nil
	})
}

// List returns all readable reports, the newest first.
func List(s *journal.Store) ([]*spec.RehearsalReport, error) {
	names, err := s.FileNames("rehearsals")
	if err != nil {
		return nil, spec.NewError(spec.CodeJournalError, "the rehearsals cannot be read")
	}
	out := []*spec.RehearsalReport{}
	for _, name := range names {
		if _, r, err := Read(s, strings.TrimSuffix(name, ".json")); err == nil {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b *spec.RehearsalReport) int { return b.StartedAt.Compare(a.StartedAt) })
	return out, nil
}

// Prune deletes the reports of rehearsals that started before the given time
// and have ended.
func Prune(s *journal.Store, before time.Time, dryRun bool) ([]string, error) {
	all, err := List(s)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range all {
		if !r.StartedAt.Before(before) {
			continue
		}
		active, err := s.Exclusive(r.RehearsalID)
		if errors.Is(err, journal.ErrActive) {
			continue
		}
		if err != nil {
			return out, err
		}
		if !dryRun {
			err = s.RemoveFile(file(r.RehearsalID))
		}
		active.Close()
		if err != nil {
			return out, spec.NewError(spec.CodeJournalError, "the report of a rehearsal cannot be deleted")
		}
		if !dryRun {
			s.RemoveFile("locks/" + r.RehearsalID)
		}
		out = append(out, r.RehearsalID)
	}
	return out, nil
}
