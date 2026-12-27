// SPDX-License-Identifier: Apache-2.0

// A stand-in for ssh that runs the command on this machine. The host name says
// how it behaves.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

func main() {
	at := slices.Index(os.Args, "--")
	if at < 0 || !slices.Contains(os.Args[:at], "BatchMode=yes") || !slices.Contains(os.Args[:at], "StrictHostKeyChecking=yes") || len(os.Args) != at+3 {
		fmt.Fprintln(os.Stderr, "unexpected arguments", os.Args)
		os.Exit(255)
	}
	host, command := os.Args[at+1], strings.Fields(os.Args[at+2])
	switch host {
	case "unreachable":
		fmt.Fprintln(os.Stderr, "ssh: connect to host unreachable port 22: \x1b[31mConnection refused")
		os.Exit(255)
	case "old":
		fmt.Fprintln(os.Stderr, "the actions are add, list and remove")
		os.Exit(2)
	case "liar":
		fmt.Fprintln(os.Stderr, "run run-aaaaaaaaaaaaaaaaaaaaaaaaaa")
		fmt.Println(`{"schemaVersion":"1alpha2","outcome":"passed","exitCode":0}`)
		return
	case "future":
		fmt.Println(`{"schemaVersion":"7"}`)
		return
	case "endless":
		for {
			if _, err := os.Stdout.Write(make([]byte, 1<<20)); err != nil {
				return
			}
		}
	}
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if host == "breaks" {
		cmd.Stdin, cmd.Stdout = nil, nil
		in, _ := cmd.StdinPipe()
		cmd.Start()
		time.Sleep(700 * time.Millisecond)
		in.Close()
		cmd.Wait()
		os.Exit(255)
	}
	err := cmd.Run()
	if e, ok := err.(*exec.ExitError); ok {
		os.Exit(e.ExitCode())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(127)
	}
}
