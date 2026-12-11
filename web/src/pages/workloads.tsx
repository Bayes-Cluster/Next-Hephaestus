import { useEffect, useRef, useState } from "react"
import { createPortal } from "react-dom"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { Link, Navigate, useLocation, useNavigate, useParams, useSearchParams } from "react-router"
import { DetailSheet, QueryState, Status, numeric } from "@/components/dashboard"
import { DataTable } from "@/components/data-table"
import { Button } from "@/components/ui/button"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Sheet } from "@/components/ui/sheet"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { invalidateWorkloadCounts, resource, useQuery } from "@/lib/api"
import { useMinuteClock } from "@/lib/clock"
import { devPodInventoryInterval, devPodsPath, readDevPodInventory } from "@/lib/devpod-inventory"
import { idleCountdown, runtimeCountdown } from "@/lib/devpod-policy"
import { duration, formatDate, number } from "@/lib/format"
import type { DevPodInfo, JobInfo, WorkflowInfo } from "@/lib/types"
import { workloadLink } from "@/lib/workload-links"
import { CreateDevPod, DevPodDetail } from "./devpods"
import { type PageProps } from "./overview"
import { JobDetail, WorkflowDetail } from "./workload-details"
import { jobsWithHistoryPath } from "./job-action"
import { CreateJob, SubmitWorkflow } from "./workload-create"

const collections = [
  { kind: "devpods", label: "DevPods", Detail: DevPodDetail },
  { kind: "jobs", label: "Jobs", Detail: JobDetail },
  { kind: "workflows", label: "Workflows", Detail: WorkflowDetail },
] as const

const jobStatuses = ["Pending", "Queued", "Running", "Succeeded", "Failed", "Deleted"]
type WorkloadItem = Pick<JobInfo, "name" | "status"> & Partial<JobInfo & DevPodInfo & WorkflowInfo>
type WorkloadRow = WorkloadItem & {
  href: string; active: boolean; detailOpen: boolean; workloadGroup?: string; groupLabel?: string; elapsed: string; idle: string; remaining: string
}
type WorkloadColumns = React.ComponentProps<typeof DataTable<WorkloadRow>>["columns"]
const workloadColumns: WorkloadColumns = [
  { accessorKey: "name", header: "Name", meta: { className: "min-w-40 whitespace-normal wrap-anywhere" }, cell: ({ row: { original: item } }) => <div>
    {/* A click on another row while a sheet is open switches the sheet: it replaces the open
        entry, so history grows once per visit to the list instead of once per viewed row, and
        it claims no open-from-the-list state, so closing always lands on the list. */}
    <Link aria-current={item.active ? "true" : undefined} className="font-medium hover:underline underline-offset-4"
      to={item.href} replace={item.detailOpen}
      state={{ workloadGroup: item.workloadGroup, ...(!item.detailOpen && { fromWorkloadList: true }) }}>{item.name}</Link>
    <div className="text-xs text-muted-foreground">{item.groupLabel}</div>
  </div> },
  { accessorKey: "status", header: "Status", cell: ({ row: { original: item } }) => <div className="flex flex-wrap gap-1">
    <Status value={item.status} />{item.stop_reason && <Status value={item.stop_reason} />}
  </div> },
]
const jobColumns: WorkloadColumns = [
  ...workloadColumns,
  { accessorKey: "exit_code", header: "Exit code", meta: { className: numeric }, cell: ({ row }) => row.original.exit_code ?? "—" },
  { accessorKey: "elapsed", header: "Runtime", meta: { className: numeric } },
  { accessorKey: "reason", header: "Reason", meta: { className: "whitespace-normal wrap-anywhere" }, cell: ({ row }) => row.original.reason || "—" },
]
const devPodColumns: WorkloadColumns = [
  ...workloadColumns,
  { accessorKey: "idle", header: "Idle in", meta: { className: numeric }, enableSorting: false },
  { accessorKey: "remaining", header: "Runtime left", meta: { className: numeric }, enableSorting: false },
]
const workflowColumns: WorkloadColumns = [
  ...workloadColumns,
  { id: "nodes", accessorFn: (item) => item.nodes?.length, header: "Nodes", meta: { className: numeric },
    cell: ({ row }) => number(row.original.nodes?.length) },
  { accessorKey: "created_at", header: "Created", cell: ({ row }) => formatDate(row.original.created_at) },
  { accessorKey: "elapsed", header: "Runtime", meta: { className: numeric }, enableSorting: false },
]
// A filter counts only while it names an option. Anything else would hide every row behind a
// select that shows no selection.
const filter = (value: string | null, options: string[]) => options.find((option) => option === value) ?? ""
const without = (params: URLSearchParams, ...keys: string[]) => {
  const next = new URLSearchParams(params)
  for (const key of keys) next.delete(key)
  return next
}
const search = (params: URLSearchParams) => params.toString() ? `?${params}` : ""

