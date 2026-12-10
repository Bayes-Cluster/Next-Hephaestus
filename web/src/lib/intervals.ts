// How often the job metrics scalars and curves re-read while the workload runs. It lives
// outside the metrics component so pages can poll on it without pulling the chart bundle in.
export const jobMetricsRefreshInterval = 30_000

// How often workload drawers re-read while something of theirs is in flight: a job's history
// discovery, an artifact import and a DevPod settling after an action.
export const workloadPollMs = 2000

// How often a drawer waits for a cluster-side transition it cannot watch directly: a workflow
// draining to terminal, an artifact or volume transfer settling.
export const convergencePollMs = 3000
