import { useState, type ReactNode } from "react"
import { FileText } from "lucide-react"
import { QueryState, Status } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { request, useQuery } from "@/lib/api"
import type { DevPodInfo, JobInfo, WorkflowInfo } from "@/lib/types"

type DetailProps = { path: string }
type Workload = Pick<JobInfo, "status" | "created_at">

export function DevPodDetail({ path }: DetailProps) {
  return <WorkloadDetail<DevPodInfo> path={path}>{(pod) => {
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

export function JobDetail({ path }: DetailProps) {
  return <WorkloadDetail<JobInfo> path={path}>{({ queue, pods, admission }) => <>
    <dl className="grid gap-3 sm:grid-cols-2">
      <DetailField label="Queue">{queue}</DetailField>
      {admission && <>
        <DetailField label="Admission">
          <span>{admission.admitted ? "Admitted" : "Not admitted"}</span>
          {(admission.reason || admission.message) && <p className="text-muted-foreground">{[admission.reason, admission.message].filter(Boolean).join(" · ")}</p>}
        </DetailField>
        {admission.cluster_queue && <DetailField label="Cluster queue">{admission.cluster_queue}</DetailField>}
      </>}
    </dl>
    <section className="space-y-2">
      <h3 className="text-sm font-semibold">Pods</h3>
      {pods?.length ? <ul className="divide-y rounded-md border">
        {pods.map((pod) => <li key={pod.name} className="space-y-1 px-3 py-2 text-sm wrap-anywhere">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-medium">{pod.name}</span><Status value={pod.phase} />
          </div>
          {(pod.replica || pod.reason || pod.exit_code != null) && <p className="text-muted-foreground">
            {[pod.replica, pod.reason, pod.exit_code != null && `Exit code ${pod.exit_code}`].filter(Boolean).join(" · ")}
          </p>}
        </li>)}
      </ul> : <p className="text-sm text-muted-foreground">No pods</p>}
    </section>
  </>}</WorkloadDetail>
}

export function WorkflowDetail({ path }: DetailProps) {
  return <WorkloadDetail<WorkflowInfo> path={path}>{({ nodes }) => <section className="space-y-2">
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

function WorkloadDetail<T extends Workload>({ path, children }: DetailProps & { children: (detail: T) => ReactNode }) {
  const query = useQuery<T>(path)
  return <QueryState query={query}>
    {query.data && <div className="space-y-5">
      <div className="flex flex-wrap items-center gap-3 text-sm">
        <Status value={query.data.status} />
        {query.data.created_at && <time dateTime={query.data.created_at}>{new Date(query.data.created_at).toLocaleString()}</time>}
      </div>
      {children(query.data)}
      <WorkloadLogs path={path} />
    </div>}
  </QueryState>
}

const tailLines = 100
const logLimitKiB = 256
const logLimitBytes = logLimitKiB * 1024

function WorkloadLogs({ path }: DetailProps) {
  const [showLogs, setShowLogs] = useState(false)
  return <section className="space-y-2">
    <Button size="sm" variant="outline" aria-expanded={showLogs} onClick={() => setShowLogs((show) => !show)}>
      <FileText />{showLogs ? "Hide logs" : "Load logs"}
    </Button>
    {showLogs && <LogTail path={path} />}
  </section>
}

function LogTail({ path }: DetailProps) {
  const query = useQuery(`${path}/logs?tail_lines=${tailLines}`, readLogTail)
  return <QueryState query={query}>
    {query.data?.truncated && <p role="status" className="text-sm text-muted-foreground">Log output truncated at {logLimitKiB} KiB.</p>}
    <pre aria-label="Log tail" tabIndex={0} className="max-h-80 overflow-auto rounded-md border bg-muted p-3 text-xs">
      {query.data?.text || "No log output"}
    </pre>
  </QueryState>
}

async function readLogTail(url: string, signal: AbortSignal) {
  const reader = (await request(url, { signal })).body?.getReader()
  if (!reader) return { text: "", truncated: false }

  const decoder = new TextDecoder()
  let text = ""
  let remaining = logLimitBytes
  try {
    while (true) {
      const { done, value } = await reader.read()
      if (done) return { text: text + decoder.decode(), truncated: false }
      if (value.byteLength > remaining) {
        text += decoder.decode(value.subarray(0, remaining), { stream: true })
        void reader.cancel().catch(() => {})
        return { text, truncated: true }
      }
      text += decoder.decode(value, { stream: true })
      remaining -= value.byteLength
    }
  } finally {
    reader.releaseLock()
  }
}