// The URL is the page state: the path names the tab and the open drawer, and the query keeps the
// job filters, the visited pages, the UID of the open job instance and the group it is read under.
// A link restores all of it.
export function Workloads({ group, scope }: PageProps) {
  const { kind, name } = useParams()
  const [params] = useSearchParams()
  const { key, pathname, search: locationSearch, state } = useLocation()
  const uid = kind === "jobs" ? params.get("uid") ?? undefined : undefined
  const navigate = useNavigate()
  const client = useQueryClient()
  // The open detail and the visited pages belonged to the previous group when the group changes
  // on one history entry: the switcher announces it with `groupSwitched`, and a membership the
  // viewer loses arrives without any navigation. A navigation that names another group brings its own.
  const at = key + pathname + locationSearch
  const entry = useRef({ at, group })
  const switched = state?.groupSwitched === true ||
    (entry.current.at === at && entry.current.group !== undefined && entry.current.group !== group)
  const staleDetail = Boolean(name && (switched ||
    (state?.workloadGroup && group !== undefined && state.workloadGroup !== group)))
  // A close hands the history back with a back-step whose traversal lands a tick later; while
  // it is pending, row links must push again instead of replacing the entry it is about to
  // leave, or the landing traversal would strand the click on the list. The mark lifts as soon
  // as the URL names a detail again.
  const [sheetClosing, setSheetClosing] = useState(false)
  if (name && !staleDetail && sheetClosing) setSheetClosing(false)
  // A cursor names rows of one group, so it only counts while the URL names the group it was
  // issued for. Under another group, or without one, it is dropped and the page starts over.
  const strayCursor = !scope.pending && params.get("group") !== group
  useEffect(() => {
    // Cursors name rows of one group, and an open detail was opened under one group. The entry is
    // remembered only once its URL has caught up, so a render in between still drops the cursor.
    if (staleDetail) {
      navigate({ pathname: `/workloads/${kind ?? "jobs"}`, search: search(without(params, "uid", "after")) }, { replace: true, state: null })
    } else if ((switched || strayCursor) && params.has("after")) {
      navigate({ pathname, search: search(without(params, "after")) }, { replace: true, state: null })
    } else {
      entry.current = { at, group }
    }
  }, [at, group, kind, navigate, params, pathname, staleDetail, strayCursor, switched])
  const tabs = useRef<HTMLDivElement>(null)
  const [toolbar, setToolbar] = useState<HTMLDivElement | null>(null)
  const [removedJobs, setRemovedJobs] = useState<ReadonlySet<string>>(() => new Set())
  // The URL's last named workload keeps the closing sheet's content mounted until Radix
  // removes it, so closing slides the detail out instead of vanishing.
  const shownDetail = useRef<{ kind: string; name: string; uid?: string } | undefined>(undefined)
  const collection = collections.find((item) => item.kind === (kind ?? "jobs"))
  // Workload names are Kubernetes resource names.
  if (!collection || (name && !/^[a-z0-9][a-z0-9.-]*$/.test(name))) return <Navigate replace to="/workloads" />
  if (name && !staleDetail) shownDetail.current = { kind: collection.kind, name, uid }
  const shown = shownDetail.current
  // The closing sheet keeps the detail component of the kind it was opened for and its own
  // path: switching tabs or kinds changes the route's collection while the held sheet is
  // still sliding out, and must not swap the content of a sheet on its way out.
  const shownCollection = shown ? collections.find((item) => item.kind === shown.kind) : undefined
  const ShownDetail = shownCollection?.Detail ?? collection.Detail
  const listPath = `/workloads/${collection.kind}`
  // This render still carries a cursor that does not apply: one of the previous group, or one
  // whose group the URL does not name.
  const listParams = switched || strayCursor ? without(params, "after") : params
  const binding = !name && !scope.pending && !strayCursor && !switched ? params.get("binding") ?? undefined : undefined
  function clearBinding() {
    navigate({ pathname, search: search(without(params, "binding")) }, { replace: true })
  }
  function closeDetail() {
    setSheetClosing(true)
    if (state?.fromWorkloadList) navigate(-1)
    else navigate({ pathname: listPath, search: search(without(params, "uid")) }, { replace: true })
  }

  function acknowledgeJobRemoval(uid: string) {
    // The list can still contain the deleted instance while Kubernetes informers catch up.
    setRemovedJobs((previous) => new Set(previous).add(uid))
  }

  function closeAfterJobRemoval(message: string) {
    toast(message)
    closeDetail()
  }

  function openCreated(item: { name: string; uid: string }) {
    toast.success(`${collection!.kind === "jobs" ? "Job" : collection!.kind === "workflows" ? "Workflow" : "DevPod"} created`)
    // A creation rides no event-stream event, so the lists and summaries this page reads would
    // otherwise keep showing the state before it until the next terminal event.
    const bases = collection!.kind === "jobs" ? ["/api/v1/jobs", "/api/v1/job-history"] : [`/api/v1/${collection!.kind}`]
    void client.invalidateQueries({ predicate: ({ queryKey: [scope, url] }) =>
      scope === "api" && typeof url === "string" && bases.includes(url.split("?", 1)[0]) })
    invalidateWorkloadCounts(client)
    navigate(workloadLink(collection!.kind, item.name, { group, uid: kind === "jobs" ? item.uid : undefined }, without(listParams, "binding")),
      { state: { workloadGroup: group }, replace: Boolean(name || binding) })
  }

  return <>
    <Tabs ref={tabs} value={collection.kind} activationMode="manual" onValueChange={(value) => navigate(`/workloads/${value}`)}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <TabsList aria-label="Workload types">
          {collections.map(({ kind, label }) => <TabsTrigger key={kind} value={kind}>{label}</TabsTrigger>)}
        </TabsList>
        <div ref={setToolbar} />
      </div>
      {collections.map(({ kind, label }) => <TabsContent key={kind} value={kind}>
        {kind === collection.kind && (kind !== "jobs" || !scope.pending) &&
          <WorkloadList key={kind === "jobs" ? group : kind} toolbar={toolbar} params={listParams} group={group} groupName={scope.name} kind={kind} label={label}
            selected={name} sheetClosing={sheetClosing} removed={kind === "jobs" ? removedJobs : undefined}
            createDevPod={kind === "devpods" ? <CreateDevPod group={group} binding={binding} onBindingClose={clearBinding} onCreated={openCreated} /> : undefined}
            createJob={kind === "jobs" ? (renderTrigger) => <CreateJob group={group} binding={binding} onBindingClose={clearBinding}
              onCreated={openCreated} renderTrigger={renderTrigger} /> : undefined}
            submitWorkflow={kind === "workflows"
              ? <SubmitWorkflow group={group} onCreated={(workflow) => openCreated({ name: workflow.name, uid: workflow.name })} />
              : undefined} />}
      </TabsContent>)}
    </Tabs>
    <Sheet modal={false} open={Boolean(name) && !staleDetail} onOpenChange={(open) => { if (!open) closeDetail() }}>
      {shown && shownCollection && <DetailSheet title={shown.name}
        wide={shown.kind !== "devpods"}
        className="w-full min-w-0 gap-0"
        aria-describedby={undefined}
        onInteractOutside={(event) => {
          if (event.target instanceof Element && event.target.closest("[data-group-switcher]")) event.preventDefault()
        }}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          const panel = tabs.current?.querySelector<HTMLDivElement>('[role="tabpanel"][data-state="active"]')
          const detailPath = `${listPath}/${encodeURIComponent(shown.name)}`
          const rowLink = Array.from(panel?.querySelectorAll<HTMLAnchorElement>("a") ?? [])
            .find((link) => link.pathname === detailPath && (!shown.uid || new URL(link.href).searchParams.get("uid") === shown.uid))
          const focusTarget = rowLink ?? panel
          focusTarget?.focus()
        }}
      >
          <ShownDetail key={`${shown.kind}/${shown.name}/${shown.uid ?? ""}`} path={resource(shown.kind, shown.name)} expectedUID={shown.uid} group={group}
            pending={scope.pending} memberships={scope.memberships} onCreated={openCreated}
            onDeleted={closeDetail} onJobRemoved={{ acknowledge: acknowledgeJobRemoval, close: closeAfterJobRemoval }} />
      </DetailSheet>}
    </Sheet>
  </>
}

