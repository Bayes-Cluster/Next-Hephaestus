import { useEffect, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { Link, Navigate, useLocation, useNavigate, useParams, useSearchParams } from "react-router"
import { GridTable, QueryState, Status, numeric } from "@/components/dashboard"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { TableCell, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { resource, useQuery } from "@/lib/api"
import { useMinuteClock } from "@/lib/clock"
import { devPodInventoryInterval, devPodsPath, readDevPodInventory } from "@/lib/devpod-inventory"
import { idleCountdown, runtimeCountdown } from "@/lib/devpod-policy"
import { duration } from "@/lib/format"
import type { DevPodInfo, JobInfo } from "@/lib/types"
import { workloadLink } from "@/lib/workload-links"
import { CreateDevPod, DevPodDetail } from "./devpods"
import { type PageProps } from "./overview"
import { JobDetail, WorkflowDetail } from "./workload-details"
import { jobsWithHistoryPath } from "./job-action"
import { CreateJob } from "./workload-create"

const collections = [
  { kind: "devpods", label: "DevPods", Detail: DevPodDetail },
  { kind: "jobs", label: "Jobs", Detail: JobDetail },
  { kind: "workflows", label: "Workflows", Detail: WorkflowDetail },
] as const

const jobStatuses = ["Pending", "Queued", "Running", "Succeeded", "Failed", "Deleted"]
const jobTypes = ["job", "jobset"]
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
  // The open detail and the visited pages belonged to the previous group when the group changes
  // on one history entry: the switcher announces it with `groupSwitched`, and a membership the
  // viewer loses arrives without any navigation. A navigation that names another group brings its own.
  const at = key + pathname + locationSearch
  const entry = useRef({ at, group })
  const switched = state?.groupSwitched === true ||
    (entry.current.at === at && entry.current.group !== undefined && entry.current.group !== group)
  const staleDetail = Boolean(name && (switched ||
    (state?.workloadGroup && group !== undefined && state.workloadGroup !== group)))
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
  const [removedJobs, setRemovedJobs] = useState<ReadonlySet<string>>(() => new Set())
  const collection = collections.find((item) => item.kind === (kind ?? "jobs"))
  // Workload names are Kubernetes resource names.
  if (!collection || (name && !/^[a-z0-9][a-z0-9.-]*$/.test(name))) return <Navigate replace to="/workloads" />

  const { Detail } = collection
  const listPath = `/workloads/${collection.kind}`
  // This render still carries a cursor that does not apply: one of the previous group, or one
  // whose group the URL does not name.
  const listParams = switched || strayCursor ? without(params, "after") : params
  const binding = !name && !scope.pending && !strayCursor && !switched ? params.get("binding") ?? undefined : undefined
  function clearBinding() {
    navigate({ pathname, search: search(without(params, "binding")) }, { replace: true })
  }
  function closeDetail() {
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
    navigate(workloadLink(collection!.kind, item.name, { group, uid: kind === "jobs" ? item.uid : undefined }, without(listParams, "binding")),
      { state: { workloadGroup: group }, replace: Boolean(name || binding) })
  }

  return <>
    <Tabs ref={tabs} value={collection.kind} activationMode="manual" onValueChange={(value) => navigate(`/workloads/${value}`)}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <TabsList aria-label="Workload types">
          {collections.map(({ kind, label }) => <TabsTrigger key={kind} value={kind}>{label}</TabsTrigger>)}
        </TabsList>
        {collection.kind === "devpods" && <CreateDevPod group={group} binding={binding} onBindingClose={clearBinding} onCreated={openCreated} />}
        {collection.kind === "jobs" && <CreateJob group={group} binding={binding} onBindingClose={clearBinding} onCreated={openCreated} />}
      </div>
      {collections.map(({ kind, label }) => <TabsContent key={kind} value={kind}>
        {kind === collection.kind && (kind !== "jobs" || !scope.pending) &&
          <WorkloadList key={kind === "jobs" ? group : kind} params={listParams} group={group} groupName={scope.name} kind={kind} label={label}
            selected={name} removed={kind === "jobs" ? removedJobs : undefined} />}
      </TabsContent>)}
    </Tabs>
    <Sheet modal={false} open={Boolean(name) && !staleDetail} onOpenChange={(open) => { if (!open) closeDetail() }}>
      {name && !staleDetail && <SheetContent
        className="w-full min-w-0 gap-0 sm:max-w-xl"
        aria-describedby={undefined}
        onInteractOutside={(event) => {
          if (event.target instanceof Element && event.target.closest("[data-group-switcher]")) event.preventDefault()
        }}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          const panel = tabs.current?.querySelector<HTMLDivElement>('[role="tabpanel"][data-state="active"]')
          const detailPath = `${listPath}/${encodeURIComponent(name)}`
          const rowLink = Array.from(panel?.querySelectorAll<HTMLAnchorElement>("a") ?? [])
            .find((link) => link.pathname === detailPath && (!uid || new URL(link.href).searchParams.get("uid") === uid))
          const focusTarget = rowLink ?? panel
          focusTarget?.focus()
        }}
      >
        <SheetHeader className="shrink-0 border-b pr-12">
          <SheetTitle className="wrap-anywhere">{name}</SheetTitle>
        </SheetHeader>
        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
          <Detail key={`${collection.kind}/${name}/${uid ?? ""}`} path={resource(collection.kind, name)} expectedUID={uid} group={group}
            pending={scope.pending} onCreated={openCreated}
            onDeleted={closeDetail} onJobRemoved={{ acknowledge: acknowledgeJobRemoval, close: closeAfterJobRemoval }} />
        </div>
      </SheetContent>}
    </Sheet>
  </>
}

