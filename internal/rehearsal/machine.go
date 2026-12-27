// SPDX-License-Identifier: Apache-2.0

package rehearsal

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

// Machine is where a member runs. SSH is empty for this machine.
type Machine struct {
	SSH      []string
	Program  string
	StateDir string
	// Address tells whether two names mean the same machine; it is empty for
	// this one.
	Address string
}

var (
	name = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	host = regexp.MustCompile(`^[A-Za-z0-9:][A-Za-z0-9.:_-]{0,252}$`)
	user = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)
	// ssh hands the command to a shell, so only harmless characters may pass.
	remotePath  = regexp.MustCompile(`^[A-Za-z0-9_./:~][A-Za-z0-9_./:~-]*$`)
	windowsPath = regexp.MustCompile(`^/([A-Za-z]:/)`)
)

// sshOptions never ask a question, never accept an unknown machine, and give
// the other machine no way back.
var sshOptions = []string{"-T", "-x", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=20",
	"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=4", "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no",
	"-o", "ControlMaster=no", "-o", "ControlPath=none"}

func invalid(format string, args ...any) error {
	return spec.NewError(spec.CodeConfigInvalid, fmt.Sprintf(format, args...))
}

// ParseMachine reads NAME=ssh://user@host:port/state-folder, NAME=local or
// NAME=local:STATE_FOLDER. The program is only for other machines.
func ParseMachine(s, self, stateDir, program string) (string, Machine, error) {
	id, address, _ := strings.Cut(s, "=")
	if !name.MatchString(id) {
		return "", Machine{}, invalid("a machine must look like NAME=ssh://user@host or NAME=local")
	}
	if address == "local" {
		return id, Machine{Program: self, StateDir: stateDir}, nil
	}
	if dir, ok := strings.CutPrefix(address, "local:"); ok && dir != "" {
		return id, Machine{Program: self, StateDir: dir}, nil
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "ssh" || !host.MatchString(u.Hostname()) || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", Machine{}, invalid("the address of the machine %s must look like ssh://user@host:port/state-folder", id)
	}
	m := Machine{SSH: append([]string{}, sshOptions...), Program: program, Address: strings.ToLower(u.Hostname()) + ":" + cmp.Or(u.Port(), "22")}
	if u.User != nil {
		if _, set := u.User.Password(); set || !user.MatchString(u.User.Username()) {
			return "", Machine{}, invalid("the address of the machine %s has a password or an unusual user name; ssh finds keys by itself", id)
		}
		m.SSH = append(m.SSH, "-l", u.User.Username())
	}
	if u.Port() != "" {
		m.SSH = append(m.SSH, "-p", u.Port())
	}
	m.SSH = append(m.SSH, "--", u.Hostname())
	if u.Path != "" && u.Path != "/" {
		m.StateDir = windowsPath.ReplaceAllString(u.Path, "$1")
	}
	if !remotePath.MatchString(program) || m.StateDir != "" && !remotePath.MatchString(m.StateDir) {
		return "", Machine{}, invalid("the program and the state folder of the machine %s may only have letters, digits and _ . / : ~ -", id)
	}
	return id, m, nil
}

func (m Machine) command(args []string) *exec.Cmd {
	if m.StateDir != "" {
		args = append(args, "--state-dir", m.StateDir)
	}
	if m.SSH == nil {
		return exec.Command(m.Program, args...)
	}
	return exec.Command("ssh", append(append([]string{}, m.SSH...), m.Program+" "+strings.Join(args, " "))...)
}

const (
	maxAnswer = 32 << 20
	maxLog    = 1 << 20
	// patience is how long a stopped run may take for its cleanup, which a
	// plan limits to an hour.
	patience = 61 * time.Minute
)

// answer has no other method of its buffer, because io.Copy would use
// ReadFrom and pass the limit.
type answer struct {
	b        []byte
	tooLarge bool
}

func (a *answer) Write(b []byte) (int, error) {
	if len(a.b)+len(b) > maxAnswer {
		a.tooLarge = true
		return 0, io.ErrShortBuffer
	}
	a.b = append(a.b, b...)
	return len(b), nil
}

var (
	runLine   = regexp.MustCompile(`^run (run-[a-z2-7]{26})$`)
	errorLine = regexp.MustCompile(`^error ([A-Z][A-Z_]{0,63}): `)
)

// diagnostics passes on what a member writes to standard error, and finds the
// ID of its run and the reason of a refusal in it.
type diagnostics struct {
	prefix  string
	out     io.Writer
	line    []byte
	written int
	started func(runID string)
	runID   string
	refused spec.Code
}

func (d *diagnostics) Write(b []byte) (int, error) {
	for _, c := range b {
		if c != '\n' && len(d.line) < 4096 {
			d.line = append(d.line, c)
			continue
		}
		d.flush()
		if c != '\n' {
			d.line = append(d.line, c)
		}
	}
	return len(b), nil
}

