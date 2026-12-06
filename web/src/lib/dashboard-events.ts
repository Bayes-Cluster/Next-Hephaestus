import { useQueryClient, type Query } from "@tanstack/react-query"
import { useEffect } from "react"
import { resource } from "./api"

const workloadEvents = {
  jobs: ["job.failed", "job.succeeded"],
  devpods: ["devpod.idle_stopped", "devpod.idle_deleted", "devpod.max_runtime_stopped", "devpod.billing_hold"],
  workflows: ["workflow.failed", "workflow.succeeded"],
}

const workloadSummaryPaths = ["/api/v1/quota", "/api/v1/usage"]
const billingEvents = ["billing.warning", "billing.suspended", "billing.recovered"]
const billingPaths = [
  "/api/v1/me",
  "/api/v1/billing/summary",
  "/api/v1/billing/usage",
  "/api/v1/billing/ledger",
  "/api/v1/admin/billing/summary",
  "/api/v1/admin/groups",
]

function matchesWorkload(path: string) {
  const match = /^\/api\/v1\/(jobs|devpods|workflows)(?:\/[^/]+(?:\/(logs|metrics))?)?$/.exec(path)
  return match !== null && (match[1] !== "workflows" || match[2] !== "metrics")
}

export function useDashboardEvents(sessionKey: string | undefined) {
  const client = useQueryClient()

  useEffect(() => {
    if (!sessionKey) return

    // EventSource sends the session cookie and resumes with Last-Event-ID.
    const stream = new EventSource("/api/v1/events/stream?tail=1")
    const listeners = new AbortController()
    const options = { signal: listeners.signal }
    const invalidate = (matchesPath: (path: string) => boolean, activeOnly = false) => {
      const matches = ({ queryKey: [scope, path] }: Query) =>
        scope === "api" && typeof path === "string" && matchesPath(path.split("?", 1)[0])

      // React Query reuses an in-flight request when the query has no cached data.
      void client.cancelQueries({
        predicate: (query) => matches(query) && query.isActive() &&
          query.state.fetchStatus === "fetching" && query.state.data === undefined,
      })
      void client.invalidateQueries({ predicate: matches, type: activeOnly ? "active" : undefined })
    }

    // Cover changes committed between the first query reads and the live-tail checkpoint.
    stream.addEventListener("open", () => {
      invalidate((path) => workloadSummaryPaths.includes(path) || billingPaths.includes(path) || matchesWorkload(path), true)
    }, { ...options, once: true })

    // A failing stream usually means a dead session cookie: re-check me once, and the query's
    // own 401 transitions to the sign-in page.
    stream.addEventListener("error", () => {
      void client.invalidateQueries({ queryKey: ["api", "/api/v1/me"] })
    }, options)

    for (const [collection, kinds] of Object.entries(workloadEvents)) {
      const onWorkload = ({ data }: MessageEvent<string>) => {
        let event: { resource_name?: unknown } | null
        try {
          event = JSON.parse(data)
        } catch {
          return
        }
        if (typeof event?.resource_name !== "string" || !event.resource_name) return

        const detail = resource(collection, event.resource_name)
        const paths = [...workloadSummaryPaths, `/api/v1/${collection}`, detail, `${detail}/logs`]
        if (collection !== "workflows") paths.push(`${detail}/metrics`)
        invalidate((path) => paths.includes(path))
      }
      for (const kind of kinds) stream.addEventListener(kind, onWorkload, options)
    }
    const onBilling = () => invalidate((path) => billingPaths.includes(path))
    for (const kind of billingEvents) stream.addEventListener(kind, onBilling, options)

    return () => {
      listeners.abort()
      stream.close()
    }
  }, [client, sessionKey])
}
