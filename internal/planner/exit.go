// SPDX-License-Identifier: Apache-2.0

package planner

import "github.com/edgar4/rehearse/pkg/spec"

// RefusalExit is the exit code for a plan that was refused before a run began.
func RefusalExit(err error) int {
	switch spec.CodeOf(err) {
	case spec.CodeConfigInvalid, spec.CodeVersionUnsupported, spec.CodeReferenceInvalid:
		return 2
	case spec.CodeCapabilityUnavailable, spec.CodePolicyDenied, spec.CodeUnsafePath:
		return 5
	}
	return 3
}
