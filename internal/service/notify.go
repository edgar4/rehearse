// SPDX-License-Identifier: Apache-2.0

package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/pkg/spec"
)

// Notifier posts results to one address, and keeps each one in the state
// folder until it was delivered. It sends no check results, messages, paths or
// data. A nil Notifier does nothing.
type Notifier struct {
	url    string
	always bool // also when the run passed
	secret []byte
	store  *journal.Store
	log    *slog.Logger
	pause  time.Duration // before the second attempt

	ctx    context.Context // of all deliveries
	cancel context.CancelFunc

	mu    sync.Mutex
	queue map[string]pending
	wake  chan struct{}
	stop  chan struct{}
	done  chan struct{}
}

// pending is one notification. Its body is missing while the run is active, so
// that a run that was interrupted can be reported after a restart.
type pending struct {
	Plan  string          `json:"plan"`
	Since time.Time       `json:"since"`
	Body  json.RawMessage `json:"body,omitempty"`

	next time.Time // of the next attempt
	wait time.Duration
}

type notification struct {
	ID            string    `json:"id"` // the same for every attempt
	RunID         string    `json:"runId,omitempty"`
	Plan          string    `json:"plan"`
	Outcome       string    `json:"outcome"` // of the run, or not-run
	ExitCode      int       `json:"exitCode"`
	CleanupStatus string    `json:"cleanup,omitempty"`
	StartedAt     time.Time `json:"startedAt,omitzero"`
	FinishedAt    time.Time `json:"finishedAt,omitzero"`
	Reason        string    `json:"reason,omitempty"` // why there is no result
	Code          spec.Code `json:"code,omitempty"`
	DueAt         time.Time `json:"dueAt,omitzero"`
}

const (
	notifyFolder = "notifications/"
	maxPause     = 10 * time.Minute
	lastTry      = 10 * time.Second // at the end of the service
	keepFor      = 7 * 24 * time.Hour
)

// NewNotifier continues with what an earlier one could not deliver.
func NewNotifier(address string, always bool, secret []byte, store *journal.Store, log *slog.Logger) (*Notifier, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname())) {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the notification address must use https, or http on this machine, and contain no user name")
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Notifier{ctx: ctx, cancel: cancel, url: address, always: always, secret: secret, store: store, log: log, pause: 2 * time.Second,
		queue: map[string]pending{}, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}, nil
}

// Start sends what is waiting until the service is closed.
func (n *Notifier) Start() {
	if n == nil {
		return
	}
	names, err := n.store.FileNames(path.Clean(notifyFolder))
	if err != nil {
		n.log.Error("earlier notifications cannot be read")
	}
	for _, name := range names {
		id, ok := strings.CutSuffix(name, ".json")
		if !ok {
			continue
		}
		var p pending
		b, err := n.store.ReadFile(notifyFolder + name)
		if err != nil {
			n.log.Error("an earlier notification cannot be read and is kept for the next start", "id", id)
			continue
		}
		if json.Unmarshal(b, &p) != nil {
			n.log.Error("an earlier notification is damaged", "id", id)
			n.store.RemoveFile(notifyFolder + name)
			continue
		}
		if p.Body != nil {
			n.queue[id] = p
			continue
		}
		var r *spec.Report
		if st, err := n.store.Load(id); err == nil {
			r = st.Report
		}
		n.finish(id, p.Plan, r, nil)
	}
	go n.work()
}

func (n *Notifier) work() {
	defer close(n.done)
	for {
		var again <-chan time.Time
		if next := n.flush(false); !next.IsZero() {
			again = time.After(time.Until(next))
		}
		select {
		case <-again:
		case <-n.wake:
		case <-n.stop:
			n.flush(true)
			return
		}
	}
}

func (n *Notifier) close() {
	if n != nil {
		defer n.cancel()
		time.AfterFunc(lastTry, n.cancel)
		close(n.stop)
		<-n.done
	}
}

// begin notes that a run is active.
func (n *Notifier) begin(runID, plan string) {
	if n != nil {
		n.put(runID, pending{Plan: plan, Since: time.Now().UTC()})
	}
}

