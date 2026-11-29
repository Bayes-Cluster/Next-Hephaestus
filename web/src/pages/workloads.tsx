import { Fragment, lazy, Suspense, useState } from "react"
import { ChevronDown, ChevronRight, ExternalLink, FileText, GitBranch, Plus, SquareTerminal } from "lucide-react"
import { Choice, FormDialog, formText, GridTable, numeric, QueryState, Status, TextField } from "@/components/dashboard"
import { LogDialog } from "@/components/log-dialog"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { TableCell, TableRow } from "@/components/ui/table"
import { mutate, resource, useQuery } from "@/lib/api"
import { date } from "@/lib/format"
import type { AdmissionInfo, DevPodInfo, FlavorInfo, ImageInfo, JobInfo, WorkflowInfo, WorkflowNode } from "@/lib/types"
import type { PageProps } from "./overview"

const TerminalDialog = lazy(() => import("@/components/terminal-dialog"))
const finished = new Set(["succeeded", "completed", "failed", "cancelled", "canceled", "error"])

function Admission({ info }: { info?: AdmissionInfo }) {
  return <Status value={info && (info.admitted ? "Admitted" : "Waiting")} title={info && [info.reason, info.message].filter(Boolean).join(" · ")} />
}

function RemoveResource({ collection, name, action, onClose, refresh }: {
  collection: string; name: string; action: string; onClose: () => void; refresh: () => void
}) {
  return <FormDialog title={action} description={name} destructive submit={action} onClose={onClose} onSubmit={async () => {
    await mutate(resource(collection, name), "DELETE")
    refresh()
  }} />
}

export function Jobs({ revision, refresh }: PageProps) {
  const jobs = useQuery<JobInfo[] | null>("/api/v1/jobs", revision)
  const [logs, setLogs] = useState<string>()
  const [cancel, setCancel] = useState<string>()
  return <>
    <QueryState query={jobs}>
      <GridTable columns={["Name", "Kind", "Flavor", "Queue", "Status", "Admission", "Pods", "Created", "Actions"]} empty="No jobs">
        {jobs.data?.length ? jobs.data.map((job) => <TableRow key={job.name}>
          <TableCell className="font-medium">{job.name}</TableCell><TableCell>{job.kind}</TableCell>
          <TableCell>{job.flavor || "—"}</TableCell><TableCell>{job.queue || "—"}</TableCell>
          <TableCell><Status value={job.status} /></TableCell><TableCell><Admission info={job.admission} /></TableCell>
          <TableCell className={numeric}>{job.pods?.length ?? 0}</TableCell><TableCell>{date(job.created_at)}</TableCell>
          <TableCell><div className="flex justify-end gap-1.5">
            <Button size="sm" variant="outline" onClick={() => setLogs(job.name)}><FileText />Logs</Button>
            <Button size="sm" variant="ghost" disabled={finished.has(job.status.toLowerCase())} onClick={() => setCancel(job.name)}>Cancel</Button>
          </div></TableCell>
        </TableRow>) : null}
      </GridTable>
    </QueryState>
    {logs && <LogDialog name={logs} path={`${resource("jobs", logs)}/logs`} live onClose={() => setLogs(undefined)} />}
    {cancel && <RemoveResource collection="jobs" name={cancel} action="Cancel job" onClose={() => setCancel(undefined)} refresh={refresh} />}
  </>
}

