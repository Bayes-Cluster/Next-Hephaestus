import { useEffect, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { Link, Navigate, useLocation, useNavigate, useParams } from "react-router"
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
import { CreateDevPod, DevPodDetail } from "./devpods"
import { type PageProps } from "./overview"
import { JobDetail, WorkflowDetail } from "./workload-details"
import { jobsWithHistoryPath } from "./job-action"

const collections = [
  { kind: "devpods", label: "DevPods", Detail: DevPodDetail },
  { kind: "jobs", label: "Jobs", Detail: JobDetail },
  { kind: "workflows", label: "Workflows", Detail: WorkflowDetail },
] as const

export function Workloads({ group, scope }: PageProps) {
  const { kind, name } = useParams()
  const { state } = useLocation()
  const expectedUID = collectionUID(kind, state?.jobUID)
  const navigate = useNavigate()
  const previousGroup = useRef(group)
  const groupChanged = previousGroup.current !== group && previousGroup.current !== undefined
  const staleDetail = Boolean(name && (groupChanged || (state?.workloadGroup && state.workloadGroup !== group)))
  useEffect(() => {
    previousGroup.current = group
    if (staleDetail) navigate(`/workloads/${kind ?? "jobs"}`, { replace: true, state: null })
  }, [group, kind, navigate, staleDetail])
  const tabs = useRef<HTMLDivElement>(null)
  const [jobNotice, setJobNotice] = useState("")
  const [removedJobs, setRemovedJobs] = useState<ReadonlySet<string>>(() => new Set())
  const collection = collections.find((item) => item.kind === (kind ?? "jobs"))
  // Workload names are Kubernetes resource names.
  if (!collection || (name && !/^[a-z0-9][a-z0-9.-]*$/.test(name))) return <Navigate replace to="/workloads" />

  const { Detail } = collection
  const listPath = `/workloads/${collection.kind}`
  function closeDetail() {
    if (state?.fromWorkloadList) navigate(-1)
    else navigate(listPath, { replace: true })
  }

  function acknowledgeJobRemoval(uid: string) {
    // The list can still contain the deleted instance while Kubernetes informers catch up.
    setRemovedJobs((previous) => new Set(previous).add(uid))
  }

  function closeAfterJobRemoval(message: string) {
    setJobNotice(message)
    closeDetail()
  }

  return <>
    <Tabs ref={tabs} value={collection.kind} activationMode="manual" onValueChange={(value) => navigate(`/workloads/${value}`)}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <TabsList aria-label="Workload types">
          {collections.map(({ kind, label }) => <TabsTrigger key={kind} value={kind}>{label}</TabsTrigger>)}
        </TabsList>
        {collection.kind === "devpods" && <CreateDevPod group={group} />}
      </div>
      {collections.map(({ kind, label }) => <TabsContent key={kind} value={kind}>
        {kind === collection.kind && <>
          {kind === "jobs" && jobNotice && !name && <p role="status" className="mb-2 text-sm">{jobNotice}</p>}
          {(kind !== "jobs" || !scope.pending) && <WorkloadList key={kind === "jobs" ? group : kind} group={group} groupName={scope.name} kind={kind} label={label} selected={name} removed={kind === "jobs" ? removedJobs : undefined} />}
        </>}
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
          const rowLink = panel?.querySelector<HTMLAnchorElement>(`a[href="${listPath}/${encodeURIComponent(name)}"]`)
          const focusTarget = rowLink ?? panel
          focusTarget?.focus()
        }}
      >
        <SheetHeader className="shrink-0 border-b pr-12">
          <SheetTitle className="wrap-anywhere">{name}</SheetTitle>
        </SheetHeader>
        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
          <Detail key={`${collection.kind}/${name}/${expectedUID ?? ""}`} path={resource(collection.kind, name)} expectedUID={expectedUID}
            onDeleted={closeDetail} onJobRemoved={{ acknowledge: acknowledgeJobRemoval, close: closeAfterJobRemoval }} />
        </div>
      </SheetContent>}
    </Sheet>
  </>
}

function collectionUID(kind: string | undefined, uid: unknown) {
  return kind === "jobs" && typeof uid === "string" ? uid : undefined
}

function WorkloadList({ kind, group, groupName, label, selected, removed }: {
  kind: string; group?: string; groupName: (id: string) => string; label: string; selected?: string; removed?: ReadonlySet<string>
}) {
  const client = useQueryClient()
  const devPods = kind === "devpods"
  const jobs = kind === "jobs"
  const [status, setStatus] = useState("")
  const [jobKind, setJobKind] = useState("")
  const [pages, setPages] = useState<string[]>([])
  const after = pages.at(-1)
  const params = new URLSearchParams({ limit: "51" })
  if (group) params.set("group", group)
  if (status) params.set("status", status)
  if (jobKind) params.set("kind", jobKind)
  if (after) params.set("after", after)
  const now = useMinuteClock()
  const query = useQuery<(Pick<JobInfo, "name" | "status"> & Partial<JobInfo & DevPodInfo>)[] | null>(devPods ? devPodsPath : jobs ? `${jobsWithHistoryPath}&${params}` : `/api/v1/${kind}`,
    devPods ? (_, signal) => readDevPodInventory(client, signal) : undefined,
    devPods ? { refetchInterval: () => devPodInventoryInterval(client) } : undefined)
  const items = (jobs ? query.data?.slice(0, 50) : query.data)?.filter(({ uid, historical }) => historical || !uid || !removed?.has(uid))
  const next = (query.data?.length ?? 0) > 50 ? query.data?.[49]?.cursor : undefined
  const columns = devPods ? ["Name", "Status", "Idle in", "Runtime left"]
    : jobs ? ["Name", "Status", "Group", "Exit code", "Runtime", "Reason"] : ["Name", "Status"]
  return <QueryState query={query}>
    {jobs && <div className="mb-2 flex flex-wrap gap-2">
      <select aria-label="Job status" value={status} onChange={(event) => { setStatus(event.target.value); setPages([]) }}>
        <option value="">All statuses</option>
        {["Pending", "Queued", "Running", "Succeeded", "Failed", "Deleted"].map((value) => <option key={value}>{value}</option>)}
      </select>
      <select aria-label="Job type" value={jobKind} onChange={(event) => { setJobKind(event.target.value); setPages([]) }}>
        <option value="">All types</option><option value="job">Job</option><option value="jobset">JobSet</option>
      </select>
    </div>}
    <GridTable columns={columns} empty={`No ${label.toLowerCase()}`}>
      {items?.length ? items.map((item) => <TableRow key={item.uid || item.name} data-state={!item.historical && selected === item.name ? "selected" : undefined}>
        <TableCell className="whitespace-normal wrap-anywhere">
          {item.historical ? <span className="font-medium">{item.name}</span> : <Link
            aria-current={selected === item.name ? "true" : undefined}
            className="font-medium underline underline-offset-4"
            to={`/workloads/${kind}/${encodeURIComponent(item.name)}`}
            state={{ fromWorkloadList: true, workloadGroup: group, jobUID: jobs ? item.uid : undefined }}
          >{item.name}</Link>}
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
      </TableRow>) : undefined}
    </GridTable>
    {jobs && (pages.length > 0 || next) && <div className="mt-2 flex gap-2">
      <button type="button" disabled={!pages.length} onClick={() => setPages(pages.slice(0, -1))}>Previous</button>
      <button type="button" disabled={!next} onClick={() => { if (next) setPages([...pages, next]) }}>Next</button>
    </div>}
  </QueryState>
}
