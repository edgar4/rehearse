// SPDX-License-Identifier: Apache-2.0

// Package journal stores what a run is about to do and what it did, so that
// an interrupted run can be explained and cleaned up later.
package journal

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/edgar4/thawtest/internal/private"
	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

const (
	lockFile   = "plan.lock.json"
	eventFile  = "events.ndjson"
	reportFile = "report.json"
	junitFile  = "junit.xml"

	// formatFile holds the version of everything below the state folder.
	formatFile = "format"
	format     = "1"

	maxFileBytes = 64 << 20
)

// ErrActive means that another process is still working on the run.
var ErrActive = spec.NewError(spec.CodeJournalError, "the run is still active in another process")

// ErrNoRun means that there is no accepted run with this ID.
var ErrNoRun = spec.NewError(spec.CodeReferenceInvalid, "there is no run with this ID")

func broken(message string) error { return spec.NewError(spec.CodeJournalError, message) }

// Lock is the immutable description of an accepted run.
type Lock struct {
	RunID string `json:"runId"`
	// Target is the moment to restore to, if one was asked for.
	Target        *time.Time           `json:"target,omitempty"`
	AcceptedAt    time.Time            `json:"acceptedAt"`
	EngineVersion string               `json:"engineVersion"`
	Platform      string               `json:"platform"`
	PlanSHA256    string               `json:"planSha256"`
	PolicySHA256  string               `json:"policySha256"`
	Adapters      []spec.LockedAdapter `json:"adapters"`
	Capabilities  []string             `json:"capabilities"`
	Steps         []Task               `json:"steps"`
	Checks        []Task               `json:"checks"`
	Plan          *spec.RecoveryPlan   `json:"plan"`
}

type Task struct {
	ID       string `json:"id"`
	Adapter  string `json:"adapter"`
	Category string `json:"category"`
	Required bool   `json:"required"`
}

type EventType string

const (
	EventAccepted  EventType = "accepted"
	EventPoint     EventType = "recovery-point"
	EventIntent    EventType = "resource-intent"
	EventCreated   EventType = "resource-created"
	EventDestroyed EventType = "resource-destroyed"
	EventStarted   EventType = "task-started"
	EventFinished  EventType = "task-finished"
	EventCause     EventType = "cause"
	EventCleanup   EventType = "cleanup-started"
	EventReported  EventType = "reported"
)

type Event struct {
	Seq      int64               `json:"seq"`
	Time     time.Time           `json:"time"`
	Type     EventType           `json:"type"`
	Point    *spec.RecoveryPoint `json:"point,omitempty"`
	Resource *Resource           `json:"resource,omitempty"`
	TaskID   string              `json:"taskId,omitempty"`
	Result   *spec.TaskResult    `json:"result,omitempty"`
	Cause    *spec.Error         `json:"cause,omitempty"`
}

// Resource identifies something a run created outside its own records.
type Resource struct {
	ID      string `json:"id"`
	Adapter string `json:"adapter"`
	Token   string `json:"token"`
}

// Store is one state folder.
type Store struct {
	dir  string
	root *os.Root
}

// Open creates the state folder if needed. An existing folder must be private.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return nil, broken("the state folder cannot be created")
	}
	if err := private.Mkdir(dir); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, broken("the state folder cannot be created")
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil, broken("the state folder is not a folder")
	}
	if !private.Path(dir) {
		return nil, broken("the state folder can be read by other users; allow only yourself (chmod 700, or its security settings on Windows)")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, broken("the state folder cannot be opened")
	}
	for _, sub := range []string{"runs", "locks", "workspaces"} {
		if err := root.Mkdir(sub, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			root.Close()
			return nil, broken("the state folder cannot be written")
		}
	}
	s := &Store{dir, root}
	b, err := s.ReadFile(formatFile)
	if errors.Is(err, fs.ErrNotExist) {
		b, err = []byte(format), s.WriteFile(formatFile, []byte(format+"\n"))
	}
	if err != nil {
		root.Close()
		return nil, broken("the format of the state folder cannot be read or written")
	}
	if strings.TrimSpace(string(b)) != format {
		root.Close()
		return nil, spec.NewError(spec.CodeVersionUnsupported, "the state folder belongs to another version of Thawtest; use that version, or another state folder")
	}
	return s, nil
}