// finish reports a run that began. Without a report, its result is not known.
func (n *Notifier) finish(runID, plan string, r *spec.Report, err error) {
	switch {
	case n == nil || runID == "":
	case r == nil || err != nil:
		n.send(notification{ID: runID, RunID: runID, Plan: plan, Outcome: "not-run", ExitCode: planner.RefusalExit(err), Reason: "no-report", Code: spec.CodeOf(err)})
	case r.ExitCode == 0 && !n.always:
		n.drop(runID)
	default:
		n.send(notification{ID: runID, RunID: runID, Plan: plan, Outcome: string(r.Outcome), ExitCode: r.ExitCode, CleanupStatus: string(r.Cleanup.Status), StartedAt: r.StartedAt, FinishedAt: r.FinishedAt})
	}
}

// notRun reports a scheduled run that did not start.
func (n *Notifier) notRun(plan string, o occurrence, code spec.Code) {
	if n == nil {
		return
	}
	exit := 3
	if code != "" {
		exit = planner.RefusalExit(spec.NewError(code, ""))
	}
	n.send(notification{ID: plan + "-" + o.At.UTC().Format("20060102T1504Z"), Plan: plan, Outcome: "not-run", ExitCode: exit, Reason: o.Result, Code: code, DueAt: o.At})
}

func (n *Notifier) send(v notification) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	n.put(v.ID, pending{Plan: v.Plan, Since: time.Now().UTC(), Body: b})
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

func (n *Notifier) put(id string, p pending) {
	b, err := json.Marshal(p)
	if err == nil {
		err = n.store.WriteFile(notifyFolder+id+".json", b)
	}
	if err != nil {
		n.log.Error("a notification cannot be stored, so a restart would lose it", "id", id)
	}
	n.mu.Lock()
	n.queue[id] = p
	n.mu.Unlock()
}

func (n *Notifier) drop(id string) {
	n.mu.Lock()
	delete(n.queue, id)
	n.mu.Unlock()
	if err := n.store.RemoveFile(notifyFolder + id + ".json"); err != nil {
		n.log.Error("a notification cannot be removed, so a restart would send it again", "id", id)
	}
}

// flush sends what is due, or everything, the oldest first. It returns when
// the next attempt is due, or zero if nothing is left.
func (n *Notifier) flush(all bool) (next time.Time) {
	n.mu.Lock()
	queue := maps.Clone(n.queue)
	n.mu.Unlock()
	for _, id := range slices.SortedFunc(maps.Keys(queue), func(a, b string) int { return queue[a].Since.Compare(queue[b].Since) }) {
		p := queue[id]
		if p.Body == nil || n.ctx.Err() != nil {
			continue
		}
		switch {
		case !all && time.Now().Before(p.next):
		case n.post(p.Body):
			n.drop(id)
			continue
		case time.Since(p.Since) > keepFor:
			n.log.Error("a notification could not be sent for seven days and is given up", "id", id)
			n.drop(id)
			continue
		default:
			n.log.Warn("a notification could not be sent yet", "id", id)
			p.wait = min(max(2*p.wait, n.pause), maxPause)
			p.next = time.Now().Add(p.wait)
			n.mu.Lock()
			n.queue[id] = p
			n.mu.Unlock()
		}
		if next.IsZero() || p.next.Before(next) {
			next = p.next
		}
	}
	return next
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

var notifyClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport:     &http.Transport{DisableKeepAlives: true},
}

func (n *Notifier) post(b []byte) bool {
	req, err := http.NewRequestWithContext(n.ctx, http.MethodPost, n.url, bytes.NewReader(b))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "thawtest")
	if len(n.secret) > 0 {
		m := hmac.New(sha256.New, n.secret)
		m.Write(b)
		req.Header.Set("X-Thawtest-Signature", "sha256="+hex.EncodeToString(m.Sum(nil)))
	}
	res, err := notifyClient.Do(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode >= 200 && res.StatusCode < 300
}