function CreateDevPod({ onClose, refresh, revision }: PageProps & { onClose: () => void }) {
  const flavors = useQuery<FlavorInfo[] | null>("/api/v1/flavors", revision)
  const images = useQuery<ImageInfo[]>("/api/v1/images", revision)
  const options = (flavors.data ?? []).filter((flavor) => flavor.supported_kinds?.includes("devpod"))
  const imageOptions = images.data ?? []
  const [selected, setSelected] = useState("")
  const [selectedImage, setSelectedImage] = useState("")
  const [portsOverride, setPortsOverride] = useState<string>()
  const flavor = selected || options[0]?.name || ""
  const imageConfig = imageOptions.find((item) => item.name === selectedImage) ?? imageOptions[0]
  const image = imageConfig?.name ?? ""
  const portsValue = portsOverride ?? imageConfig?.default_ports?.join(", ") ?? ""

  return <FormDialog title="Create DevPod" description="Container settings" submit="Create DevPod" onClose={onClose} onSubmit={async (form) => {
    const name = formText(form, "name")
    if (!flavor || !image) throw new Error("Select a flavor and an image.")
    const rawPorts = formText(form, "ports")
    const ports = rawPorts ? [...new Set(rawPorts.split(/[\s,]+/).filter(Boolean).map((port) => /^\d+$/.test(port) ? Number(port) : NaN))] : []
    if (ports.some((port) => !Number.isInteger(port) || port < 1024 || port > 65535)) throw new Error("Enter ports between 1024 and 65535, separated by commas.")
    const idle = formText(form, "idle")
    await mutate("/api/v1/devpods", "POST", { ...(name && { name }), flavor, image, ...(ports.length && { ports }), ...(idle && { idle_timeout_minutes: Number(idle) }) })
    refresh()
  }}>
    <TextField label="Name (optional)" name="name" />
    <QueryState query={flavors}>{options.length > 0
      ? <Choice label="Flavor" options={options.map((item) => ({ value: item.name, label: item.name }))} value={flavor} onChange={setSelected} />
      : <p className="text-sm text-muted-foreground">No DevPod flavors</p>}</QueryState>
    <QueryState query={images}>{imageOptions.length > 0
      ? <Choice label="Container image" options={imageOptions.map((item) => ({ value: item.name, label: `${item.name} — ${item.image}` }))} value={image} onChange={(value) => {
        setSelectedImage(value)
        setPortsOverride(undefined)
      }} />
      : <p className="text-sm text-muted-foreground">No images configured</p>}</QueryState>
    <TextField label="Ports (optional)" name="ports" placeholder="8888, 6006" value={portsValue} onChange={(event) => setPortsOverride(event.target.value)} />
    <TextField label="Idle timeout in minutes (optional)" name="idle" type="number" min={1} step={1} />
  </FormDialog>
}

function Ports({ pod }: { pod: DevPodInfo }) {
  const ports = pod.ports ?? []
  if (!ports.length) return "—"
  return <div className="flex flex-wrap gap-1">
    {ports.map((port) => <Button key={port} size="xs" variant="outline" asChild>
      <a href={`/auth/app-redirect?${new URLSearchParams({ devpod: pod.name, port: String(port) })}`} target="_blank" rel="noopener noreferrer" className={numeric}>:{port}<ExternalLink /></a>
    </Button>)}
    <DropdownMenu>
      <DropdownMenuTrigger asChild><Button size="icon-xs" variant="ghost" aria-label="Direct proxy links" title="Direct proxy links"><ChevronDown /></Button></DropdownMenuTrigger>
      <DropdownMenuContent align="start">{ports.map((port) => <DropdownMenuItem key={port} asChild>
        <a href={`${resource("devpods", pod.name)}/proxy/${port}/`} target="_blank" rel="noopener noreferrer">Direct proxy :{port}<ExternalLink /></a>
      </DropdownMenuItem>)}</DropdownMenuContent>
    </DropdownMenu>
  </div>
}

