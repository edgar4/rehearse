// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/pkg/spec"
)

const (
	tokenFile   = "service-token"
	addressFile = "service-address"

	cookieName  = "thawtest_session"
	sessionTime = 12 * time.Hour
	maxSessions = 50
	maxLogins   = 10 // failed ones per minute
	maxBody     = 64 << 10
	maxStreams  = 8
)

// Server is the local API and dashboard.
type Server struct {
	Service *Service
	Version string
	Metrics bool

	token string
	hosts []string // accepted Host headers

	mu       sync.Mutex
	sessions map[[32]byte]session
	failures []time.Time
	streams  int
}

type session struct {
	csrf    string
	expires time.Time
}

// Token returns the secret for the API, creating it at first use.
func Token(s *journal.Store) (string, error) {
	b, err := s.ReadFile(tokenFile)
	if err == nil && len(b) >= 26 {
		return string(b), nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", spec.NewError(spec.CodeJournalError, "the access token cannot be read")
	}
	token := rand.Text() + rand.Text()
	if err := s.WriteFile(tokenFile, []byte(token)); err != nil {
		return "", spec.NewError(spec.CodeJournalError, "the access token cannot be stored")
	}
	return token, nil
}

// Forget removes the address that a killed service left behind.
func Forget(s *journal.Store) error { return s.RemoveFile(addressFile) }

// Address tells where the service of this state folder listens.
func Address(s *journal.Store) (string, error) {
	b, err := s.ReadFile(addressFile)
	if err != nil {
		return "", spec.NewError(spec.CodeReferenceInvalid, "no service is running for this state folder")
	}
	return string(b), nil
}

// Listen only accepts addresses of this machine, because the connection is
// not encrypted.
func Listen(address string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || !ip.IsLoopback() {
		return nil, spec.NewError(spec.CodePolicyDenied, "the service only listens on this machine, for example on 127.0.0.1:7331; use an SSH tunnel for remote access")
	}
	l, err := net.Listen("tcp", address)
	if err != nil {
		return nil, spec.NewError(spec.CodeCapabilityUnavailable, "the address cannot be used; another program may listen there")
	}
	return l, nil
}

// Serve answers requests until ctx ends.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	store := s.Service.Engine.Store
	var err error
	if s.token, err = Token(store); err != nil {
		return err
	}
	address := l.Addr().String()
	_, port, _ := net.SplitHostPort(address)
	s.hosts = []string{address, "localhost:" + port}
	s.sessions = map[[32]byte]session{}
	if err := store.WriteFile(addressFile, []byte(address)); err != nil {
		return spec.NewError(spec.CodeJournalError, "the address of the service cannot be stored")
	}
	defer store.RemoveFile(addressFile)
	srv := &http.Server{
		Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 2 * time.Minute,
		IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	stopped := make(chan struct{})
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(c)
		close(stopped)
	}()
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return spec.NewError(spec.CodeCapabilityUnavailable, "the service stopped unexpectedly")
	}
	<-stopped
	return nil
}

func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /style.css", s.style)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.login)
	s.api(mux)
	s.pages(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		if !s.sameSite(r) {
			s.fail(w, r, http.StatusForbidden, spec.CodePolicyDenied, "the request does not come from this service")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		mux.ServeHTTP(w, r)
	})
}

// sameSite stops other web sites, including those whose name was pointed at
// this machine.
func (s *Server) sameSite(r *http.Request) bool {
	known := false
	for _, h := range s.hosts {
		known = known || r.Host == h
	}
	if !known {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
		return true
	}
	// Following a link from elsewhere is fine, as it changes nothing.
	return r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Mode") == "navigate"
}

func equal(a, b string) bool {
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

// session finds the login of a browser.
func (s *Server) session(r *http.Request) (session, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return session{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	x, ok := s.sessions[sha256.Sum256([]byte(c.Value))]
	return x, ok && s.Service.Now().Before(x.expires)
}

// allowed accepts the token, or a browser session with its CSRF value for
// everything that changes something.
func (s *Server) allowed(r *http.Request) bool {
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return equal(t, s.token)
	}
	x, ok := s.session(r)
	if !ok {
		return false
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	given := r.Header.Get("X-CSRF-Token")
	if given == "" && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		given = r.PostFormValue("csrf")
	}
	return equal(given, x.csrf)
}

func (s *Server) tryLogin(token string) (cookie string, ok, limited bool) {
	now := s.Service.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	recent := s.failures[:0]
	for _, t := range s.failures {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	s.failures = recent
	if len(recent) >= maxLogins {
		return "", false, true
	}
	if !equal(strings.TrimSpace(token), s.token) {
		s.failures = append(s.failures, now)
		return "", false, false
	}
	for k, x := range s.sessions {
		if !now.Before(x.expires) || len(s.sessions) >= maxSessions {
			delete(s.sessions, k)
		}
	}
	cookie = rand.Text() + rand.Text()
	s.sessions[sha256.Sum256([]byte(cookie))] = session{csrf: rand.Text(), expires: now.Add(sessionTime)}
	return cookie, true, false
}

func (s *Server) logout(r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.mu.Lock()
		delete(s.sessions, sha256.Sum256([]byte(c.Value)))
		s.mu.Unlock()
	}
}
