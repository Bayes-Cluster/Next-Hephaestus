import type { ReactNode } from "react"
import { QueryState, Status } from "@/components/dashboard"
import { WorkloadLogs } from "@/components/workload-logs"
import { useQuery } from "@/lib/api"
import type { DevPodInfo, JobInfo, WorkflowInfo } from "@/lib/types"
import { Progress } from "@/components/ui/progress"
import { date, number } from "@/lib/format"
import type { WorkloadMetrics } from "@/lib/types"
import { JobAction, type JobRemoval } from "./job-action"

type DetailProps = { path: string }
type Workload = Pick<JobInfo, "status" | "created_at">

export function DevPodDetail({ path }: DetailProps) {
  const query = useQuery<DevPodInfo>(path)
  return <WorkloadDetail<DevPodInfo> path={path} query={query}>{(pod) => {
    const idlePolicy = pod.on_idle === "stop" && pod.idle_timeout_minutes > 0
      ? `Stop after ${pod.idle_timeout_minutes} min`
      : pod.on_idle
    return <dl className="grid gap-3 sm:grid-cols-2">
      <DetailField label="Image">{pod.image}</DetailField>
      <DetailField label="Ports">{pod.ports?.join(", ") || "None"}</DetailField>
      <DetailField label="Idle policy">{idlePolicy}</DetailField>
    </dl>
  }}</WorkloadDetail>
}

type JobDetailProps = DetailProps & { onJobRemoved: JobRemoval }

export function JobDetail({ path, onJobRemoved }: JobDetailProps) {
  const query = useQuery<JobInfo>(path)
  return <WorkloadDetail<JobInfo> path={path} query={query}>{(job) => <>
    <JobAction key={job.uid} path={path} job={job} disabled={query.loading || Boolean(query.error)} onJobRemoved={onJobRemoved} />
    <dl className="grid gap-3 sm:grid-cols-2">
      <DetailField label="Queue">{job.queue || "None"}</DetailField>
      <DetailField label="Kueue admission">
        {job.admission ? <>
          <span>{job.admission.admitted ? "Admitted" : "Not admitted"}</span>
          {(job.admission.reason || job.admission.message) && <p className="text-muted-foreground">
            {[job.admission.reason, job.admission.message].filter(Boolean).join(" · ")}
          </p>}
        </> : "Unavailable"}
      </DetailField>
      {job.admission?.cluster_queue && <DetailField label="Cluster queue">{job.admission.cluster_queue}</DetailField>}
    </dl>
    <section className="space-y-2">
      <h3 className="text-sm font-semibold">Pods</h3>
      {job.pods?.length ? <ul className="divide-y rounded-md border">
        {job.pods.map((pod) => <li key={pod.name} className="space-y-1 px-3 py-2 text-sm wrap-anywhere">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-medium">{pod.name}</span><Status value={pod.phase} />
          </div>
          {(pod.replica || pod.reason || pod.exit_code != null) && <p className="text-muted-foreground">
            {[pod.replica && `Replica ${pod.replica}`, pod.reason, pod.exit_code != null && `Exit code ${pod.exit_code}`].filter(Boolean).join(" · ")}
          </p>}
        </li>)}
      </ul> : <p className="text-sm text-muted-foreground">No pods</p>}
    </section>
    <JobMetrics path={path} />
  </>}</WorkloadDetail>
}

function JobMetrics({ path }: DetailProps) {
  const query = useQuery<WorkloadMetrics>(`${path}/metrics`)
  const pods = query.data?.pods
  return <section aria-labelledby="job-metrics" className="space-y-2">
    <h3 id="job-metrics" className="text-sm font-semibold">Metrics</h3>
    <QueryState query={query} loadingText="Loading metrics…">
      {pods?.length ? <ul className="divide-y rounded-md border">
        {pods.map(({ pod, sample, status }) => <li key={pod} className="space-y-2 px-3 py-2 text-sm wrap-anywhere">
          <div className="flex flex-wrap items-center justify-between gap-x-2">
            <span className="font-medium">{pod}</span>
            {sample && <time className="text-xs text-muted-foreground" dateTime={sample.sampled_at}>{date(sample.sampled_at)}</time>}
          </div>
          {sample ? <dl className="grid grid-cols-3 gap-2">
            <DetailField label="CPU">{number(sample.cpu_millicores)} mCPU</DetailField>
            <DetailField label="Memory">{number(sample.memory_bytes / 2 ** 20)} MiB</DetailField>
            <DetailField label="GPU">
              {sample.gpu_utilization_percent == null ? "No sample" : <>
                <span>{number(sample.gpu_utilization_percent)}%</span>
                <Progress aria-hidden="true" className="mt-1" value={Math.min(100, Math.max(0, sample.gpu_utilization_percent))} />
              </>}
            </DetailField>
          </dl> : <p className="text-muted-foreground">
            {status === "disabled" ? "Metrics collection disabled" : "No sample available"}
          </p>}
        </li>)}
      </ul> : <p className="text-sm text-muted-foreground">No metric samples</p>}
    </QueryState>
  </section>
}

export function WorkflowDetail({ path }: DetailProps) {
  const query = useQuery<WorkflowInfo>(path)
  return <WorkloadDetail<WorkflowInfo> path={path} query={query}>{({ nodes }) => <section className="space-y-2">
    <h3 className="text-sm font-semibold">Nodes</h3>
    {nodes?.length ? <ul className="divide-y rounded-md border">
      {nodes.map((node) => <li key={node.id} className="space-y-1 px-3 py-2 text-sm wrap-anywhere">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="font-medium">{node.display_name || node.name}</span><Status value={node.phase} />
        </div>
        {node.message && <p className="text-muted-foreground">{node.message}</p>}
      </li>)}
    </ul> : <p className="text-sm text-muted-foreground">No nodes</p>}
  </section>}</WorkloadDetail>
}

function DetailField({ label, children }: { label: string; children: ReactNode }) {
  return <div className="min-w-0 space-y-1 text-sm">
    <dt className="text-muted-foreground">{label}</dt>
    <dd className="wrap-anywhere">{children || "—"}</dd>
  </div>
}

function WorkloadDetail<T extends Workload>({ path, query, children }: DetailProps & {
  query: ReturnType<typeof useQuery<T>>; children: (detail: T) => ReactNode
}) {
  return <QueryState query={query}>
    {query.data && <div className="space-y-5">
      <div className="flex flex-wrap items-center gap-3 text-sm">
        <Status value={query.data.status} />
        {query.data.created_at && <time dateTime={query.data.created_at}>{new Date(query.data.created_at).toLocaleString()}</time>}
      </div>
      {children(query.data)}
      <WorkloadLogs endpoint={`${path}/logs`} />
    </div>}
  </QueryState>
}
