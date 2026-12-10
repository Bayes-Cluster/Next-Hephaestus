import { useMutation, useQueryClient } from "@tanstack/react-query"
import { Copy, Ellipsis, FileText, Save, Square, Trash2 } from "lucide-react"
import { Suspense, lazy, useEffect, useRef, useState, type ReactNode } from "react"
import { ConfirmDialog, copyWithToast, DetailField, Field, FormDialog, formText, QueryState, Status, TextField } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Progress } from "@/components/ui/progress"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { WorkloadLogs } from "@/components/workload-logs"
import { FileBrowser } from "@/components/file-browser"
import { get, invalidateWorkloadCounts, mutate, resource, useQuery, withGroup } from "@/lib/api"
import { groupLabel } from "@/lib/groups"
import { convergencePollMs, jobMetricsRefreshInterval, workloadPollMs } from "@/lib/intervals"
import { isImportTransferring, isLiveStatus, isWorkflowTerminal } from "@/lib/status"
import { date, formatCPU, formatMemory, number } from "@/lib/format"
import { workloadTypes, type GroupMembership, type JobInfo, type JobRecord, type WorkflowInfo, type WorkloadMetrics } from "@/lib/types"
import { JobAction, type JobRemoval } from "./job-action"
import { CreateJob } from "./workload-create"

// The metrics charts are the only recharts consumer on the page: loading them on the tab
// keeps the library out of the entry bundle.
const JobMetrics = lazy(() => import("./job-metrics").then(({ JobMetrics }) => ({ default: JobMetrics })))

type DetailProps = { path: string }
type Workload = Pick<JobInfo, "status" | "created_at">

type JobDetailProps = DetailProps & {
  onJobRemoved: JobRemoval; expectedUID?: string; group?: string
  /** True until the group the dashboard acts under is known. */
  pending?: boolean
  /** The viewer's memberships name the groups a legacy ID may be spelled by. */
  memberships?: GroupMembership[]
  onCreated: (job: JobInfo) => void
}

const activeJob = (status: string) => isLiveStatus(status)
// The live history discovery for one UID and group gets one budget of ten reads per session. The
// counts live in this module-level map, keyed by the UID and the group the request uses, so cache
// garbage collection cannot restore a spent budget. A live read that finds a terminal record ends
// the discovery and drops the count, gone reads neither spend nor reset it, and logout clears the
// map with the query cache.
const discoveryBudgets = new Map<string, number>()
const discoveryAttempts = 10
// A refusal rejects with this message: the fetch settles without data and without a request, and
// the page treats the error as "no record yet".
const refusedRead = "history discovery budget spent"
// The keys whose last read was a refusal. The gone transition consumes the mark: it cancels the
// refused fetch and starts the gone read explicitly instead of joining the refusal in flight.
const refusedReads = new Set<string>()

export function clearDiscoveryBudgets() {
  discoveryBudgets.clear()
}

