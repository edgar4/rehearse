// SPDX-License-Identifier: Apache-2.0

package sdk

import (
	"errors"
	"strings"
	"unicode/utf8"
)

const (
	maxPathBytes    = 1024
	maxSegmentBytes = 255
)

// CheckPath accepts only relative slash-separated paths that mean the same
// thing on Linux, macOS and Windows. The error never repeats the path.
func CheckPath(path string) error {
	switch {
	case path == "":
		return errors.New("the path is empty")
	case len(path) > maxPathBytes:
		return errors.New("the path is too long")
	case !utf8.ValidString(path):
		return errors.New("the path is not valid UTF-8")
	case path[0] == '/':
		return errors.New("the path is absolute")
	}
	for seg := range strings.SplitSeq(path, "/") {
		if err := checkSegment(seg); err != nil {
			return err
		}
	}
	return nil
}

func checkSegment(seg string) error {
	switch {
	case seg == "":
		return errors.New("the path has an empty segment")
	case seg == "." || seg == "..":
		return errors.New("the path contains . or ..")
	case len(seg) > maxSegmentBytes:
		return errors.New("a path segment is too long")
	case strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " "):
		return errors.New("a path segment ends with a dot or a space")
	}
	for _, r := range seg {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`\:*?"<>|`, r) {
			return errors.New("the path has a character that is not portable")
		}
	}
	base, _, _ := strings.Cut(seg, ".")
	if reservedName(strings.ToUpper(strings.TrimRight(base, " "))) {
		return errors.New("the path uses a name reserved by Windows")
	}
	return nil
}

func reservedName(s string) bool {
	switch s {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	for _, prefix := range []string{"COM", "LPT"} {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			switch rest {
			case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
				return true
			}
		}
	}
	return false
}
