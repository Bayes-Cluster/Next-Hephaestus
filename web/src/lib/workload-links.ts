// The dashboard route of one workload. A job carries its UID and its group, so that a link opens
// the same instance out of the same group's history, and the list state in `params` survives
// opening and closing the drawer.
export function workloadLink(kind: string, name: string, job: { uid?: string; group?: string } = {}, params?: URLSearchParams) {
  const query = new URLSearchParams(params)
  for (const key of ["uid", "group"] as const) {
    if (job[key]) query.set(key, job[key])
    else query.delete(key)
  }
  return `/workloads/${kind}/${encodeURIComponent(name)}${query.toString() ? `?${query}` : ""}`
}
