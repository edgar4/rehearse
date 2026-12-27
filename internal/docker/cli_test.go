// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

// fake puts a script in place of the docker program.
func fake(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
}

func TestOutputLimitAndEnvironment(t *testing.T) {
	t.Setenv("THAWTEST_SECRET", "canary")
	ctx := context.Background()

	fake(t, "yes | head -c 100000")
	if _, _, err := docker(ctx, nil, 1000, "exec"); spec.CodeOf(err) != spec.CodeLimitExceeded {
		t.Errorf("too much output: %v", err)
	}
	fake(t, "env")
	if out, _, err := docker(ctx, nil, 10000, "exec"); err != nil || strings.Contains(string(out), "canary") {
		t.Errorf("environment: %s, %v", out, err)
	}
	fake(t, "echo 'Cannot connect to the Docker daemon at /secret/path' >&2; exit 1")
	if _, _, err := docker(ctx, nil, 1000, "info"); spec.CodeOf(err) != spec.CodeCapabilityUnavailable || strings.Contains(err.Error(), "secret") {
		t.Errorf("no engine: %v", err)
	}
	fake(t, "exec sleep 60")
	c, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if start := time.Now(); true {
		if _, _, err := docker(c, nil, 1000, "info"); err != context.DeadlineExceeded || time.Since(start) > 10*time.Second {
			t.Errorf("timeout: %v", err)
		}
	}
}

func TestExchangeEndsWhenTheAnswerDoes(t *testing.T) {
	fake(t, `echo answer; cat >/dev/null`)
	s := &space{services: map[string]bool{"web": true, probeName: true}}
	start := time.Now()
	out, err := s.Exchange(context.Background(), "web", 80, []byte("question"), 100)
	if err != nil || string(out) != "answer\n" || time.Since(start) > 10*time.Second {
		t.Errorf("%q, %v after %s", out, err, time.Since(start))
	}
}

func TestOldOrForeignEnginesAreRefused(t *testing.T) {
	for _, info := range []string{"id|27.5.1|linux", "id|29.0.0|windows", "|29.0.0|linux", "id|x|linux", ""} {
		fake(t, `case "$1" in context) echo unix:///var/run/docker.sock ;; *) echo '`+info+`' ;; esac`)
		if _, _, err := Probe(context.Background()); spec.CodeOf(err) != spec.CodeCapabilityUnavailable {
			t.Errorf("%q: %v", info, err)
		}
	}
}

func TestEnginesOnOtherMachinesAreRefused(t *testing.T) {
	for host, want := range map[string]spec.Code{
		"unix:///run/user/1000/docker.sock": "", "npipe:////./pipe/docker_engine": "",
		"tcp://10.0.0.5:2375": spec.CodeCapabilityUnavailable, "ssh://operator@db": spec.CodeCapabilityUnavailable, "": spec.CodeCapabilityUnavailable,
	} {
		fake(t, `case "$1" in context) echo '`+host+`' ;; *) echo 'id|29.0.0|linux' ;; esac`)
		if _, _, err := Probe(context.Background()); spec.CodeOf(err) != want {
			t.Errorf("%q: %v", host, err)
		}
	}
}

func TestARefusedServiceChangesNothing(t *testing.T) {
	s := &space{services: map[string]bool{"db": true}}
	for _, svc := range []sdk.Service{{Name: "app", Aliases: []string{"db"}}, {Name: "db"}, {Name: "app", Aliases: []string{"app"}}} {
		if err := s.StartService(context.Background(), svc); spec.CodeOf(err) != spec.CodeConfigInvalid || len(s.services) != 1 || !s.services["db"] {
			t.Errorf("%+v: %v, %v", svc, err, s.services)
		}
	}
}

