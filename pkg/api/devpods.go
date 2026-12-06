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
}

type ResizeDevPodRequest struct {
	Flavor string `json:"flavor"`
}

type DevPodExecRequest struct {
	Command        []string `json:"command"`
	Workdir        string   `json:"workdir,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	MaxOutputBytes int      `json:"max_output_bytes,omitempty"`
}

type DevPodExecResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	TimedOut   bool   `json:"timed_out"`
	Truncated  bool   `json:"truncated"`
	DurationMS int64  `json:"duration_ms"`
}
