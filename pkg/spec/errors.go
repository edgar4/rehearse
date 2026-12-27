// SPDX-License-Identifier: Apache-2.0

package spec

import "errors"

// Code is a stable error code that may appear in reports.
type Code string

const (
	CodeOK                    Code = "OK"
	CodeConfigInvalid         Code = "CONFIG_INVALID"
	CodeVersionUnsupported    Code = "VERSION_UNSUPPORTED"
	CodeReferenceInvalid      Code = "REFERENCE_INVALID"
	CodeCapabilityUnavailable Code = "CAPABILITY_UNAVAILABLE"
	CodePolicyDenied          Code = "POLICY_DENIED"
	CodeSourceChanged         Code = "SOURCE_CHANGED"
	CodeSourceUnavailable     Code = "SOURCE_UNAVAILABLE"
	CodeIntegrityMismatch     Code = "INTEGRITY_MISMATCH"
	CodeLimitExceeded         Code = "LIMIT_EXCEEDED"
	CodeUnsafePath            Code = "UNSAFE_PATH"
	CodeAdapterError          Code = "ADAPTER_ERROR"
	CodeTimeout               Code = "TIMEOUT"
	CodeAssertionFailed       Code = "ASSERTION_FAILED"
	CodePluginProtocolError   Code = "PLUGIN_PROTOCOL_ERROR"
	CodeCancelled             Code = "CANCELLED"
	CodeJournalError          Code = "JOURNAL_ERROR"
	CodeCleanupIncomplete     Code = "CLEANUP_INCOMPLETE"
	CodeEvidenceUnknown       Code = "EVIDENCE_UNKNOWN"
	CodeObjectiveMissed       Code = "OBJECTIVE_MISSED"
	CodeMachineUnavailable    Code = "MACHINE_UNAVAILABLE"
)

// Error is a failure whose message is safe to show and store: it must never
// contain recovered data, secrets or absolute paths.
type Error struct {
	Code      Code   `json:"code"`
	Message   string `json:"message"`
	Stage     string `json:"stage"`
	TaskID    string `json:"taskId,omitempty"`
	Retryable bool   `json:"retryable,omitempty"`
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// NewError takes no format arguments so that raw operating system errors,
// which contain paths, do not end up in messages by accident.
func NewError(code Code, message string) *Error {
	return &Error{Code: code, Message: message}
}

// CodeOf returns the code of the first *Error in the chain, or "".
func CodeOf(err error) Code {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Code
	}
	return ""
}
