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
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/edgar4/thawtest/pkg/spec"
)

// Notifier posts the result of a run to one address. It sends no check
// results, messages, paths or data.
type Notifier struct {
	URL      string
	Always   bool // also when the run passed
	Secret   []byte
	Log      *slog.Logger
	attempts int
	pause    time.Duration
}

type notification struct {
	RunID         string    `json:"runId"`
	Plan          string    `json:"plan"`
	Outcome       string    `json:"outcome"`
	ExitCode      int       `json:"exitCode"`
	CleanupStatus string    `json:"cleanup"`
	StartedAt     time.Time `json:"startedAt"`
	FinishedAt    time.Time `json:"finishedAt"`
}

func NewNotifier(address string, always bool, secret []byte, log *slog.Logger) (*Notifier, error) {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname())) {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the notification address must use https, or http on this machine, and contain no user name")
	}
	return &Notifier{URL: address, Always: always, Secret: secret, Log: log, attempts: 3, pause: 2 * time.Second}, nil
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

func (n *Notifier) send(r *spec.Report) {
	if r.ExitCode == 0 && !n.Always {
		return
	}
	b, err := json.Marshal(notification{r.RunID, r.PlanName, string(r.Outcome), r.ExitCode, string(r.Cleanup.Status), r.StartedAt, r.FinishedAt})
	if err != nil {
		return
	}
	for i := range n.attempts {
		if i > 0 {
			time.Sleep(n.pause)
		}
		if n.post(b) {
			return
		}
	}
	n.Log.Error("the result could not be sent", "run", r.RunID)
}

func (n *Notifier) post(b []byte) bool {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, n.URL, bytes.NewReader(b))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "thawtest")
	if len(n.Secret) > 0 {
		m := hmac.New(sha256.New, n.Secret)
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
