// SPDX-License-Identifier: Apache-2.0

// A plugin that breaks one rule at a time, chosen by its config.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

type message struct {
	ID     string
	Method string
	Params struct {
		RunID            string
		Target           string
		ProtocolVersions []string
		OperationID      string
		Output           string
		Destination      string
		HostPaths        map[string]string
		Artifacts        map[string]string
		Config           struct{ Mode, Note string }
	}
}

func say(format string, args ...any) { fmt.Printf(format+"\n", args...) }

func ok(id, result string) { say(`{"jsonrpc":"2.0","id":%q,"result":%s}`, id, result) }

func main() {
	if len(os.Args) > 1 {
		time.Sleep(5 * time.Minute)
		return
	}
	self, _ := os.Executable()
	b, _ := os.ReadFile(filepath.Join(filepath.Dir(self), "manifest.json"))
	var m struct{ Name, Kind, Version string }
	json.Unmarshal(b, &m)
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 1<<21)
	for in.Scan() {
		var r message
		if json.Unmarshal(in.Bytes(), &r) != nil {
			if m.Name == "bad.deaf" {
				continue
			}
			return
		}
		p := r.Params
		switch r.Method {
		case "initialize":
			switch p.RunID {
			case "silent":
				time.Sleep(time.Hour)
			case "other-name":
				m.Name = "other"
			case "more-rights":
				ok(r.ID, fmt.Sprintf(`{"protocolVersion":"1","name":%q,"kind":%q,"version":%q,"capabilities":["execution.scoped"],"idempotent":true}`, m.Name, m.Kind, m.Version))
				continue
			}
			if m.Name == "bad.oldest" {
				slices.Reverse(p.ProtocolVersions)
			}
			ok(r.ID, fmt.Sprintf(`{"protocolVersion":%q,"name":%q,"kind":%q,"version":%q,"capabilities":[],"idempotent":true}`, p.ProtocolVersions[0], m.Name, m.Kind, m.Version))
		case "validate":
			ok(r.ID, `{}`)
		case "preflight":
			ok(r.ID, `{"capabilities":[]}`)
		case "source.discover":
			if p.Config.Mode == "parts" {
				size := 5
				if p.Config.Note == "large" {
					p.Config.Note, size = "log", 1<<53
				}
				made := "2026-01-01T00:00:00Z"
				if p.Config.Note == "undated" {
					p.Config.Note, made = "log", "0001-01-01T00:00:00Z"
				}
				ok(r.ID, fmt.Sprintf(`{"id":"target:%s","sizeBytes":5,"parts":[{"recoveredAt":%q,"id":"a","type":%q,"sha256":"2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824","sizeBytes":%d}]}`, p.Target, made, p.Config.Note, size))
				continue
			}
			ok(r.ID, `{"id":"p1","sizeBytes":5,"sha256":"2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"}`)
		case "shutdown":
			ok(r.ID, `{}`)
			return
		case "cancel":
		case "unknown.method":
			say(`{"jsonrpc":"2.0","id":%q,"error":{"code":-32601,"message":"unknown"}}`, r.ID)
		default:
			misbehave(r)
		}
	}
	if m.Name == "bad.lingering" {
		os.Stdout.Close()
		time.Sleep(5 * time.Minute)
	}
	if m.Name == "bad.stubborn" {
		signal.Ignore(syscall.SIGTERM)
		time.Sleep(5 * time.Minute)
	}
}

