package api

const (
	DefaultDevPodExecTimeoutSeconds = 60
	MaxDevPodExecTimeoutSeconds     = 600
	DefaultDevPodExecOutputBytes    = 64 << 10
	MaxDevPodExecOutputBytes        = 256 << 10
	DevPodIdleStop                  = "stop"
	DevPodIdleDelete                = "delete"
	DevPodIdleOff                   = "off"
)

type UpdateDevPodRequest struct {
	Flavor             string `json:"flavor,omitempty"`
	OnIdle             string `json:"on_idle,omitempty" jsonschema:"Idle policy: stop, delete, or off"`
	IdleTimeoutMinutes *int   `json:"idle_timeout_minutes,omitempty"`
	MaxRuntimeMinutes  *int   `json:"max_runtime_minutes,omitempty" jsonschema:"Maximum running time in minutes; 0 uses the platform default, negative turns the limit off"`
	// Ports swaps the preview port whitelist without a restart. Omitted keeps the ports,
	// an empty list clears them, and unlike the flavor it touches only an annotation,
	// never the pod template.
	Ports *[]int `json:"ports,omitempty" jsonschema:"Preview ports to expose; omit to keep, empty to clear; unique integers between 1024 and 65535"`
}

type DevPodExecRequest struct {
	Command        []string `json:"command" jsonschema:"argv to run; the first entry is the executable and no argument may contain NUL"`
	Workdir        string   `json:"workdir,omitempty" jsonschema:"Absolute container working directory"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty" jsonschema:"Capture timeout in seconds, 0 to 600; 0 uses 60"`
	MaxOutputBytes int      `json:"max_output_bytes,omitempty" jsonschema:"Captured bytes per stream, 0 to 262144; 0 uses 65536"`
}

type DevPodExecResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	TimedOut   bool   `json:"timed_out"`
	Truncated  bool   `json:"truncated"`
	DurationMS int64  `json:"duration_ms"`
}