func (s *Store) Close() error { return s.root.Close() }

// WorkspaceDir is where environments on this machine keep their workspaces.
func (s *Store) WorkspaceDir() string { return filepath.Join(s.dir, "workspaces") }

// JUnitPath is where a run keeps its JUnit report if its plan asks for one.
func (s *Store) JUnitPath(id string) string { return filepath.Join(s.dir, "runs", id, junitFile) }

var runID = regexp.MustCompile(`^run-[a-z2-7]{26}$`)

func NewRunID() string { return "run-" + strings.ToLower(rand.Text()) }

// Run is the exclusive right to record one run.
type Run struct {
	id     string
	dir    *os.Root
	lock   *held
	events *os.File
	seq    int64
	now    func() time.Time
	failed bool
}

type held struct{ *os.File }

// Close unlocks first, because a process that is being started can briefly
// hold a copy of the file.
func (h *held) Close() error { return errors.Join(unlock(h.File), h.File.Close()) }

func (s *Store) acquire(id string) (*held, error) {
	f, err := s.root.OpenFile("locks/"+id, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, broken("the run lock cannot be opened")
	}
	if err := tryLock(f); err != nil {
		f.Close()
		return nil, ErrActive
	}
	return &held{f}, nil
}

// Create starts a new run. The run exists once this returns: from then on a
// report must follow, now or at the next start.
func (s *Store) Create(lock *Lock, now func() time.Time) (_ *Run, err error) {
	if !runID.MatchString(lock.RunID) {
		return nil, broken("the run ID is malformed")
	}
	f, err := s.acquire(lock.RunID)
	if err != nil {
		return nil, err
	}
	r := &Run{id: lock.RunID, lock: f, now: now}
	defer func() {
		if err != nil {
			r.Close()
		}
	}()
	name := "runs/" + lock.RunID
	if err := s.root.Mkdir(name, 0o700); err != nil {
		return nil, broken("the run folder cannot be created")
	}
	if r.dir, err = s.root.OpenRoot(name); err != nil {
		return nil, broken("the run folder cannot be opened")
	}
	if r.events, err = r.dir.OpenFile(eventFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err != nil {
		return nil, broken("the journal cannot be created")
	}
	b, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return nil, broken("the run lock cannot be encoded")
	}
	if err := writeAtomic(r.dir, lockFile, b); err != nil {
		return nil, broken("the run lock cannot be written")
	}
	if err := syncDir(s.root, "runs"); err != nil {
		return nil, broken("the run folder cannot be made durable")
	}
	return r, r.Append(Event{Type: EventAccepted})
}

// Append makes one event durable. After a failure nothing more is recorded,
// because a gap would make the journal misleading.
func (r *Run) Append(e Event) error {
	if r.failed {
		return broken("the journal can no longer be written")
	}
	e.Seq, e.Time = r.seq+1, r.now().UTC()
	b, err := json.Marshal(e)
	if err == nil {
		if _, err = r.events.Write(append(b, '\n')); err == nil {
			err = r.events.Sync()
		}
	}
	if err != nil {
		r.failed = true
		return broken("the journal cannot be written")
	}
	r.seq++
	return nil
}

// WriteReport stores the final report. It never replaces an existing one.
func (r *Run) WriteReport(b, junit []byte) error {
	if _, err := r.dir.Lstat(reportFile); !errors.Is(err, fs.ErrNotExist) {
		return broken("the run already has a report")
	}
	if junit != nil {
		if err := writeAtomic(r.dir, junitFile, junit); err != nil {
			return broken("the JUnit report cannot be written")
		}
	}
	if err := writeAtomic(r.dir, reportFile, b); err != nil {
		return broken("the report cannot be written")
	}
	return nil
}

