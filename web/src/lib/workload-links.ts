// The dashboard route of one workload. A job carries its UID so that a link opens the same
// instance, and the list state in `params` survives opening and closing the drawer.
export function workloadLink(kind: string, name: string, uid?: string, params?: URLSearchParams) {
  const query = new URLSearchParams(params)
  if (uid) query.set("uid", uid)
  else query.delete("uid")
  return `/workloads/${kind}/${encodeURIComponent(name)}${query.toString() ? `?${query}` : ""}`
}
