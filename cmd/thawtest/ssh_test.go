// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/pkg/spec"
)

// TestRehearsalOverSSH uses the real ssh and an sshd of its own, which only
// listens on the loopback address and accepts one new key.
func TestRehearsalOverSSH(t *testing.T) {
	if os.Getenv("THAWTEST_TEST_SSH") != "1" {
		t.Skip("set THAWTEST_TEST_SSH=1 to start an SSH server on the loopback address")
	}
	dir := t.TempDir()
	in := func(name string) string { return filepath.Join(dir, name) }
	write := func(name, text string, mode os.FileMode) {
		if err := os.WriteFile(in(name), []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"host", "user"} {
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", in(key)).CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	write("sshd_config", fmt.Sprintf("Port %d\nListenAddress 127.0.0.1\nHostKey %s\nAuthorizedKeysFile %s\nPidFile none\nStrictModes no\nUsePAM no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\n", port, in("host"), in("user.pub")), 0o600)
	write("ssh_config", fmt.Sprintf("IdentityFile %s\nIdentitiesOnly yes\nUserKnownHostsFile %s\nGlobalKnownHostsFile none\n", in("user"), in("known_hosts")), 0o600)
	write("known_hosts", "", 0o600)
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(in("bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	write("bin/ssh", fmt.Sprintf("#!/bin/sh\necho $$ > %s\nexec %s -F %s \"$@\"\n", in("pid"), ssh, in("ssh_config")), 0o700)
	t.Setenv("PATH", in("bin")+":"+os.Getenv("PATH"))

	server := exec.Command("/usr/sbin/sshd", "-D", "-e", "-f", in("sshd_config"))
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Process.Kill(); server.Wait() })
	for i := 0; ; i++ {
		if c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			c.Close()
			break
		}
		if i == 100 {
			t.Fatal("sshd did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}

	good := machine(t, "good", time.Now())
	slow := machine(t, "slow", time.Now(), "maxBytes: 10485760", "maxBytes: 109951162777600", "        metadata: fixtures/backup.metadata.json\n", "")
	if err := sparse(filepath.Join(slow.dir, "fixtures", "backup.tar.gz"), 64<<30); err != nil {
		t.Fatal(err)
	}
	here := site{t, t.TempDir()}
	run := func(m site, plan, limit string) (result, spec.MemberResult) {
		t.Helper()
		r, rep := here.rehearse("  members: [{id: x, machine: x, plan: "+plan+"}]\n  policies: {maxDuration: "+limit+"}\n", "--machine", "x="+m.address("127.0.0.1:"+strconv.Itoa(port)))
		return r, memberByID(rep, "x")
	}
	if r, x := run(good, "good", "1m"); r.exit != 3 || x.Code != spec.CodeMachineUnavailable || !strings.Contains(r.stderr, "Host key verification failed") {
		t.Errorf("unknown machine: %+v", r)
	}
	key, err := os.ReadFile(in("host.pub"))
	if err != nil {
		t.Fatal(err)
	}
	write("known_hosts", fmt.Sprintf("[127.0.0.1]:%d %s", port, key), 0o600)
	if r, _ := run(good, "good", "1m"); r.exit != 0 {
		t.Errorf("known machine: %+v", r)
	}
	ended := func(id string) {
		t.Helper()
		for i := 0; ; i++ {
			if r := slow.exec("report", id, "--state-dir", "state"); strings.Contains(r.stdout, `"outcome": "cancelled"`) {
				return
			} else if i == 100 {
				t.Fatalf("the run goes on: %+v", r)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	r, x := run(slow, "slow", "3s")
	if r.exit != 3 || x.Report == nil || x.Status != spec.StatusCancelled {
		t.Errorf("time limit: %+v", r)
	}
	ended(x.RunID)

	go func() {
		time.Sleep(3 * time.Second)
		b, _ := os.ReadFile(in("pid"))
		exec.Command("kill", "-9", strings.TrimSpace(string(b))).Run()
	}()
	r, x = run(slow, "slow", "1m")
	if r.exit != 3 || x.Code != spec.CodeMachineUnavailable || x.RunID == "" {
		t.Errorf("broken connection: %+v", r)
	}
	ended(x.RunID)
}