export function JobDetail({ path, onJobRemoved, expectedUID, group, pending, memberships, onCreated }: JobDetailProps) {
  const suffix = expectedUID ? `?${new URLSearchParams({ uid: expectedUID })}` : ""
  const client = useQueryClient()
  const [metricsOpen, setMetricsOpen] = useState(false)
  const live = useQuery<JobInfo>(path + suffix, get, {
    refetchInterval: ({ state }) => metricsOpen && state.data && activeJob(state.data.status) &&
      (state.error == null || !("status" in state.error) || ![404, 409].includes(Number(state.error.status)))
      ? jobMetricsRefreshInterval : false,
  })
  // The pinned instance is read from history once it left the cluster or another job took its name.
  const gone = Boolean(expectedUID) && (live.status === 404 || live.status === 409)
  // A live terminal job reads its record too, so its run directory can be saved before cleanup.
  const liveJob = live.data
  const finished = liveJob != null && !activeJob(liveJob.status) && Boolean(liveJob.uid)
  // History is kept per group, so the read waits for the group the dashboard acts under; a live
  // read is keyed by the job's own group. The record can lag the terminal transition, so the live
  // discovery retries briefly. One discovery per UID and group shares the budget above: the read
  // counts itself, so every path into the query counts too, and once the budget is spent it ends
  // further reads right here instead of issuing a request. A spent budget or a found terminal
  // record also disables the query, so mounts and re-enables have nothing to fetch.
  const discoveryKey = JSON.stringify([gone ? expectedUID : liveJob?.uid,
    gone ? group : liveJob ? liveJob.group || group : group])
  const recordKey = withGroup(`/api/v1/job-history/${encodeURIComponent((gone ? expectedUID : liveJob?.uid) ?? "")}`,
    gone ? group : liveJob ? liveJob.group || group : group)
  const attempts = discoveryBudgets.get(discoveryKey) ?? 0
  const found = client.getQueryData<JobRecord>(["api", recordKey])?.terminal
  const record = useQuery<JobRecord>(recordKey, (path, signal) => {
    if (gone) {
      refusedReads.delete(discoveryKey)
      return get<JobRecord>(path, signal)
    }
    if ((discoveryBudgets.get(discoveryKey) ?? 0) >= discoveryAttempts) {
      // A refusal settles without data and without a request; the gone transition cancels and
      // replaces it, so the gone read is never joined onto it.
      refusedReads.add(discoveryKey)
      return Promise.reject(new Error(refusedRead))
    }
    refusedReads.delete(discoveryKey)
    discoveryBudgets.set(discoveryKey, (discoveryBudgets.get(discoveryKey) ?? 0) + 1)
    return get<JobRecord>(path, signal).then((record) => {
      if (record.terminal) discoveryBudgets.delete(discoveryKey)
      return record
    })
  }, { enabled: !pending && (gone || finished && attempts < discoveryAttempts && !found &&
        (!expectedUID || liveJob?.uid === expectedUID)),
      refetchInterval: (query) => !gone && finished && !query.state.data?.terminal &&
        (discoveryBudgets.get(discoveryKey) ?? 0) < discoveryAttempts ? workloadPollMs : false })
  // A spent budget can leave a refused fetch in flight on this key when the live object is
  // cleaned up. Re-enabling onto it would join the refusal, so the gone transition cancels it and
  // starts the gone read explicitly, the way job-metrics re-reads its scalars on the same
  // transition. A real gone read clears the mark itself, so this runs at most once per refusal.
  useEffect(() => {
    if (!gone || !refusedReads.has(discoveryKey)) return
    refusedReads.delete(discoveryKey)
    const match = { queryKey: ["api", recordKey], exact: true } as const
    void client.cancelQueries(match).then(() => client.refetchQueries(match))
  }, [client, discoveryKey, gone, recordKey])
  if (gone) {
    // A refusal's sentinel means "no record yet": the drawer loads until the gone read replaces
    // it, and neither the sentinel's message nor a stand-in record ever renders.
    const refused = record.error === refusedRead
    const data = !refused && record.data ? { ...record.data, created_at: record.data.createdAt } : undefined
    return <WorkloadDetail<JobRecord & Workload> path={path}
      query={{ ...record, data, error: refused ? undefined : record.error, loading: refused ? true : record.loading }}
      showLogs={false}>{(archived) =>
      <JobTabs key={archived.uid} job={archived} group={archived.group || group}
        actions={archived.clone_config && <CreateJob group={group}
          initial={{ ...archived.clone_config, flavor: archived.flavor }} onCreated={onCreated} />}>
      {!archived.clone_config && <p className="text-sm text-muted-foreground">Clone unavailable: no saved configuration</p>}
      <dl className="grid gap-3 sm:grid-cols-2">
        <DetailField label="Type">{workloadTypes[archived.kind] ?? archived.kind}</DetailField>
        <DetailField label="Flavor">{archived.flavor}</DetailField>
        <DetailField label="Group">{groupLabel(memberships ?? [], archived.group)}</DetailField>
        <DetailField label="Exit code">{archived.exitCode == null ? undefined : String(archived.exitCode)}</DetailField>
        <DetailField label="Started">{date(archived.startedAt)}</DetailField>
        <DetailField label="Finished">{date(archived.finishedAt)}</DetailField>
        <DetailField label="Reason">{archived.reason}</DetailField>
        <DetailField label="Run directory">{archived.runDirectory && `/workspace/${archived.runDirectory}`}</DetailField>
      </dl>
      {archived.terminal && archived.runDirectory &&
        <SaveJobArtifact key={JSON.stringify([archived.uid, archived.group])} job={archived} memberships={memberships} />}
      {archived.runDirectory && <FileBrowser endpoint={`${resource("job-history", archived.uid)}/files`}
        group={archived.group || group} label="Browse output" title="Job output" />}
      <WorkloadLogs endpoint={`${path}/logs?${new URLSearchParams({ uid: archived.uid, ...(archived.group && { group: archived.group }) })}`}
        missing="No archived logs" />
    </JobTabs>}</WorkloadDetail>
  }
  return <WorkloadDetail<JobInfo> path={path} query={live} showLogs={false}>{(job) => expectedUID && job.uid !== expectedUID
    ? <p role="alert">Job instance changed</p> : <JobTabs key={job.uid} job={job} group={pending ? undefined : job.group || group}
      live={activeJob(job.status)} onMetricsOpen={setMetricsOpen} actions={<>
        {job.clone_config && <CreateJob group={group}
          initial={{ ...job.clone_config, flavor: job.flavor }} onCreated={onCreated} />}
        <JobAction path={path} job={job} disabled={live.refreshing || Boolean(live.error)} onJobRemoved={onJobRemoved} />
      </>}>
    <dl className="grid gap-3 sm:grid-cols-2">
      <DetailField label="Type">{workloadTypes[job.kind] ?? job.kind}</DetailField>
      <DetailField label="Flavor">{job.flavor}</DetailField>
      <DetailField label="Group">{groupLabel(memberships ?? [], job.group || group || "")}</DetailField>
      <DetailField label="Queue">{job.queue || "None"}</DetailField>
      <DetailField label="Started">{date(job.started_at)}</DetailField>
      <DetailField label="Finished">{date(job.finished_at)}</DetailField>
      {job.exit_code != null && <DetailField label="Exit code">{String(job.exit_code)}</DetailField>}
      <DetailField label="Reason">{job.reason}</DetailField>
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
      <h3 className="text-heading font-semibold">Pods</h3>
      {job.pods?.length ? <ul className="divide-y rounded-md border">
        {job.pods.map((pod) => <li key={pod.uid || pod.name} className="space-y-1 px-3 py-2 text-sm wrap-anywhere">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-medium">{pod.name}</span><Status value={pod.phase} />
          </div>
          {pod.log_path && <CopyLogPath path={pod.log_path} pod={pod.name} />}
          {(pod.replica || pod.reason || pod.exit_code != null) && <p className="text-muted-foreground">
            {[pod.replica && `Replica ${pod.replica}`, pod.reason, pod.exit_code != null && `Exit code ${pod.exit_code}`].filter(Boolean).join(" · ")}
          </p>}
        </li>)}
      </ul> : <p className="text-sm text-muted-foreground">No pods</p>}
    </section>
    <PodMetrics path={`${path}/metrics${suffix}`} />
    {!pending && finished && record.data?.terminal && record.data.runDirectory &&
      <SaveJobArtifact key={JSON.stringify(["save", record.data.uid, record.data.group])} job={record.data} memberships={memberships} />}
    {job.uid && !pending && <FileBrowser key={JSON.stringify([job.uid, job.group || group])}
      endpoint={`${resource("job-history", job.uid)}/files`} group={job.group || group}
      label="Browse output" title="Job output" />}
    <WorkloadLogs pods={job.pods} endpoint={job.group && job.uid
      ? `${path}/logs?${new URLSearchParams({ uid: job.uid, group: job.group })}`
      : `${path}/logs${suffix}`} missing="No archived logs" />
  </JobTabs>}</WorkloadDetail>
}

