// SPDX-License-Identifier: Apache-2.0

//go:build unix

package journal

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestLockEndsWhileAStartingProcessHasACopy(t *testing.T) {
	s := open(t)
	first, err := s.acquire("x")
	if err != nil {
		t.Fatal(err)
	}
	inherited, err := unix.Dup(int(first.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(inherited)
	first.Close()
	second, err := s.acquire("x")
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
}