func (d *diagnostics) flush() {
	text := strings.Map(func(r rune) rune {
		if r == '\t' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, string(d.line))
	d.line = d.line[:0]
	if m := runLine.FindStringSubmatch(text); m != nil && d.runID == "" {
		d.runID = m[1]
		d.started(d.runID)
	}
	if m := errorLine.FindStringSubmatch(text); m != nil {
		d.refused = spec.Code(m[1])
	}
	if text != "" && d.written < maxLog {
		n, _ := fmt.Fprintf(d.out, "%s | %s\n", d.prefix, text)
		d.written += n
	}
}

func failed(code spec.Code, message string) spec.MemberResult {
	return spec.MemberResult{Status: spec.StatusError, Code: code, Message: message}
}

// run starts the plan of a member and waits for its report. When ctx ends, the
// machine is told to stop the run, and its report still counts.
func (m Machine) run(ctx context.Context, x spec.Member, target *time.Time, log io.Writer, started func(runID string)) spec.MemberResult {
	args := []string{"plans", "run", x.Plan, "--attached", "--format", "json"}
	if x.SHA256 != "" {
		args = append(args, "--expect-sha256", x.SHA256)
	}
	if target != nil {
		args = append(args, "--target-time", target.Format(time.RFC3339Nano))
	}
	cmd := m.command(args)
	detach(cmd)
	var out answer
	diag := &diagnostics{prefix: x.ID, out: log, started: started}
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &out, diag, 5*time.Second
	in, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return failed(spec.CodeMachineUnavailable, "the program that reaches the machine cannot be started; for other machines, this is ssh")
	}
	ended := make(chan struct{})
	go func() {
		select {
		case <-ended:
			return
		case <-ctx.Done():
		}
		in.Close()
		select {
		case <-ended:
		case <-time.After(patience):
			cmd.Process.Kill()
		}
	}()
	cmd.Wait()
	close(ended)
	diag.flush()

	res := m.result(x, target, out, cmd.ProcessState.ExitCode(), diag)
	res.RunID = diag.runID
	return res
}

func (m Machine) result(x spec.Member, target *time.Time, out answer, exit int, diag *diagnostics) spec.MemberResult {
	switch {
	case out.tooLarge:
		return failed(spec.CodeLimitExceeded, "the answer of the machine is too large")
	case (exit == 255 || exit < 0) && diag.runID == "" && diag.refused == "":
		return failed(spec.CodeMachineUnavailable, "the machine cannot be reached; the reason is in the log")
	case exit == 255 || exit < 0:
		return failed(spec.CodeMachineUnavailable, "the connection ended before the report arrived; look at the run on the machine")
	case len(bytes.TrimSpace(out.b)) > 0:
		return evaluate(x, target, out.b, exit, diag.runID)
	case diag.refused != "" && diag.refused != spec.CodeOK:
		return failed(diag.refused, "the machine refused the run; the reason is in the log")
	case diag.runID != "":
		return failed(spec.CodeMachineUnavailable, "the connection ended before the report arrived; look at the run on the machine")
	}
	return failed(spec.CodeMachineUnavailable, "Thawtest did not start on the machine, or is too old there; the reason is in the log")
}

var statuses = map[spec.Outcome]spec.Status{
	spec.OutcomePassed: spec.StatusPassed, spec.OutcomeFailed: spec.StatusFailed, spec.OutcomeError: spec.StatusError,
	spec.OutcomeCancelled: spec.StatusCancelled, spec.OutcomeInconclusive: spec.StatusUnknown,
}

// evaluate accepts a report only if it answers the request.
func evaluate(x spec.Member, target *time.Time, out []byte, exit int, runID string) spec.MemberResult {
	var version struct{ SchemaVersion string }
	if json.Unmarshal(out, &version) == nil && version.SchemaVersion != "" && version.SchemaVersion != spec.ReportVersion {
		return failed(spec.CodeVersionUnsupported, "the machine wrote a report in another version; use the same version of Thawtest everywhere")
	}
	var r spec.Report
	if schemas.Validate(schemas.Report, out) != nil || json.Unmarshal(out, &r) != nil {
		return failed(spec.CodeAdapterError, "the answer of the machine is not a report")
	}
	switch {
	case r.RunID != runID, r.PlanName != x.Plan, x.SHA256 != "" && r.PlanSHA256 != x.SHA256,
		target != nil && (r.RecoveryTarget == nil || !r.RecoveryTarget.Equal(*target)),
		r.ExitCode != exit, (r.Outcome == spec.OutcomePassed) != (exit == 0), exit != 0 && (len(r.Causes) == 0 || r.Causes[0].Code == spec.CodeOK):
		return failed(spec.CodeAdapterError, "the report of the machine does not belong to this request")
	}
	res := spec.MemberResult{Status: statuses[r.Outcome], Code: spec.CodeOK, Report: &r}
	if exit != 0 {
		res.Code, res.Message = r.Causes[0].Code, r.Causes[0].Message
	}
	return res
}