function JobTabs({ job, group, children, actions, live = false, onMetricsOpen }: {
  job: Pick<JobRecord, "uid" | "name" | "kind">; group?: string; children: ReactNode
  actions: ReactNode; live?: boolean; onMetricsOpen?: (open: boolean) => void
}) {
  const [tab, setTab] = useState("overview")
  return <Tabs value={tab} onValueChange={(value) => {
    setTab(value)
    onMetricsOpen?.(value === "metrics")
  }}>
    <div className="flex items-center justify-between gap-2">
      <TabsList aria-label="Job details" variant="line">
        <TabsTrigger value="overview">Overview</TabsTrigger>
        <TabsTrigger value="metrics" disabled={!job.uid || !group}>Metrics</TabsTrigger>
      </TabsList>
      {tab === "overview" && actions && <div className="flex shrink-0 items-center gap-2">{actions}</div>}
    </div>
    <TabsContent value="overview" className="space-y-5">{children}</TabsContent>
    <TabsContent value="metrics" className="min-w-0 space-y-5">
      {job.uid && group && <Suspense fallback={<div role="status" className="h-56 animate-pulse rounded-md bg-muted" aria-label="Loading metrics" />}>
        <JobMetrics key={JSON.stringify([group, job.uid])} job={job} group={group} live={live} />
      </Suspense>}
    </TabsContent>
  </Tabs>
}

