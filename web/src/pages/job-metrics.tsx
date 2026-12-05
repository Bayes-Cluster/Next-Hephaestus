import { useQueries, useQueryClient } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"
import { CartesianGrid, Legend, Line, LineChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts"
import { ErrorAlert, QueryState } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { get, resource, useQuery, withGroup } from "@/lib/api"
import type { JobRecord } from "@/lib/types"

type Point = { tag: string; step: number; value: number }
export type MetricCollection = "complete" | "pending" | "failed"
type MetricRead = { points: Point[]; collection: MetricCollection }
type Job = Pick<JobRecord, "uid" | "name" | "kind">
const label = (job: Job) => `${job.name} (${job.uid})`

export async function readMetricPoints(uid: string, group: string, signal: AbortSignal): Promise<MetricRead> {
  const path = `${resource("job-history", uid)}/metrics`
  const points: Point[] = []
  let after = ""
  let collection: MetricCollection
  do {
    const page: { points: Point[] | null; next?: string; collection: MetricCollection } = await get(
      withGroup(after ? `${path}?${new URLSearchParams({ after })}` : path, group), signal,
    )
    points.push(...(page.points ?? []))
    // The status is required: a response without one is a contract violation, not a
    // completed collection.
    if (page.collection !== "complete" && page.collection !== "pending" && page.collection !== "failed") {
      throw new Error("metrics response has no collection status")
    }
    collection = page.collection
    after = page.next ?? ""
  } while (after)
  return { points, collection }
}

export function metricCurve(points: Pick<Point, "step" | "value">[], smooth: boolean, log: boolean) {
  let previous: number | undefined
  return [...points].sort((a, b) => a.step - b.step).map(({ step, value }) => {
    if (log && value <= 0) {
      previous = undefined
      return { step, value: null }
    }
    previous = smooth && previous !== undefined ? previous * 0.7 + value * 0.3 : value
    return { step, value: previous }
  })
}

export const jobMetricsRefreshInterval = 30_000
// A terminal curve that is still being collected grows through these polls until the
// server reports it complete; only failed scans retry with a bounded budget.
export const jobMetricsPendingPoll = 3_000
const failedAttempts = 5

export function JobMetrics({ job, group, live }: { job: Job; group: string; live: boolean }) {
  const client = useQueryClient()
  const previous = useRef({ group, uid: job.uid, live })
  const attempts = useRef(new Map<string, { status: MetricCollection; count: number }>())
  useEffect(() => {
    const last = previous.current
    previous.current = { group, uid: job.uid, live }
    if (last.group !== group || last.uid !== job.uid || (last.live && !live)) {
      // A new collection session starts with a fresh retry budget.
      attempts.current.clear()
    }
    if (live || !last.live || last.group !== group || last.uid !== job.uid) return
    const match = { queryKey: ["job-scalar-metrics", group, job.uid], exact: true } as const
    // An in-flight poll may have started before the final scalars were written.
    void client.cancelQueries(match).then(() => client.refetchQueries({ ...match, type: "active" }))
  }, [client, group, job.uid, live])
  const history = useQuery<JobRecord[]>(withGroup("/api/v1/job-history", group))
  const [comparison, setComparison] = useState<string[]>([])
  const [selectedTag, setTag] = useState("")
  const [smooth, setSmooth] = useState(false)
  const [log, setLog] = useState(false)
  const candidates = (history.data ?? []).filter(({ uid, kind }) =>
    uid !== job.uid && (kind === "job" || kind === "jobset"),
  )
  const jobs = [job, ...comparison.flatMap((uid) => candidates.filter((candidate) => candidate.uid === uid))]
  const queries = useQueries({ queries: jobs.map(({ uid }) => ({
    queryKey: ["job-scalar-metrics", group, uid],
    queryFn: ({ signal }: { signal: AbortSignal }) => readMetricPoints(uid, group, signal).then((read) => {
      // Retry accounting belongs to the primary job's terminal polling alone.
      if (uid === job.uid && !live) {
        const key = `${group}/${uid}`
        const state = attempts.current.get(key)
        attempts.current.set(key, { status: read.collection, count: state?.status === read.collection ? state.count + 1 : 1 })
      }
      return read
    }),
    refetchInterval: uid !== job.uid ? false : (query: { state: { data?: MetricRead } }) => {
      if (live) return jobMetricsRefreshInterval
      const read = query.state.data
      const state = attempts.current.get(`${group}/${uid}`)
      const count = state && state.status === read?.collection ? state.count : 0
      if (read?.collection === "pending") return jobMetricsPendingPoll
      if (read?.collection === "failed") return count <= failedAttempts ? jobMetricsPendingPoll * 2 ** (count - 1) : false
      return false
    },
    staleTime: jobMetricsRefreshInterval,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
    retry: false,
  })) })
  const tags = [...new Set(queries.flatMap(({ data }) => (data?.points ?? []).map(({ tag }) => tag)))].sort()
  const tag = tags.includes(selectedTag) ? selectedTag : tags[0]
  const curves = jobs.map((run, index) => ({
    run,
    color: `var(--chart-${index + 1})`,
    data: metricCurve(queries[index].data?.points.filter((point) => point.tag === tag) ?? [], smooth, log),
  }))
  const plotted = curves.filter(({ data }) => data.some(({ value }) => value !== null))

  return <div className="min-w-0 space-y-3 text-sm">
    <div className="flex flex-wrap items-center gap-3">
      <label className="flex items-center gap-2">Compare jobs{" "}
        <Select value="" onValueChange={(uid) => setComparison([...comparison, uid])}>
          <SelectTrigger size="sm" className="max-w-64" aria-label="Compare jobs"
            disabled={comparison.length >= 4 || !candidates.some(({ uid }) => !comparison.includes(uid))}>
            <SelectValue placeholder="Select job" />
          </SelectTrigger>
          <SelectContent>
            {candidates.filter(({ uid }) => !comparison.includes(uid)).map((candidate) =>
              <SelectItem key={candidate.uid} value={candidate.uid}>{label(candidate)}</SelectItem>)}
          </SelectContent>
        </Select>
      </label>
      {tags.length > 0 && <label className="flex items-center gap-2">Tag{" "}
        <Select value={tag} onValueChange={setTag}>
          <SelectTrigger size="sm" className="max-w-64" aria-label="Tag"><SelectValue /></SelectTrigger>
          <SelectContent>
            {tags.map((name) => <SelectItem key={name} value={name}>{name}</SelectItem>)}
          </SelectContent>
        </Select>
      </label>}
      <label className="flex items-center gap-2"><Checkbox checked={smooth} onCheckedChange={(checked) => setSmooth(checked === true)} />Smoothing</label>
      <label className="flex items-center gap-2"><Checkbox checked={log} onCheckedChange={(checked) => setLog(checked === true)} />Log Y axis</label>
    </div>
    {history.error && <ErrorAlert>{history.error}</ErrorAlert>}
    <ul className="space-y-1">
      {jobs.map((run, index) => <li key={run.uid} className="wrap-anywhere">
        {label(run)}
        {index > 0 && <Button type="button" variant="link" size="sm" className="ml-2 h-auto p-0" aria-label={`Remove ${label(run)}`}
          onClick={() => setComparison(comparison.filter((uid) => uid !== run.uid))}>Remove</Button>}
        <QueryState query={{ loading: queries[index].isPending, error: queries[index].error?.message, data: queries[index].data }}
          loadingText="Loading metrics…">
          {queries[index].data && !plotted.some(({ run: series }) => series.uid === run.uid) &&
            <span className="ml-2 text-muted-foreground">
              {log && curves[index].data.length ? "No positive values" : "No metric samples"}
            </span>}
        </QueryState>
      </li>)}
    </ul>
    {plotted.length > 0 && <ResponsiveContainer width="100%" height={320}>
      <LineChart title={tag}>
        <CartesianGrid stroke="var(--border)" />
        <XAxis type="number" dataKey="step" domain={["dataMin", "dataMax"]} label="Step" allowDecimals={false} height={44} />
        <YAxis type="number" scale={log ? "log" : "linear"}
          domain={([min, max]: readonly [number, number]) => log && min === max ? [min / 2 || min, max] : [min, max]} />
        <Tooltip labelFormatter={(step) => `Step ${step}`} />
        <Legend />
        {plotted.map(({ run, data, color }) => <Line key={run.uid} name={label(run)} data={data}
          dataKey="value" stroke={color} strokeWidth={2} dot={data.length <= 30 ? { r: 2 } : false}
          isAnimationActive={false} />)}
      </LineChart>
    </ResponsiveContainer>}
  </div>
}
