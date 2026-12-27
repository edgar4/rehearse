// SPDX-License-Identifier: Apache-2.0

package service

import (
	"bytes"
	"context"
	"embed"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/edgar4/thawtest/internal/history"
	"github.com/edgar4/thawtest/pkg/spec"
)

//go:embed assets
var assets embed.FS

var marks = map[string]string{
	"passed": "✓", "completed": "✓", "ready": "✓", "satisfied": "✓", "started": "✓",
	"failed": "✕", "error": "!", "violation": "!", "incomplete": "!", "damaged": "!", "refused": "!", "overdue": "!", "blocked": "!",
	"inconclusive": "?", "unknown": "?", "skipped": "–", "missed": "!", "cancelled": "■", "active": "…",
}

type badge struct{ Mark, Text, Class string }

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"badge": func(v any) badge {
		text := ""
		switch x := v.(type) {
		case string:
			text = x
		case spec.Status:
			text = string(x)
		case spec.Outcome:
			text = string(x)
		}
		mark, ok := marks[text]
		if !ok {
			return badge{"·", text, "plain"}
		}
		return badge{mark, text, text}
	},
	"time": func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05 UTC") },
	"zoned": func(t time.Time, zone string) string {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			loc = time.UTC
		}
		return t.In(loc).Format("Mon 2006-01-02 15:04 MST")
	},
	"ms": func(ms *int64) string {
		if ms == nil {
			return "unknown"
		}
		return (time.Duration(*ms) * time.Millisecond).String()
	},
	"duration": func(d spec.Duration) string { return d.Std().String() },
	"join":     func(s []string) string { return strings.Join(s, ", ") },
}).ParseFS(assets, "assets/*.html"))

type page struct {
	Title, Nav, CSRF, Version string
	Refresh                   bool
	Notice, Problem           string
	Data                      any
}