type SavedVersion = {
  id: string; artifact_id: string; name: string; owner: string; version: number
  import?: { status: string; error?: string }
}

function SaveJobArtifact({ job, memberships }: { job: JobRecord; memberships?: GroupMembership[] }) {
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [saved, setSaved] = useState<SavedVersion>()
  const requestKeys = useRef(new Map<string, string>())
  const artifactPath = (id: string) => withGroup(resource("artifacts", id), job.group)
  const detail = useQuery<{ versions: SavedVersion[] }>(artifactPath(saved?.artifact_id ?? ""), get, {
    enabled: Boolean(saved),
    refetchInterval: (query) => {
      const status = query.state.data?.versions?.find((version) => version.id === saved?.id)?.import?.status ?? saved?.import?.status
      return isImportTransferring(status ?? "") ? workloadPollMs : false
    },
  })
  const version = detail.data?.versions?.find((version) => version.id === saved?.id) ?? saved

  return <div className="space-y-2">
    <Button size="sm" variant="outline" onClick={() => setOpen(true)}><Save />Save as artifact</Button>
    {version && <p role="status" className="text-sm wrap-anywhere">
      {version.owner}/{version.name} v{version.version} · {version.import?.status}
    </p>}
    {version?.import?.error && <p role="alert" className="text-sm text-destructive">{version.import.error}</p>}
    {detail.error && <p role="alert" className="text-sm text-destructive">{detail.error}</p>}
    {open && <FormDialog title="Save as artifact" submit="Save" onClose={() => setOpen(false)} onSubmit={async (form) => {
      const owner = formText(form, "owner")
      const body = { name: formText(form, "name"), type: formText(form, "type"), group_id: owner === "personal" ? "" : job.group }
      const signature = JSON.stringify(body)
      const key = requestKeys.current.get(signature) ?? crypto.randomUUID()
      requestKeys.current.set(signature, key)
      const response = await mutate(withGroup(`${resource("job-history", job.uid)}/artifact`, job.group),
        "POST", { ...body, idempotency_key: key })
      const result: { version: SavedVersion } = await response.json()
      requestKeys.current.delete(signature)
      setSaved(result.version)
      // Every group-qualified detail of the saved artifact is marked stale, not just the one
      // under the Job's group: a caller may have warmed another group's variant, and a save
      // inside the freshness window would otherwise leave it showing the old versions.
      void client.invalidateQueries({ predicate: ({ queryKey: [scope, url] }) =>
        scope === "api" && typeof url === "string" &&
        url.split("?", 1)[0] === `/api/v1/artifacts/${result.version.artifact_id}` })
      // The catalog lists read the registry too: a save inside the freshness window would
      // otherwise stay missing from them until something else marked them stale.
      void client.invalidateQueries({ predicate: ({ queryKey: [scope, url] }) =>
        scope === "api" && typeof url === "string" && url.split("?", 1)[0] === "/api/v1/artifacts" })
    }}>
      <TextField label="Artifact name" name="name" required maxLength={63} pattern="[a-z0-9]([a-z0-9\\-]*[a-z0-9])?" />
      <Field label="Type">{(id) => <Select name="type" defaultValue="dataset">
        <SelectTrigger id={id} className="w-full"><SelectValue /></SelectTrigger>
        <SelectContent><SelectItem value="dataset">Dataset</SelectItem><SelectItem value="model">Model</SelectItem></SelectContent>
      </Select>}</Field>
      <Field label="Owner">{(id) => <Select name="owner" defaultValue="personal">
        <SelectTrigger id={id} className="w-full"><SelectValue /></SelectTrigger>
        <SelectContent><SelectItem value="personal">Personal</SelectItem><SelectItem value="group">{groupLabel(memberships ?? [], job.group)}</SelectItem></SelectContent>
      </Select>}</Field>
    </FormDialog>}
  </div>
}