func TestDiskOfAServiceIsMeasured(t *testing.T) {
	svc := sdk.Service{Name: "db", Disk: []sdk.Scratch{{Target: "/data", Bytes: 10 << 10}}}
	for script, want := range map[string]error{
		`printf '10\t/data\n'`: nil,
		`printf '11\t/data\n'`: errDiskFull,
		`printf '4\t/data\n'; echo "du: /data/x: No such file or directory" >&2; exit 1`:                 nil,
		`printf '4\t/data\n'; echo "du: cannot read directory '/data/y': Permission denied" >&2; exit 1`: spec.NewError(spec.CodeCapabilityUnavailable, ""),
		`printf '4\t/data\n'; exit 1`: spec.NewError(spec.CodeCapabilityUnavailable, ""),
		`exit 127`:                    spec.NewError(spec.CodeCapabilityUnavailable, ""),
	} {
		fake(t, script)
		if err := (&space{}).measure(context.Background(), svc); spec.CodeOf(err) != spec.CodeOf(want) {
			t.Errorf("%s: %v", script, err)
		}
	}
}

func TestLargeRequest(t *testing.T) {
	fake(t, "sleep 0.1; head -c 300000 | wc -c")
	s := &space{services: map[string]bool{"db": true}}
	if out, err := s.Exchange(context.Background(), "db", 80, make([]byte, 300_000), 100); err != nil || strings.TrimSpace(string(out)) != "300000" {
		t.Errorf("%q, %v", out, err)
	}
}

func TestIncompleteRequest(t *testing.T) {
	s := &space{services: map[string]bool{"db": true}}
	fake(t, "printf hello; sleep 0.2; wc -c")
	if out, err := s.Exchange(context.Background(), "db", 80, make([]byte, 300_000), 100); err != nil || !strings.HasSuffix(string(out), "300000\n") {
		t.Errorf("a service that speaks first: %q, %v", out, err)
	}
	fake(t, "head -c 10 > /dev/null; printf no")
	if out, err := s.Exchange(context.Background(), "db", 80, make([]byte, 300_000), 100); err == nil {
		t.Errorf("a part of the request was enough: %q", out)
	}
}

type unlimited struct{ localWorkspace }

func (unlimited) Reserve(int64) error { return nil }

func TestServiceWithoutWatcherIsKilled(t *testing.T) {
	for _, failing := range []string{"start -db", "exec*"} {
		log := filepath.Join(t.TempDir(), "log")
		fake(t, `echo "$*" >> `+log+`; case "$*" in image*) echo null ;; `+strings.Replace(failing, " ", "\\ ", 1)+`) exit 1 ;; esac`)
		s := &space{services: map[string]bool{}, stopped: map[string]error{}, watched: context.Background(), localWorkspace: unlimited{}}
		err := s.StartService(context.Background(), sdk.Service{Name: "db", Image: "x", Disk: []sdk.Scratch{{Target: "/data", Bytes: 1}}})
		b, _ := os.ReadFile(log)
		if err == nil || !strings.Contains(string(b), "start -db\n") || !strings.Contains(string(b), "kill -db\n") {
			t.Errorf("%s: %v\n%s", failing, err, b)
		}
	}
}

func TestMissingImagesAndDownload(t *testing.T) {
	const engine = `case "$1 $2" in
"context inspect") echo unix:///var/run/docker.sock ;;
"info --format") echo 'id|29.0.0|linux' ;;
"image inspect") [ "$3" = here ] ;;
"pull good") echo layer ;;
"pull other") echo 'no matching manifest for linux/x' >&2; exit 1 ;;
*) echo 'denied for someone@example.com' >&2; exit 1 ;;
esac`
	fake(t, engine)
	ctx := context.Background()
	if missing, err := (Environment{}).Missing(ctx, []string{"here", "good", "other"}); err != nil || strings.Join(missing, " ") != "good other" {
		t.Errorf("%q, %v", missing, err)
	}
	var progress strings.Builder
	if err := (Environment{}).Fetch(ctx, "good", &progress); err != nil || progress.String() != "layer\n" {
		t.Errorf("%q, %v", progress.String(), err)
	}
	for image, want := range map[string]string{"other": "processor", "private": "could not be downloaded"} {
		if err := (Environment{}).Fetch(ctx, image, &progress); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "someone") {
			t.Errorf("%s: %v", image, err)
		}
	}
}