func misbehave(r message) {
	p := r.Params
	passed := `{"status":"passed","code":"OK"}`
	switch p.Config.Mode {
	case "good":
		ok(r.ID, passed)
	case "hang":
		time.Sleep(time.Hour)
	case "exit":
		os.Exit(0)
	case "garbage":
		say("Traceback (most recent call last):")
	case "wrong-id":
		ok("r99", passed)
	case "unknown-field":
		ok(r.ID, `{"status":"passed","code":"OK","extra":1}`)
	case "repeated-key":
		ok(r.ID, `{"status":"failed","status":"passed","code":"OK"}`)
	case "contradiction":
		ok(r.ID, `{"status":"passed","code":"ASSERTION_FAILED"}`)
	case "null":
		ok(r.ID, `null`)
	case "huge":
		ok(r.ID, `{"status":"passed","code":"OK","message":"`+strings.Repeat("x", 2<<20)+`"}`)
	case "deep":
		ok(r.ID, `{"status":"passed","code":"OK","evidence":`+strings.Repeat("[", 40)+strings.Repeat("]", 40)+`}`)
	case "request":
		say(`{"jsonrpc":"2.0","id":"x","method":"environment.execute","params":{}}`)
	case "flood":
		for range 20_000 {
			say(`{"jsonrpc":"2.0","method":"event.progress","params":{"operationId":%q,"progress":0.5}}`, p.OperationID)
		}
	case "progress":
		say(`{"jsonrpc":"2.0","method":"event.progress","params":{"operationId":%q,"progress":0.5}}`, p.OperationID)
		ok(r.ID, passed)
	case "diagnostics":
		os.Stderr.WriteString(strings.Repeat("noise ", 1<<20))
		ok(r.ID, passed)
	case "leak":
		say(`{"jsonrpc":"2.0","id":%q,"error":{"code":-32001,"message":"secret-canary","data":{"code":"SOURCE_UNAVAILABLE"}}}`, r.ID)
	case "invented-code":
		say(`{"jsonrpc":"2.0","id":%q,"error":{"code":-32001,"message":"x","data":{"code":"OK"}}}`, r.ID)
	case "environment":
		if os.Getenv("THAWTEST_SECRET") != "" || os.Getenv("HOME") != "" {
			ok(r.ID, `{"status":"failed","code":"ASSERTION_FAILED"}`)
			return
		}
		ok(r.ID, passed)
	case "child", "child-hang":
		self, _ := os.Executable()
		c := exec.Command(self, "sleep")
		c.Stdout = os.Stdout
		c.Start()
		os.WriteFile(p.Config.Note, fmt.Appendf(nil, "%d", c.Process.Pid), 0o600)
		if p.Config.Mode == "child-hang" {
			time.Sleep(time.Hour)
		}
		ok(r.ID, passed)

	case "fetch-good", "fetch-short", "fetch-long", "fetch-other", "fetch-link", "fetch-nothing", "fetch-endless":
		content := map[string]string{"good": "hello", "short": "hell", "long": "hello!", "other": "jello"}[strings.TrimPrefix(p.Config.Mode, "fetch-")]
		if content != "" {
			os.WriteFile(p.Destination, []byte(content), 0o600)
		}
		if p.Config.Mode == "fetch-link" {
			os.Symlink("/etc/hosts", p.Destination)
		}
		if p.Config.Mode == "fetch-endless" {
			f, _ := os.Create(p.Destination)
			for {
				f.Write(make([]byte, 1<<10))
				time.Sleep(time.Millisecond)
			}
		}
		ok(r.ID, `{}`)

	case "write-good":
		os.MkdirAll(filepath.Join(p.Output, "new", "folder"), 0o700)
		b, _ := os.ReadFile(p.Artifacts["backup"])
		os.WriteFile(filepath.Join(p.Output, "new", "folder", "file"), b, 0o600)
		ok(r.ID, `{}`)
	case "write-link":
		os.Symlink("/etc/hosts", filepath.Join(p.Output, "link"))
		ok(r.ID, `{}`)
	case "write-name":
		os.WriteFile(filepath.Join(p.Output, "nul"), nil, 0o600)
		ok(r.ID, `{}`)
	case "write-many":
		for i := range 50 {
			os.WriteFile(filepath.Join(p.Output, fmt.Sprint(i)), nil, 0o600)
		}
		ok(r.ID, `{}`)
	case "write-over":
		os.WriteFile(filepath.Join(p.Output, "existing"), []byte("changed"), 0o600)
		ok(r.ID, `{}`)
	}
}
