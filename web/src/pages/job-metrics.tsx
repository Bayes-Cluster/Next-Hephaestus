import { useQueries, useQueryClient } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"
import { CartesianGrid, Legend, Line, LineChart, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts"
import { QueryState } from "@/components/dashboard"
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
  let collection: MetricCollection = "complete"
  do {
    const page: { points: Point[] | null; next?: string; collection?: MetricCollection } = await get(
      withGroup(after ? `${path}?${new URLSearchParams({ after })}` : path, group), signal,
    )
    points.push(...(page.points ?? []))
    collection = page.collection ?? "complete"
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
// server reports it complete, or the attempts run out.
export const jobMetricsPendingPoll = 3_000
const pendingAttempts = 40
const failedAttempts = 5

export function JobMetrics({ job, group, live }: { job: Job; group: string; live: boolean }) {
  const client = useQueryClient()
  const previous = useRef({ group, uid: job.uid, live })
  useEffect(() => {
    const last = previous.current
    previous.current = { group, uid: job.uid, live }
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
  const attempts = useRef(new Map<string, { status: MetricCollection; count: number }>())
  const queries = useQueries({ queries: jobs.map(({ uid }) => ({
    queryKey: ["job-scalar-metrics", group, uid],
    queryFn: ({ signal }: { signal: AbortSignal }) => readMetricPoints(uid, group, signal).then((read) => {
      const state = attempts.current.get(uid)
      attempts.current.set(uid, { status: read.collection, count: state?.status === read.collection ? state.count + 1 : 1 })
      return read
    }),
    refetchInterval: uid !== job.uid ? false : (query: { state: { data?: MetricRead } }) => {
      if (live) return jobMetricsRefreshInterval
      const read = query.state.data
      const state = attempts.current.get(uid)
      const count = state && state.status === read?.collection ? state.count : 0
      if (read?.collection === "pending") return count < pendingAttempts ? jobMetricsPendingPoll : false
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
  const control = "max-w-full rounded-md border bg-background px-2 py-1"

  return <div className="min-w-0 space-y-3 text-sm">
    <div className="flex flex-wrap items-center gap-3">
      <label>Compare jobs{" "}
        <select className={control} value="" disabled={comparison.length >= 4 || !candidates.some(({ uid }) => !comparison.includes(uid))}
          onChange={(event) => setComparison([...comparison, event.target.value])}>
          <option value="" disabled>Select job</option>
          {candidates.filter(({ uid }) => !comparison.includes(uid)).map((candidate) =>
            <option key={candidate.uid} value={candidate.uid}>{label(candidate)}</option>)}
        </select>
      </label>
      {tags.length > 0 && <label>Tag{" "}
        <select className={control} value={tag} onChange={(event) => setTag(event.target.value)}>
          {tags.map((name) => <option key={name}>{name}</option>)}
        </select>
      </label>}
      <label><input type="checkbox" checked={smooth} onChange={(event) => setSmooth(event.target.checked)} /> Smoothing</label>
      <label><input type="checkbox" checked={log} onChange={(event) => setLog(event.target.checked)} /> Log Y axis</label>
    </div>
    {history.error && <p role="alert">{history.error}</p>}
    <ul className="space-y-1">
      {jobs.map((run, index) => <li key={run.uid} className="wrap-anywhere">
        {label(run)}
        {index > 0 && <button type="button" className="ml-2 underline" aria-label={`Remove ${label(run)}`}
          onClick={() => setComparison(comparison.filter((uid) => uid !== run.uid))}>Remove</button>}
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
