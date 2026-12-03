package api

import (
	"fmt"
	"time"
)

const MaxWorkloadWaitSeconds = 25

// WorkloadWaitTimeout validates the wait window used by the workload REST endpoints.
func WorkloadWaitTimeout(seconds int) (time.Duration, error) {
	if seconds < 1 || seconds > MaxWorkloadWaitSeconds {
		return 0, Error{Code: "INVALID_ARGUMENT", Message: fmt.Sprintf("timeout_seconds must be between 1 and %d", MaxWorkloadWaitSeconds)}
	}
	return time.Duration(seconds) * time.Second, nil
}
