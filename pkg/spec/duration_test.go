// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"encoding/json"
	"testing"
)

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]Duration{"1ms": 1, "90s": 90_000, "2m": 120_000, "24h": 86_400_000, "1d": 86_400_000} {
		if got, err := ParseDuration(in); err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "5", "s", "0s", "05s", "-1s", "+1s", "1.5h", "1h30m", "1 s", "1sm", "1w", "9223372036854775807d", "106751991168d", "99999999999999999999s"} {
		if got, err := ParseDuration(in); err == nil {
			t.Errorf("%q was accepted as %v", in, got)
		}
	}
}

func TestDurationMarshalsAsMilliseconds(t *testing.T) {
	b, err := json.Marshal(Duration(90_000))
	if err != nil || string(b) != `"90000ms"` {
		t.Errorf("got %s, %v", b, err)
	}
}