export function DevPods(props: PageProps) {
  const devpods = useQuery<DevPodInfo[] | null>("/api/v1/devpods", props.revision)
  const [create, setCreate] = useState(false)
  const [terminal, setTerminal] = useState<string>()
  const [remove, setRemove] = useState<string>()
  const stoppedStatus = { idle: "Idle stopped", manual: "Manually stopped", billing_hold: "Billing hold" }
  return <>
    <div className="flex justify-end"><Button size="sm" onClick={() => setCreate(true)}><Plus />Create DevPod</Button></div>
    <QueryState query={devpods}>
      <GridTable columns={["Name", "Flavor / Image", "Queue", "Status", "Admission", "Ports", "Last active", "Idle (min)", "Actions"]} empty="No DevPods">
        {devpods.data?.length ? devpods.data.map((pod) => <TableRow key={pod.name}>
          <TableCell className="font-medium">{pod.name}</TableCell><TableCell><div>{pod.flavor}</div><div title={pod.image} className="max-w-52 truncate text-xs text-muted-foreground">{pod.image}</div></TableCell>
          <TableCell>{pod.queue || "—"}</TableCell><TableCell><Status value={pod.stop_reason ? stoppedStatus[pod.stop_reason] : pod.status} /></TableCell><TableCell><Admission info={pod.admission} /></TableCell>
          <TableCell><Ports pod={pod} /></TableCell><TableCell>{date(pod.last_active_at)}</TableCell><TableCell className={numeric}>{pod.idle_timeout_minutes}</TableCell>
          <TableCell><div className="flex justify-end gap-1.5">
            <Button size="sm" variant="outline" disabled={pod.status.toLowerCase() !== "running"} onClick={() => setTerminal(pod.name)}><SquareTerminal />Terminal</Button>
            <Button size="sm" variant="ghost" onClick={() => setRemove(pod.name)}>Delete</Button>
          </div></TableCell>
        </TableRow>) : null}
      </GridTable>
    </QueryState>
    {create && <CreateDevPod {...props} onClose={() => setCreate(false)} />}
    {terminal && <Suspense fallback={<p role="status" className="text-sm text-muted-foreground">Loading terminal…</p>}><TerminalDialog name={terminal} onClose={() => setTerminal(undefined)} /></Suspense>}
    {remove && <RemoveResource collection="devpods" name={remove} action="Delete DevPod" onClose={() => setRemove(undefined)} refresh={props.refresh} />}
  </>
}

export function Workflows({ revision, refresh }: PageProps) {
  const workflows = useQuery<WorkflowInfo[] | null>("/api/v1/workflows", revision)
  const [expanded, setExpanded] = useState<string>()
  const [logs, setLogs] = useState<{ workflow: string; node: WorkflowNode }>()
  const [remove, setRemove] = useState<string>()
  return <>
    <QueryState query={workflows}>
      <GridTable columns={["Name", "Status", "Nodes", "Created", "Finished", "Actions"]} empty="No workflows">
        {workflows.data?.length ? workflows.data.map((workflow) => <Fragment key={workflow.name}>
          <TableRow>
            <TableCell><Button variant="ghost" size="sm" className="-ml-2" aria-expanded={expanded === workflow.name}
              onClick={() => setExpanded(expanded === workflow.name ? undefined : workflow.name)}>
              {expanded === workflow.name ? <ChevronDown /> : <ChevronRight />}{workflow.name}</Button></TableCell>
            <TableCell><Status value={workflow.status} /></TableCell><TableCell className={numeric}>{workflow.nodes?.length ?? 0}</TableCell>
            <TableCell>{date(workflow.created_at)}</TableCell><TableCell>{date(workflow.finished_at)}</TableCell>
            <TableCell className="text-right"><Button size="sm" variant="ghost" onClick={() => setRemove(workflow.name)}>Delete</Button></TableCell>
          </TableRow>
          {expanded === workflow.name && <TableRow><TableCell colSpan={6} className="bg-muted/35 px-4 py-3">
            <div className="flex items-center gap-2 text-xs font-semibold"><GitBranch className="size-4" />DAG nodes</div>
            {workflow.nodes?.length ? <ol className="mt-2 grid gap-1 border-l pl-3">
              {workflow.nodes.map((node) => <li key={node.id} className="flex min-h-8 flex-wrap items-center gap-x-3 gap-y-1 text-sm">
                <span className="font-mono">{node.display_name || node.name}</span><span className="text-xs text-muted-foreground">{node.type}</span><Status value={node.phase} />
                {node.message && <span className="max-w-lg whitespace-normal text-xs text-muted-foreground">{node.message}</span>}
                {node.pod_name && <Button variant="outline" size="xs" onClick={() => setLogs({ workflow: workflow.name, node })}><FileText />Logs</Button>}
              </li>)}
            </ol> : <p className="pt-2 text-sm text-muted-foreground">No nodes</p>}
          </TableCell></TableRow>}
        </Fragment>) : null}
      </GridTable>
    </QueryState>
    {logs && <LogDialog name={logs.node.display_name || logs.node.name}
      path={`${resource("workflows", logs.workflow)}/logs?node=${encodeURIComponent(logs.node.id)}`} onClose={() => setLogs(undefined)} />}
    {remove && <RemoveResource collection="workflows" name={remove} action="Delete workflow" onClose={() => setRemove(undefined)} refresh={refresh} />}
  </>
}