func (r *Run) Close() {
	if r.events != nil {
		r.events.Close()
	}
	if r.dir != nil {
		r.dir.Close()
	}
	r.lock.Close()
}

// State is everything known about a run.
type State struct {
	Lock   *Lock
	Events []Event
	Report *spec.Report
	// Damaged means that there is a report that cannot be used.
	Damaged bool
	size    int64
}

// Resource returns the resource that the run may have left behind, or nil.
func (s *State) Resource() *Resource {
	var open *Resource
	for _, e := range s.Events {
		switch e.Type {
		case EventIntent:
			open = e.Resource
		case EventDestroyed:
			open = nil
		}
	}
	return open
}

// Leftovers reports whether a finished run still has something to clean up.
func (s *State) Leftovers() bool {
	return s.Report != nil && s.Report.Cleanup.Status != spec.CleanupCompleted && s.Resource() != nil
}

// Load reads a run without locking it. The state of a damaged run has only
// what could still be read, and is nil if that is nothing.
func (s *Store) Load(id string) (*State, error) {
	st, err := s.load(id)
	if err == nil && st.Damaged {
		return st, broken("the report is damaged")
	}
	return st, err
}

func (s *Store) load(id string) (*State, error) {
	if !runID.MatchString(id) {
		return nil, ErrNoRun
	}
	st := &State{}
	b, err := s.read(id, lockFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoRun
	}
	if err != nil || json.Unmarshal(b, &st.Lock) != nil || st.Lock == nil || st.Lock.RunID != id || st.Lock.Plan == nil {
		return nil, broken("the run lock is damaged")
	}
	if b, err = s.read(id, reportFile); err == nil {
		if schemas.ValidateReport(b) != nil || json.Unmarshal(b, &st.Report) != nil || st.Report.RunID != id {
			st.Report, st.Damaged = nil, true
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return st, broken("the report cannot be read")
	}
	if b, err = s.read(id, eventFile); err != nil {
		return st, broken("the journal cannot be read")
	}
	st.Events, st.size, err = parseEvents(b)
	return st, err
}

// ReadReport returns the stored report exactly as it was written.
func (s *Store) ReadReport(id string) ([]byte, error) {
	st, err := s.Load(id)
	if err != nil {
		return nil, err
	}
	if st.Report == nil {
		return nil, spec.NewError(spec.CodeEvidenceUnknown, "the run has no report yet because it is still active")
	}
	b, err := s.read(id, reportFile)
	if err != nil {
		return nil, broken("the report cannot be read")
	}
	return b, nil
}

func (s *Store) read(id, name string) ([]byte, error) {
	f, err := s.root.Open("runs/" + id + "/" + name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err == nil && len(b) > maxFileBytes {
		return nil, errors.New("file too large")
	}
	return b, err
}

// parseEvents accepts a last record that was cut off, because that is what an
// interrupted write leaves behind. Any other damage is an error.
func parseEvents(b []byte) ([]Event, int64, error) {
	var events []Event
	var size int64
	for {
		line, rest, complete := bytes.Cut(b, []byte{'\n'})
		if !complete {
			return events, size, nil
		}
		var e Event
		if json.Unmarshal(line, &e) != nil || e.Seq != int64(len(events))+1 || (e.Type == EventIntent) && e.Resource == nil {
			return nil, 0, broken(fmt.Sprintf("the journal is damaged at record %d", len(events)+1))
		}
		events = append(events, e)
		size += int64(len(line)) + 1
		b = rest
	}
}

// Resume takes over a run that is not active, dropping a cut-off last record.
// A damaged report does not prevent it, because what is left behind has to go.
func (s *Store) Resume(id string, now func() time.Time) (*Run, *State, error) {
	if _, err := s.load(id); err != nil {
		return nil, nil, err
	}
	f, err := s.acquire(id)
	if err != nil {
		return nil, nil, err
	}
	r := &Run{id: id, lock: f, now: now}
	st, err := s.load(id)
	if err != nil {
		r.Close()
		return nil, nil, err
	}
	r.seq = int64(len(st.Events))
	if r.dir, err = s.root.OpenRoot("runs/" + id); err == nil {
		if r.events, err = r.dir.OpenFile(eventFile, os.O_WRONLY, 0); err == nil {
			if err = r.events.Truncate(st.size); err == nil {
				_, err = r.events.Seek(st.size, io.SeekStart)
			}
		}
	}
	if err != nil {
		r.Close()
		return nil, nil, broken("the journal cannot be reopened")
	}
	return r, st, nil
}

// List returns the IDs of all accepted runs in no particular order.
func (s *Store) List() ([]string, error) {
	entries, err := fs.ReadDir(s.root.FS(), "runs")
	if err != nil {
		return nil, broken("the run folder cannot be read")
	}
	var ids []string
	for _, e := range entries {
		if !runID.MatchString(e.Name()) {
			continue
		}
		if _, err := s.root.Lstat("runs/" + e.Name() + "/" + lockFile); err == nil {
			ids = append(ids, e.Name())
		}
	}
	return slices.Clip(ids), nil
}

// Stamp changes whenever the record of a run does.
func (s *Store) Stamp(id string) string {
	events, err := s.root.Stat("runs/" + id + "/" + eventFile)
	if err != nil {
		return ""
	}
	stamp := fmt.Sprintf("%d-%d", events.Size(), events.ModTime().UnixNano())
	if report, err := s.root.Lstat("runs/" + id + "/" + reportFile); err == nil {
		stamp += fmt.Sprintf("-%d-%d", report.Size(), report.ModTime().UnixNano())
	}
	return stamp
}

// Delete removes the record of a finished run that left nothing behind.
func (s *Store) Delete(id string) error {
	st, err := s.Load(id)
	if err != nil {
		return err
	}
	f, err := s.acquire(id)
	if err != nil {
		return err
	}
	defer f.Close()
	if st.Report == nil || st.Resource() != nil {
		return broken("the run is not finished or not cleaned up, so its record is kept")
	}
	// Without its lock file a run no longer counts, even if this is interrupted.
	if err := errors.Join(s.root.Remove("runs/"+id+"/"+lockFile), s.root.RemoveAll("runs/"+id)); err != nil {
		return broken("the record of the run cannot be deleted completely")
	}
	s.root.Remove("locks/" + id)
	return nil
}

// ReadFile reads a small file of the state folder.
func (s *Store) ReadFile(name string) ([]byte, error) {
	f, err := s.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxFileBytes))
}

// WriteFile replaces a file of the state folder as a whole.
func (s *Store) WriteFile(name string, b []byte) error {
	dir, base := path.Split(name)
	if dir != "" {
		if err := s.root.MkdirAll(path.Clean(dir), 0o700); err != nil {
			return err
		}
	}
	sub, err := s.root.OpenRoot(path.Clean(dir))
	if err != nil {
		return err
	}
	defer sub.Close()
	return writeAtomic(sub, base, b)
}

// RemoveFile deletes a file of the state folder. A missing one is fine.
func (s *Store) RemoveFile(name string) error {
	if err := s.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// FileNames lists the files in a subfolder of the state folder.
func (s *Store) FileNames(dir string) ([]string, error) {
	entries, err := fs.ReadDir(s.root.FS(), dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out, err
}

// Exclusive takes a named lock until the returned file is closed.
func (s *Store) Exclusive(name string) (io.Closer, error) { return s.acquire(name) }

func writeAtomic(dir *os.Root, name string, b []byte) error {
	tmp := name + "." + rand.Text() + ".tmp"
	f, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = dir.Rename(tmp, name)
	}
	if err != nil {
		dir.Remove(tmp)
		return err
	}
	return syncDir(dir, ".")
}