function WorkloadList({ params, kind, group, groupName, label, selected, removed }: {
  params: URLSearchParams; kind: string; group?: string; groupName: (id: string) => string; label: string; selected?: string
  removed?: ReadonlySet<string>
}) {
  const client = useQueryClient()
  const [, setParams] = useSearchParams()
  const devPods = kind === "devpods"
  const jobs = kind === "jobs"
  const uid = jobs ? params.get("uid") : null
  const status = filter(params.get("status"), jobStatuses)
  const jobKind = filter(params.get("type"), jobTypes)
  // Each visited page adds the cursor it continued after.
  const pages = params.getAll("after")
  const request = new URLSearchParams({ limit: "51" })
  if (group) request.set("group", group)
  if (status) request.set("status", status)
  if (jobKind) request.set("kind", jobKind)
  if (pages.length) request.set("after", pages.at(-1)!)
  const now = useMinuteClock()
  const query = useQuery<(Pick<JobInfo, "name" | "status"> & Partial<JobInfo & DevPodInfo>)[] | null>(devPods ? devPodsPath : jobs ? `${jobsWithHistoryPath}&${request}` : `/api/v1/${kind}`,
    devPods ? (_, signal) => readDevPodInventory(client, signal) : undefined,
    devPods ? { refetchInterval: () => devPodInventoryInterval(client) } : undefined)
  const items = (jobs ? query.data?.slice(0, 50) : query.data)?.filter(({ uid, historical }) => historical || !uid || !removed?.has(uid))
  const next = (query.data?.length ?? 0) > 50 ? query.data?.[49]?.cursor : undefined
  const columns = devPods ? ["Name", "Status", "Idle in", "Runtime left"]
    : jobs ? ["Name", "Status", "Group", "Exit code", "Runtime", "Reason"] : ["Name", "Status"]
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
  return <>
    {jobs && <div className="mb-2 flex flex-wrap gap-2">
      <select aria-label="Job status" value={status} onChange={(event) => setFilter("status", event.target.value)}>
        <option value="">All statuses</option>
        {jobStatuses.map((value) => <option key={value}>{value}</option>)}
      </select>
      <select aria-label="Job type" value={jobKind} onChange={(event) => setFilter("type", event.target.value)}>
        <option value="">All types</option><option value="job">Job</option><option value="jobset">JobSet</option>
      </select>
    </div>}
    <QueryState query={query}>
      <GridTable columns={columns} empty={`No ${label.toLowerCase()}`}>
        {items?.length ? items.map((item) => {
          // A UID in the URL names the open instance; without one the live row of that name is open.
          const open = jobs && uid ? item.uid === uid : !item.historical && selected === item.name
          return <TableRow key={item.uid || item.name} data-state={open ? "selected" : undefined}>
            <TableCell className="whitespace-normal wrap-anywhere">
              <Link
                aria-current={open ? "true" : undefined}
                className="font-medium underline underline-offset-4"
                to={workloadLink(kind, item.name, jobs ? item : {}, params)}
                state={{ fromWorkloadList: true, workloadGroup: group }}
              >{item.name}</Link>
            </TableCell>
            <TableCell><div className="flex flex-wrap gap-1">
              <Status value={item.status} />
              {item.stop_reason && <Status value={item.stop_reason} />}
            </div></TableCell>
            {jobs && <>
              <TableCell>{item.group ? groupName(item.group) : "—"}</TableCell>
              <TableCell className={numeric}>{item.exit_code ?? "—"}</TableCell>
              <TableCell className={numeric}>{item.started_at && item.finished_at
                ? duration(Date.parse(item.finished_at) - Date.parse(item.started_at)) : "—"}</TableCell>
              <TableCell className="whitespace-normal wrap-anywhere">{item.reason || "—"}</TableCell>
            </>}
            {devPods && <>
              <TableCell className={numeric}>{idleCountdown(item, now)}</TableCell>
              <TableCell className={numeric}>{runtimeCountdown(item, now)}</TableCell>
            </>}
          </TableRow>}) : undefined}
      </GridTable>
      {jobs && (pages.length > 0 || next) && <div className="mt-2 flex gap-2">
        <button type="button" disabled={!pages.length} onClick={() => show((updated) => {
          const visited = updated.getAll("after")
          updated.delete("after")
          visited.slice(0, -1).forEach((cursor) => updated.append("after", cursor))
        })}>Previous</button>
        <button type="button" disabled={!next} onClick={() => show((updated) => { if (next) updated.append("after", next) })}>Next</button>
      </div>}
    </QueryState>
  </>
}
