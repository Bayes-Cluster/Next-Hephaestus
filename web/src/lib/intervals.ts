// How often the job metrics scalars and curves re-read while the workload runs. It lives
// outside the metrics component so pages can poll on it without pulling the chart bundle in.
export const jobMetricsRefreshInterval = 30_000