function CopyLogPath({ path, pod }: { path: string; pod: string }) {
  const [failed, setFailed] = useState(false)
  return <div className="flex flex-wrap items-center gap-2">
    <Button size="sm" variant="outline" aria-label={`Copy log path for ${pod}`} title={path}
      onClick={(event) => void copyWithToast(path, "Path copied", event.currentTarget.parentElement ?? undefined).then((copied) => setFailed(!copied))}>
      <Copy />Copy log path
    </Button>
    {failed && <span role="status">Clipboard access failed.</span>}
  </div>
}

type WorkflowAction = "Terminate" | "Delete"

export function WorkflowDetail({ path, onDeleted }: DetailProps & { onDeleted: () => void }) {
  // Terminate converges to a terminal phase on its own; the drawer polls until it does, and
  // otherwise leaves the refreshes to the event stream.
  const [converging, setConverging] = useState(false)
  const query = useQuery<WorkflowInfo | null>(path, get, {
    refetchInterval: ({ state }) => converging && state.data && !isWorkflowTerminal(state.data.status) ? convergencePollMs : false,
  })
  const client = useQueryClient()
  const [action, setAction] = useState<WorkflowAction>()
  const [nodeId, setNodeId] = useState<string>()
  const trigger = useRef<HTMLButtonElement>(null)
  const status = query.data?.status
  useEffect(() => {
    if (converging && status != null && isWorkflowTerminal(status)) setConverging(false)
  }, [converging, status])
  const operation = useMutation({
    mutationFn: ({ action }: { action: WorkflowAction; name: string }) =>
      action === "Terminate" ? mutate(`${path}/terminate`, "POST") : mutate(path, "DELETE"),
    onSuccess: async (_, { action, name }) => {
      const detail = { queryKey: ["api", path], exact: true }
      const list = { queryKey: ["api", "/api/v1/workflows"], exact: true }
      invalidateWorkloadCounts(client)
      if (action === "Terminate") {
        setConverging(true)
        await Promise.all([client.invalidateQueries(list), client.invalidateQueries(detail)])
      } else {
        await Promise.all([client.cancelQueries(list), client.cancelQueries(detail)])
        client.setQueryData<WorkflowInfo[] | null>(list.queryKey, (workflows) =>
          workflows?.filter((workflow) => workflow.name !== name) ?? workflows,
        )
        // The detail is dropped, not cached as absent: a workflow reusing the name must be read
        // again however fresh the cache is. The drawer is still mounted until it closes.
        client.removeQueries(detail)
        client.removeQueries({ predicate: ({ queryKey: [scope, url] }) =>
          scope === "api" && typeof url === "string" && url.split("?", 1)[0] === `${path}/logs`,
        })
        void client.invalidateQueries(list)
      }
    },
  })

  return <WorkloadDetail<WorkflowInfo> path={path} query={query} showLogs={false}>{({ name, status, nodes }) => {
    const selectedNode = nodes?.find((node) => node.id === nodeId && node.pod_name)
    const endpoint = `${path}/logs${selectedNode ? `?${new URLSearchParams({ node: selectedNode.id })}` : ""}`

    return <>
      <DropdownMenu modal={false}>
        <DropdownMenuTrigger asChild><Button ref={trigger} size="icon-sm" variant="outline" aria-label="Workflow actions"><Ellipsis /></Button></DropdownMenuTrigger>
        <DropdownMenuContent align="start">
          <DropdownMenuItem variant="destructive" disabled={isWorkflowTerminal(status)}
            onSelect={() => setAction("Terminate")}><Square />Terminate</DropdownMenuItem>
          <DropdownMenuItem variant="destructive" onSelect={() => setAction("Delete")}><Trash2 />Delete</DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <section className="space-y-2">
        <h3 className="text-heading font-semibold">Nodes</h3>
        {nodes?.length ? <ul className="divide-y rounded-md border">
          {nodes.map((node) => <li key={node.id} className="space-y-1 px-3 py-2 text-sm wrap-anywhere">
            <div className="flex flex-wrap items-center justify-between gap-2">
              {node.pod_name ? <Button size="sm" variant={nodeId === node.id ? "secondary" : "ghost"}
                className="h-auto min-w-0 justify-start py-1 text-left whitespace-normal wrap-anywhere"
                aria-pressed={nodeId === node.id} onClick={() => setNodeId(nodeId === node.id ? undefined : node.id)}>
                <FileText />{node.display_name || node.name}
              </Button> : <span className="font-medium">{node.display_name || node.name}</span>}
              <Status value={node.phase} />
            </div>
            {!node.pod_name && <p className="text-muted-foreground">No pod logs</p>}
            {node.message && <p className="text-muted-foreground">{node.message}</p>}
          </li>)}
        </ul> : <p className="text-sm text-muted-foreground">No nodes</p>}
      </section>
      <WorkloadLogs key={endpoint} endpoint={endpoint} defaultOpen={Boolean(selectedNode)} />
      {action && <ConfirmDialog title={`${action} ${name}?`} submit={action}
        onClose={() => setAction(undefined)}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          trigger.current?.focus()
        }}
        onConfirm={async () => {
          await operation.mutateAsync({ action, name }, { onSuccess: action === "Delete" ? onDeleted : undefined })
        }} />}
    </>
  }}</WorkloadDetail>
}

