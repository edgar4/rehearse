// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

// Duration is a whole number of milliseconds.
type Duration int64

const maxDurationMs = math.MaxInt64 / int64(time.Millisecond)

// ParseDuration accepts a positive integer and one unit: ms, s, m, h or d.
func ParseDuration(s string) (Duration, error) {
	digits := strings.TrimRight(s, "dhms")
	scale := map[string]int64{"ms": 1, "s": 1000, "m": 60_000, "h": 3_600_000, "d": 86_400_000}[s[len(digits):]]
	if scale == 0 || digits == "" || digits[0] < '1' || digits[0] > '9' {
		return 0, errors.New("a duration is a positive whole number followed by ms, s, m, h or d")
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, errors.New("the duration is not a number or is too large")
	}
	if n > maxDurationMs/scale {
		return 0, errors.New("the duration is too large")
	}
	return Duration(n * scale), nil
}

func (d Duration) Std() time.Duration { return time.Duration(d) * time.Millisecond }

func (d Duration) String() string { return strconv.FormatInt(int64(d), 10) + "ms" }

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errors.New("a duration must be a string")
	}
	v, err := ParseDuration(s)
	if err != nil {
		return err
	}
	*d = v
	return nil
}
