package api

import (
	"fmt"
	"time"
)

const (
	// MaxWorkloadWaitSeconds bounds one wait window on the REST endpoints.
	MaxWorkloadWaitSeconds = 25
	// MaxMCPWaitSeconds bounds the local timeout of the MCP wait tools, which loop
	// MaxWorkloadWaitSeconds windows until terminal or until this bound passes.
	MaxMCPWaitSeconds = 300
)

// WorkloadWaitTimeout validates the wait window used by the workload REST endpoints.
func WorkloadWaitTimeout(seconds int) (time.Duration, error) {
	if seconds < 1 || seconds > MaxWorkloadWaitSeconds {
		return 0, Error{Code: "INVALID_ARGUMENT", Message: fmt.Sprintf("timeout_seconds must be between 1 and %d", MaxWorkloadWaitSeconds)}
	}
	return time.Duration(seconds) * time.Second, nil
}

// MCPWaitTimeout validates the local timeout of the MCP wait tools: at least one second,
// at most MaxMCPWaitSeconds. The REST window bound stays separate.
func MCPWaitTimeout(seconds int) (time.Duration, error) {
	if seconds < 1 || seconds > MaxMCPWaitSeconds {
		return 0, Error{Code: "INVALID_ARGUMENT", Message: fmt.Sprintf("timeout_seconds must be between 1 and %d", MaxMCPWaitSeconds)}
	}
	return time.Duration(seconds) * time.Second, nil
}