function PodMetrics({ path }: DetailProps) {
  const query = useQuery<WorkloadMetrics>(path)
  const pods = query.data?.pods
  return <section aria-labelledby="job-metrics" className="space-y-2">
    <h3 id="job-metrics" className="text-heading font-semibold">Pod resource usage</h3>
    <QueryState query={query} loadingText="Loading metrics…">
      {pods?.length ? <ul className="divide-y rounded-md border">
        {pods.map(({ pod, sample, status }) => <li key={pod} className="space-y-2 px-3 py-2 text-sm wrap-anywhere">
          <div className="flex flex-wrap items-center justify-between gap-x-2">
            <span className="font-medium">{pod}</span>
            {sample && <time className="text-xs text-muted-foreground" dateTime={sample.sampled_at}>{date(sample.sampled_at)}</time>}
          </div>
          {sample ? <dl className="grid grid-cols-3 gap-2">
            <DetailField label="CPU">{formatCPU(sample.cpu_millicores)}</DetailField>
            <DetailField label="Memory">{formatMemory(sample.memory_bytes)}</DetailField>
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


export function WorkloadDetail<T extends Workload>({ path, query, children, showLogs = true, statusDetail }: DetailProps & {
  query: ReturnType<typeof useQuery<T | null>>; children: (detail: T) => ReactNode; showLogs?: boolean
  statusDetail?: ReactNode
}) {
  return <QueryState query={{ ...query, data: query.data ?? undefined }}>
    {query.data && <div className="space-y-5">
      <div className="flex flex-wrap items-center gap-3 text-sm">
        <Status value={query.data.status} />
        {statusDetail}
        {query.data.created_at && <time dateTime={query.data.created_at}>{date(query.data.created_at)}</time>}
      </div>
      {children(query.data)}
      {showLogs && <WorkloadLogs endpoint={`${path}/logs`} />}
    </div>}
  </QueryState>
}