func (s *Server) style(w http.ResponseWriter, _ *http.Request) {
	b, err := assets.ReadFile("assets/style.css")
	if err != nil {
		http.Error(w, "missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Write(b)
}

func (s *Server) render(w http.ResponseWriter, status int, name string, p page) {
	p.Version = s.Version
	var b bytes.Buffer
	if err := templates.ExecuteTemplate(&b, name, p); err != nil {
		s.Service.Log.Error("a page cannot be shown", "page", name)
		http.Error(w, "The page cannot be shown.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	b.WriteTo(w)
}

func (s *Server) loginPage(w http.ResponseWriter, _ *http.Request) {
	s.render(w, http.StatusOK, "login.html", page{Title: "Sign in"})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	cookie, ok, limited := s.tryLogin(r.PostFormValue("token"))
	if !ok {
		p := page{Title: "Sign in", Problem: "This is not the access token of this service."}
		status := http.StatusUnauthorized
		if limited {
			p.Problem, status = "Too many attempts. Wait a minute and try again.", http.StatusTooManyRequests
		}
		s.render(w, status, "login.html", p)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: cookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTime.Seconds())})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) pages(mux *http.ServeMux) {
	show := func(pattern, name, nav string, f func(r *http.Request) (title string, data any, refresh bool, err error)) {
		mux.HandleFunc("GET "+pattern, func(w http.ResponseWriter, r *http.Request) {
			x, ok := s.session(r)
			if !ok {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			p := page{Nav: nav, CSRF: x.csrf, Problem: problems[r.URL.Query().Get("problem")], Notice: notices[r.URL.Query().Get("notice")]}
			var err error
			if p.Title, p.Data, p.Refresh, err = f(r); err != nil {
				p.Title, p.Problem, p.Data = "Not available", publicError(err).Message, nil
				s.render(w, statusOf(err), "error.html", p)
				return
			}
			s.render(w, http.StatusOK, name, p)
		})
	}
	show("/{$}", "overview.html", "overview", func(*http.Request) (string, any, bool, error) {
		v, err := s.overview()
		return "Overview", v, err == nil && v.Active != "", err
	})
	show("/plans", "plans.html", "plans", func(*http.Request) (string, any, bool, error) {
		v, err := s.planViews()
		return "Plans", v, false, err
	})
	show("/plans/{id}", "plan.html", "plans", func(r *http.Request) (string, any, bool, error) {
		v, err := s.planView(r.PathValue("id"))
		return r.PathValue("id"), v, false, err
	})
	show("/runs", "runs.html", "runs", func(r *http.Request) (string, any, bool, error) {
		v, err := s.runPage(r)
		if err != nil {
			return "", nil, false, err
		}
		plans, err := s.Service.Plans.List()
		q := r.URL.Query()
		next := ""
		if v.Next != "" {
			next = "/runs?" + url.Values{"plan": {q.Get("plan")}, "outcome": {q.Get("outcome")}, "cursor": {v.Next}}.Encode()
		}
		return "Runs", map[string]any{"Runs": v.Runs, "Next": next, "Plans": plans, "Outcomes": history.Outcomes, "Plan": q.Get("plan"), "Outcome": q.Get("outcome")}, false, err
	})
	show("/runs/{id}", "run.html", "runs", func(r *http.Request) (string, any, bool, error) {
		v, err := s.runView(r.PathValue("id"))
		return "Run", v, err == nil && v.Active, err
	})
	show("/schedules", "schedules.html", "schedules", func(*http.Request) (string, any, bool, error) {
		v, err := s.scheduleViews()
		return "Schedules", v, false, err
	})
	show("/adapters", "adapters.html", "adapters", func(*http.Request) (string, any, bool, error) {
		return "Adapters", s.adapterViews(), false, nil
	})

	act := func(pattern string, f func(r *http.Request) (target string, err error)) {
		mux.HandleFunc("POST "+pattern, func(w http.ResponseWriter, r *http.Request) {
			if !s.allowed(r) {
				s.fail(w, r, http.StatusUnauthorized, spec.CodePolicyDenied, "sign in again and repeat the action")
				return
			}
			target, err := f(r)
			if err != nil {
				e := publicError(err)
				x, _ := s.session(r)
				s.render(w, statusOf(err), "error.html", page{Title: "Not done", CSRF: x.csrf, Problem: e.Message})
				return
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
		})
	}
	act("/plans/{id}/run", func(r *http.Request) (string, error) {
		id, err := s.Service.Start(r.PathValue("id"), "")
		return "/runs/" + id, err
	})
	act("/plans/{id}/schedule", func(r *http.Request) (string, error) {
		id := r.PathValue("id")
		return "/plans/" + id + "?notice=schedule", s.setSchedule(id, Schedule{Cron: r.PostFormValue("cron"), Timezone: r.PostFormValue("timezone"), Enabled: r.PostFormValue("enabled") == "on"})
	})
	act("/runs/{id}/cancel", func(r *http.Request) (string, error) {
		return "/runs/" + r.PathValue("id") + "?notice=cancel", s.Service.Cancel(r.PathValue("id"))
	})
	act("/runs/{id}/cleanup", func(r *http.Request) (string, error) {
		id := r.PathValue("id")
		if r.PostFormValue("confirm") != "on" {
			return "/runs/" + id + "?problem=confirm", nil
		}
		_, err := s.Service.Engine.Cleanup(context.WithoutCancel(r.Context()), id, false)
		return "/runs/" + id + "?notice=cleanup", err
	})
	act("/logout", func(r *http.Request) (string, error) {
		s.logout(r)
		return "/login", nil
	})
}

var (
	notices = map[string]string{
		"schedule": "The schedule was saved. It only runs while the daemon is running.",
		"cancel":   "The run was asked to stop. It cleans up first.",
		"cleanup":  "The leftovers of this run were removed.",
	}
	problems = map[string]string{"confirm": "Tick the box to confirm that restored data of this run may be deleted."}
)

type overview struct {
	Active     string
	Plans      []planView
	Leftovers  []history.Entry
	Recent     []trend
	Registered int
}

type trend struct {
	Plan   string
	Target *spec.Duration
	Runs   []history.Entry
}

func (s *Server) overview() (*overview, error) {
	plans, err := s.planViews()
	if err != nil {
		return nil, err
	}
	runs, err := history.List(s.Service.Engine.Store)
	if err != nil {
		return nil, err
	}
	v := &overview{Plans: plans, Registered: len(plans)}
	_, v.Active, _ = s.Service.current()
	for _, r := range runs {
		if r.Leftovers {
			v.Leftovers = append(v.Leftovers, r)
		}
	}
	const shown = 5
	for _, p := range plans {
		t := trend{Plan: p.ID}
		if p.Objectives != nil && p.Objectives.RTO > 0 {
			t.Target = &p.Objectives.RTO
		}
		for _, r := range runs {
			if r.Plan == p.ID && r.PlanSHA256 == p.SHA256 && len(t.Runs) < shown {
				t.Runs = append(t.Runs, r)
			}
		}
		if len(t.Runs) > 0 {
			v.Recent = append(v.Recent, t)
		}
	}
	return v, nil
}
