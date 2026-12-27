// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		exit       int
		wantStdout string
		wantStderr string
	}{
		{"version", []string{"version"}, 0, "plans thawtest/v1alpha3, also reads thawtest/v1alpha2 and thawtest/v1alpha1\nreports 1alpha2\nplugin protocols 2, 1\n", ""},
		{"help", []string{"--help"}, 0, "Usage:", ""},
		{"no command", nil, 2, "", "Usage:"},
		{"unknown command", []string{"restore"}, 2, "", `unknown command "restore"`},
		{"extra argument", []string{"version", "x"}, 2, "", "takes no arguments"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got := run(tt.args, nil, &stdout, &stderr); got != tt.exit {
				t.Errorf("exit = %d, want %d", got, tt.exit)
			}
			check := func(stream, got, want string) {
				if want == "" && got != "" {
					t.Errorf("unexpected %s: %q", stream, got)
				}
				if !strings.Contains(got, want) {
					t.Errorf("%s = %q, want it to contain %q", stream, got, want)
				}
			}
			check("stdout", stdout.String(), tt.wantStdout)
			check("stderr", stderr.String(), tt.wantStderr)
		})
	}
}
