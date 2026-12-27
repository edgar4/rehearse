// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func FuzzRead(f *testing.F) {
	for _, s := range []string{`{"jsonrpc":"2.0","id":"1","result":{}}`, `{"jsonrpc":"2.0","method":"cancel","params":{"operationId":"x"}}`,
		`{"jsonrpc":"2.0","id":"1","error":{"code":-32001,"message":"m","data":{"code":"TIMEOUT"}}}`, strings.Repeat("[", 40), "\n\n", `{"a":1,"a":2}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		r := NewReader(bytes.NewReader(b))
		for {
			m, err := r.Read()
			if err != nil {
				return
			}
			var out bytes.Buffer
			if err := Write(&out, *m); err != nil {
				continue
			}
			if _, err := NewReader(&out).Read(); err != nil {
				t.Errorf("a valid message cannot be read again: %q", b)
			}
		}
	})
}

func TestDiscoveredPoint(t *testing.T) {
	for version, want := range map[string]string{"1": `"result":{"id":"x","sizeBytes":0}`, "2": `"parts":[`} {
		for parts, want := range map[int]string{1: want, 40_000: map[string]string{"1": want, "2": "LIMIT_EXCEEDED"}[version]} {
			a := Adapter{Name: "x", Kind: "source", Version: "1", Discover: func(context.Context, Params) (Point, error) {
				return Point{ID: "x", Parts: make([]Part, parts)}, nil
			}}
			in := `{"jsonrpc":"2.0","id":"1","method":"initialize","params":{"protocolVersions":["` + version + `"],"runId":"r","engineVersion":"1"}}
{"jsonrpc":"2.0","id":"2","method":"source.discover","params":{"operationId":"o","runId":"r"}}
`
			var out bytes.Buffer
			if err := a.Serve(strings.NewReader(in), &out); err != nil || !strings.Contains(out.String(), want) {
				t.Errorf("protocol %s, %d parts: %.300s, %v", version, parts, out.String(), err)
			}
		}
	}
}
