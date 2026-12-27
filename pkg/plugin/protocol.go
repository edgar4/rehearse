// SPDX-License-Identifier: Apache-2.0

// Package plugin is the protocol between Thawtest and adapters that are
// separate programs, together with a small server for adapters written in Go.
//
// Messages are JSON-RPC 2.0 objects, one per line, over standard input and
// output. A process serves one operation: initialize, validate, preflight,
// the operation itself, shutdown.
//
// Protocol 2 adds credentials, and requests from the plugin to Thawtest while
// step.run or check.verify is active, which use the recovery environment.
package plugin

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"time"

	"github.com/edgar4/thawtest/pkg/spec"
)

const (
	ProtocolVersion  = "2"
	ProtocolVersion1 = "1"
	MaxFrameBytes    = 1 << 20
	MaxDepth         = 32

	// MaxChunk limits what a program prints and what a service answers, so
	// that it fits into a message.
	MaxChunk = 512 << 10
)

// ProtocolVersions lists what this package speaks, the newest first.
var ProtocolVersions = []string{ProtocolVersion, ProtocolVersion1}

const (
	MethodInitialize = "initialize"
	MethodValidate   = "validate"
	MethodPreflight  = "preflight"
	MethodDiscover   = "source.discover"
	MethodFetch      = "source.fetch"
	MethodPrepare    = "environment.prepare"
	MethodInspect    = "environment.inspect"
	MethodDestroy    = "environment.destroy"
	MethodRun        = "step.run"
	MethodVerify     = "check.verify"
	MethodShutdown   = "shutdown"

	// These go from the plugin to Thawtest.
	MethodStartService = "runtime.startService"
	MethodWaitPort     = "runtime.waitPort"
	MethodExec         = "runtime.exec"
	MethodExchange     = "runtime.exchange"

	NotifyCancel   = "cancel"
	NotifyProgress = "event.progress"
)

const (
	codeParse         = -32700
	codeInvalid       = -32600
	codeUnknownMethod = -32601
	codeAdapter       = -32001
)

type Message struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      *string        `json:"id,omitempty"`
	Method  string         `json:"method,omitempty"`
	Params  jsontext.Value `json:"params,omitempty"`
	Result  jsontext.Value `json:"result,omitempty"`
	Error   *Error         `json:"error,omitempty"`
}

type Error struct {
	Code    int        `json:"code"`
	Message string     `json:"message"`
	Data    *ErrorData `json:"data,omitempty"`
}

type ErrorData struct {
	Code      spec.Code `json:"code"`
	Retryable bool      `json:"retryable,omitempty"`
}

type InitializeParams struct {
	ProtocolVersions []string `json:"protocolVersions"`
	RunID            string   `json:"runId"`
	EngineVersion    string   `json:"engineVersion"`
}

type InitializeResult struct {
	ProtocolVersion string   `json:"protocolVersion"`
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	Version         string   `json:"version"`
	Capabilities    []string `json:"capabilities"`
	Idempotent      bool     `json:"idempotent"`
}

// Params are the parameters of every other method. Which optional ones are
// present depends on the method and on the permissions in the manifest.
type Params struct {
	OperationID string         `json:"operationId"`
	RunID       string         `json:"runId"`
	Deadline    time.Time      `json:"deadline"`
	Config      jsontext.Value `json:"config,omitempty"`
	MaxBytes    int64          `json:"maxBytes,omitempty"`
	MaxFiles    int64          `json:"maxFiles,omitempty"`

	// HostPaths maps config properties to approved files on this machine.
	HostPaths map[string]string `json:"hostPaths,omitempty"`
	// Artifacts maps the source IDs in the config to fetched backups.
	Artifacts map[string]string `json:"artifacts,omitempty"`
	// Workspace is the folder with restored files, for reading only.
	Workspace string `json:"workspace,omitempty"`
	// Output is an empty folder. What is written there is checked and then
	// added to the workspace under the same relative names.
	Output string `json:"output,omitempty"`
	// Destination is the file that source.fetch must create.
	Destination string `json:"destination,omitempty"`
	Point       *Point `json:"point,omitempty"`
	// Token proves that a run created a resource. Treat it as a secret.
	Token string `json:"token,omitempty"`
	// DataDir is a private folder that an environment may use between runs.
	DataDir string `json:"dataDir,omitempty"`
	// Target asks source.discover for the newest backup that is not after it.
	// Only protocol 2 has it.
	Target *time.Time `json:"target,omitempty"`
	// Credentials maps config properties to secrets. Only protocol 2 has it.
	Credentials map[string]string `json:"credentials,omitempty"`

	runtime *Runtime
}

