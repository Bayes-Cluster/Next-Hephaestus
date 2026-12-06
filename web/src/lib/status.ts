// One home for the workload status checks the pages used to hardcode, mirroring the Go
// Terminal() methods on api.JobInfo and api.WorkflowInfo so the UI cannot drift from the
// backend. Deleted is a real backend value on history-bearing rows, where it is terminal; a
// DevPod never completes, so its checks are about being stopped, not terminal.

export function isJobTerminal(status: string) {
  return status === "Succeeded" || status === "Failed"
}

export function isWorkflowTerminal(status: string) {
  return status === "Succeeded" || status === "Failed" || status === "Error"
}

// A terminating workflow still runs pods until the executor drains them, so the Overview
// counts it under running.
export function isWorkflowRunning(status: string) {
  return status === "Running" || status === "Terminating"
}

// A live workload record is one still on its way somewhere: history rows, including a Deleted
// one, are finished.
export function isLiveStatus(status: string) {
  return !isWorkflowTerminal(status) && status !== "Deleted"
}

// A DevPod is stopped when its status says so or any stop reason is set — a billing hold or a
// runtime limit must not offer Start either.
export function isDevPodStopped(pod: { status: string; stop_reason?: string }) {
  return Boolean(pod.stop_reason) || pod.status === "Stopped"
}

// Mirrors DevPodInfo.Settled in the Go API: Running or stopped for any reason; Pending and
// Queued are transitional and converge on their own after Start or Stop.
export function isDevPodSettled(pod: { status: string; stop_reason?: string }) {
  return Boolean(pod.stop_reason) || isDevPodStopped(pod) || pod.status === "Running" || pod.status === "Failed"
}

// An artifact import is on its way: waiting for the archive, running the import Job, or
// paused in archive recovery. None of these progresses without help, so only importing is
// worth polling.
export function isImportTransferring(status: string) {
  return status === "importing"
}