function WorkloadList({ toolbar, params, kind, group, groupName, label, selected, sheetClosing, removed, createDevPod, createJob, submitWorkflow }: {
  toolbar: HTMLDivElement | null
  params: URLSearchParams; kind: string; group?: string; groupName: (id: string) => string; label: string; selected?: string; sheetClosing?: boolean
  removed?: ReadonlySet<string>
  createDevPod?: React.ReactNode
  createJob?: (renderTrigger: (trigger: React.ReactNode) => React.ReactNode) => React.ReactNode
  submitWorkflow?: React.ReactNode
}) {
  const client = useQueryClient()
  const createTrigger = useRef<HTMLDivElement>(null)
  const [, setParams] = useSearchParams()
  const devPods = kind === "devpods"
  const jobs = kind === "jobs"
  const uid = jobs ? params.get("uid") : null
  const status = filter(params.get("status"), jobStatuses)
  // Each visited page adds the cursor it continued after.
  const pages = params.getAll("after")
  const request = new URLSearchParams({ limit: "51" })
  if (group) request.set("group", group)
  if (status) request.set("status", status)
  if (pages.length) request.set("after", pages.at(-1)!)
  const now = useMinuteClock()
  const query = useQuery<WorkloadItem[] | null>(devPods ? devPodsPath : jobs ? `${jobsWithHistoryPath}&${request}` : `/api/v1/${kind}`,
    devPods ? (_, signal) => readDevPodInventory(client, signal) : undefined,
    devPods ? { refetchInterval: () => devPodInventoryInterval(client) } : undefined)
  const items = (jobs ? query.data?.slice(0, 50) : query.data)?.filter(({ uid, historical }) => historical || !uid || !removed?.has(uid))
  const next = (query.data?.length ?? 0) > 50 ? query.data?.[49]?.cursor : undefined
  const rows = items?.map((item): WorkloadRow => ({
    ...item,
    href: workloadLink(kind, item.name, jobs ? item : {}, params),
    detailOpen: Boolean(selected) && !sheetClosing,
    workloadGroup: group,
    active: jobs && uid ? item.uid === uid : !item.historical && selected === item.name,
    groupLabel: item.group ? groupName(item.group) : item.flavor,
    elapsed: duration(item.finished_at ? Date.parse(item.finished_at) - Date.parse((jobs ? item.started_at : item.created_at) ?? "") : undefined),
    idle: devPods ? idleCountdown(item, now) : "",
    remaining: devPods ? runtimeCountdown(item, now) : "",
  }))
  // Changing the list replaces the history entry, so Back leaves the page instead of stepping
  // through every filter and page.
  function show(change: (updated: URLSearchParams) => void) {
    const updated = new URLSearchParams(params)
    change(updated)
    // A page is only reachable through a link that names the group its cursor came from.
    if (group && updated.has("after")) updated.set("group", group)
    setParams(updated, { replace: true, preventScrollReset: true })
  }
  const setFilter = (key: string, value: string) => show((updated) => {
    if (value) updated.set(key, value)
    else updated.delete(key)
    // A cursor belongs to the result set it was issued for.
    updated.delete("after")
  })
  // The filters stay mounted while the table reloads, so consecutive changes do not flicker.
  const empty = query.data !== undefined && !query.error && !items?.length && !pages.length && !status
  const submitTrigger = useRef<HTMLDivElement>(null)
  const renderList = (jobTrigger?: React.ReactNode) => <>
    {toolbar && createDevPod && createPortal(<div ref={createTrigger} className={empty ? "[&>button]:hidden" : undefined}>{createDevPod}</div>, toolbar)}
    {toolbar && submitWorkflow && createPortal(<div ref={submitTrigger} className={empty ? "[&>button]:hidden" : undefined}>{submitWorkflow}</div>, toolbar)}
    {toolbar && !empty && jobTrigger && createPortal(jobTrigger, toolbar)}
    {jobs && <div className="mb-2 flex flex-wrap gap-2">
      <Select value={status || "all"} onValueChange={(value) => setFilter("status", value === "all" ? "" : value)}>
        <SelectTrigger aria-label="Job status" size="sm"><SelectValue /></SelectTrigger>
        <SelectContent>
          <SelectItem value="all">All statuses</SelectItem>
          {jobStatuses.map((value) => <SelectItem key={value} value={value}>{value}</SelectItem>)}
        </SelectContent>
      </Select>
    </div>}
    <QueryState query={query}>
      <DataTable columns={devPods ? devPodColumns : jobs ? jobColumns : workflowColumns} data={rows}
        rowId={(item) => `${item.name}:${item.uid ?? ""}`} empty={`No ${label.toLowerCase()}`}
        emptyAction={empty && (jobTrigger ?? (createDevPod && <Button size="sm" onClick={() => createTrigger.current?.querySelector("button")?.click()}>
          Create DevPod
        </Button>) ?? (submitWorkflow && <Button size="sm" onClick={() => submitTrigger.current?.querySelector("button")?.click()}>
          Submit Workflow
        </Button>))} enableSorting={!jobs} />
      {jobs && (pages.length > 0 || next) && <div className="mt-2 flex gap-2">
        <Button size="sm" variant="outline" disabled={!pages.length} onClick={() => show((updated) => {
          const visited = updated.getAll("after")
          updated.delete("after")
          visited.slice(0, -1).forEach((cursor) => updated.append("after", cursor))
        })}>Previous</Button>
        <Button size="sm" variant="outline" disabled={!next} onClick={() => show((updated) => { if (next) updated.append("after", next) })}>Next</Button>
      </div>}
    </QueryState>
  </>
  return createJob ? createJob(renderList) : renderList()
}
