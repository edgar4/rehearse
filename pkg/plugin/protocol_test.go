// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"bytes"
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