// StartServiceParams describe a container that other services reach by name.
type StartServiceParams struct {
	Name string `json:"name"`
	// Image must be the value of a config property with the role image.
	Image   string            `json:"image"`
	Command []string          `json:"command,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	User    string            `json:"user,omitempty"`
	// Files are copied from the workspace and mounted read-only.
	Files []ServiceFiles `json:"files,omitempty"`
	// Scratch are writable in-memory folders; everything else is read-only.
	Scratch []Scratch `json:"scratch,omitempty"`
	// Disk are writable folders on disk. Their size counts against maxBytes of
	// the plan, and a service that exceeds it is stopped.
	Disk []Scratch `json:"disk,omitempty"`
	// Aliases are further names under which other services reach this one.
	Aliases []string `json:"aliases,omitempty"`
}

type ServiceFiles struct {
	Path   string `json:"path"`   // in the workspace
	Target string `json:"target"` // absolute path in the container
}

type Scratch struct {
	Target string `json:"target"`
	Bytes  int64  `json:"bytes"`
}

type WaitPortParams struct {
	Service string `json:"service"`
	Port    int    `json:"port"`
}

type ExecParams struct {
	Service string            `json:"service"`
	Command []string          `json:"command"`
	Env     map[string]string `json:"env,omitempty"`
	Stdin   *Input            `json:"stdin,omitempty"`
	// MaxOutput is at most MaxChunk, which is also the default.
	MaxOutput int64 `json:"maxOutput,omitempty"`
}

// Input names exactly one thing that a program reads from standard input.
// Thawtest passes it on, so its size does not matter.
type Input struct {
	Artifact string `json:"artifact,omitempty"` // ID of a source in the config
	File     string `json:"file,omitempty"`     // path in the workspace
	Output   string `json:"output,omitempty"`   // path below the output folder
	Text     string `json:"text,omitempty"`
	Gzip     bool   `json:"gzip,omitempty"` // decompress it first
}

// ExecResult is the answer to runtime.exec. Bytes are Base64 in JSON.
type ExecResult struct {
	ExitCode int    `json:"exitCode"`
	Stdout   []byte `json:"stdout"`
}

type ExchangeParams struct {
	Service     string `json:"service"`
	Port        int    `json:"port"`
	Request     []byte `json:"request"`
	MaxResponse int64  `json:"maxResponse,omitempty"`
}

type ExchangeResult struct {
	Response []byte `json:"response"`
}

type Point struct {
	ID               string     `json:"id"`
	RecoveredAt      *time.Time `json:"recoveredAt,omitempty"`
	SHA256           string     `json:"sha256,omitempty"`
	SizeBytes        int64      `json:"sizeBytes"`
	Locator          string     `json:"locator,omitempty"`
	ConsistencyGroup string     `json:"consistencyGroup,omitempty"`
	// Parts are the backups and logs that lead to this point, oldest first.
	// Only protocol 2 has them; Serve leaves them out for an older one.
	Parts []Part `json:"parts,omitempty"`
}

type Part struct {
	ID string `json:"id"`
	// Type is full, incremental or log.
	Type        string    `json:"type"`
	RecoveredAt time.Time `json:"recoveredAt"`
	SHA256      string    `json:"sha256"`
	SizeBytes   int64     `json:"sizeBytes"`
}

type PreflightResult struct {
	Capabilities []string `json:"capabilities"`
}

type PrepareResult struct {
	// Path is a new, empty folder that only this user can access.
	Path string `json:"path"`
}

type InspectResult struct {
	Ownership string `json:"ownership"` // absent, proven or unproven
}

type VerifyResult struct {
	Status   string         `json:"status"` // passed or failed
	Code     spec.Code      `json:"code"`
	Category string         `json:"category,omitempty"`
	Message  string         `json:"message,omitempty"`
	Evidence jsontext.Value `json:"evidence,omitempty"`
}

type CancelParams struct {
	OperationID string `json:"operationId"`
}

type ProgressParams struct {
	OperationID string  `json:"operationId"`
	Progress    float64 `json:"progress"`
	Message     string  `json:"message,omitempty"`
}

var errFrame = errors.New("the message is not a valid frame")

// Reader reads one message per line.
type Reader struct{ s *bufio.Scanner }

func NewReader(r io.Reader) *Reader {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), MaxFrameBytes+1)
	return &Reader{s}
}

// Read returns io.EOF at the end of the input. Any other error means that the
// other side does not follow the protocol.
func (r *Reader) Read() (*Message, error) {
	if !r.s.Scan() {
		if r.s.Err() != nil {
			return nil, errFrame
		}
		return nil, io.EOF
	}
	return parse(r.s.Bytes())
}

func parse(line []byte) (*Message, error) {
	d := jsontext.NewDecoder(bytes.NewReader(line))
	for {
		if _, err := d.ReadToken(); err == io.EOF {
			break
		} else if err != nil || d.StackDepth() > MaxDepth {
			return nil, errFrame
		}
	}
	var m Message
	if err := Decode(line, &m); err != nil || m.JSONRPC != "2.0" {
		return nil, errFrame
	}
	request := m.Method != ""
	if request && (m.Result != nil || m.Error != nil) || !request && (m.ID == nil || (m.Result == nil) == (m.Error == nil)) {
		return nil, errFrame
	}
	return &m, nil
}

// Decode refuses unknown and repeated fields.
func Decode(b []byte, v any) error {
	return jsonv2.Unmarshal(b, v, jsonv2.RejectUnknownMembers(true))
}

// Write sends one message.
func Write(w io.Writer, m Message) error {
	m.JSONRPC = "2.0"
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(b) >= MaxFrameBytes {
		return errFrame
	}
	_, err = w.Write(append(b, '\n'))
	return err
}
