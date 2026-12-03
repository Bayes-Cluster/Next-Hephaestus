import { useState } from "react"
import { Link, Navigate, useParams } from "react-router"
import { FileText } from "lucide-react"
import { GridTable, QueryState, Section, Status } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { TableCell, TableRow } from "@/components/ui/table"
import { request, resource, useQuery } from "@/lib/api"

const collections = [
  { kind: "jobs", label: "Jobs" },
  { kind: "devpods", label: "DevPods" },
  { kind: "workflows", label: "Workflows" },
] as const

type Workload = {
  name: string
  status: string
  created_at?: string
}

const tailLines = 100
const logLimitKiB = 256
const logLimitBytes = logLimitKiB * 1024

export function Workloads() {
  const { kind, name } = useParams()
  const collection = collections.find((item) => item.kind === kind)
  // Workload names are Kubernetes resource names.
  if (kind && (!collection || !name || !/^[a-z0-9][a-z0-9.-]*$/.test(name))) return <Navigate replace to="/workloads" />
  return <>
    {collection && name && <WorkloadDetail key={`${kind}/${name}`} path={resource(collection.kind, name)} name={name} />}
    {collections.map((item) => <WorkloadList key={item.kind} {...item} />)}
  </>
}

function WorkloadList({ kind, label }: (typeof collections)[number]) {
  const query = useQuery<Workload[] | null>(`/api/v1/${kind}`)
  return <Section title={label}>
    <QueryState query={query}>
      <GridTable columns={["Name", "Status"]} empty={`No ${label.toLowerCase()}`}>
        {query.data?.length ? query.data.map((item) => <TableRow key={item.name}>
          <TableCell><Link className="font-medium underline underline-offset-4" to={`/workloads/${kind}/${encodeURIComponent(item.name)}`}>{item.name}</Link></TableCell>
          <TableCell><Status value={item.status} /></TableCell>
        </TableRow>) : undefined}
      </GridTable>
    </QueryState>
  </Section>
}

function WorkloadDetail({ path, name }: { path: string; name: string }) {
  const query = useQuery<Workload>(path)
  const [showLogs, setShowLogs] = useState(false)
  return <Section title={name} actions={<Link className="text-sm underline underline-offset-4" to="/workloads">Close details</Link>}>
    <QueryState query={query}>
      {query.data && <>
        <div className="flex flex-wrap items-center gap-3 text-sm">
          <Status value={query.data.status} />
          {query.data.created_at && <time dateTime={query.data.created_at}>{new Date(query.data.created_at).toLocaleString()}</time>}
          <Button size="sm" variant="outline" onClick={() => setShowLogs(!showLogs)}>
            <FileText />{showLogs ? "Hide logs" : "Load logs"}
          </Button>
        </div>
        {showLogs && <LogTail path={path} />}
      </>}
    </QueryState>
  </Section>
}

function LogTail({ path }: { path: string }) {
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
