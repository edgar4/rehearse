// SPDX-License-Identifier: Apache-2.0

// Package plugin is the protocol between Rehearse and adapters that are
// separate programs, together with a small server for adapters written in Go.
//
// Messages are JSON-RPC 2.0 objects, one per line, over standard input and
// output. A process serves one operation: initialize, validate, preflight,
// the operation itself, shutdown.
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

	"github.com/edgar4/rehearse/pkg/spec"
)

const (
	ProtocolVersion = "1"
	MaxFrameBytes   = 1 << 20
	MaxDepth        = 32
)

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
}

type Point struct {
	ID               string     `json:"id"`
	RecoveredAt      *time.Time `json:"recoveredAt,omitempty"`
	SHA256           string     `json:"sha256,omitempty"`
	SizeBytes        int64      `json:"sizeBytes"`
	Locator          string     `json:"locator,omitempty"`
	ConsistencyGroup string     `json:"consistencyGroup,omitempty"`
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
