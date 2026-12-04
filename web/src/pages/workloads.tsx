import { useRef, useState } from "react"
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
import type { DevPodInfo, JobInfo } from "@/lib/types"
import { CreateDevPod, DevPodDetail } from "./devpods"
import { type PageProps } from "./overview"
import { JobDetail, WorkflowDetail } from "./workload-details"

const collections = [
  { kind: "devpods", label: "DevPods", Detail: DevPodDetail },
  { kind: "jobs", label: "Jobs", Detail: JobDetail },
  { kind: "workflows", label: "Workflows", Detail: WorkflowDetail },
] as const

export function Workloads({ group }: PageProps) {
  const { kind, name } = useParams()
  const { state } = useLocation()
  const navigate = useNavigate()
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
          <WorkloadList kind={kind} label={label} selected={name} removed={kind === "jobs" ? removedJobs : undefined} />
        </>}
      </TabsContent>)}
    </Tabs>
    <Sheet open={Boolean(name)} onOpenChange={(open) => { if (!open) closeDetail() }}>
      {name && <SheetContent
        className="w-full min-w-0 gap-0 sm:max-w-xl"
        aria-describedby={undefined}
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
          <Detail key={`${collection.kind}/${name}`} path={resource(collection.kind, name)}
            onDeleted={closeDetail} onJobRemoved={{ acknowledge: acknowledgeJobRemoval, close: closeAfterJobRemoval }} />
        </div>
      </SheetContent>}
    </Sheet>
  </>
}

function WorkloadList({ kind, label, selected, removed }: {
  kind: string; label: string; selected?: string; removed?: ReadonlySet<string>
}) {
  const client = useQueryClient()
  const devPods = kind === "devpods"
  const now = useMinuteClock()
  const query = useQuery<(Pick<JobInfo, "name" | "status"> & Partial<DevPodInfo>)[] | null>(devPods ? devPodsPath : `/api/v1/${kind}`,
    devPods ? (_, signal) => readDevPodInventory(client, signal) : undefined,
    devPods ? { refetchInterval: () => devPodInventoryInterval(client) } : undefined)
  const items = query.data?.filter(({ uid }) => !uid || !removed?.has(uid))
  return <QueryState query={query}>
    <GridTable columns={devPods ? ["Name", "Status", "Idle in", "Runtime left"] : ["Name", "Status"]} empty={`No ${label.toLowerCase()}`}>
      {items?.length ? items.map((item) => <TableRow key={item.name} data-state={selected === item.name ? "selected" : undefined}>
        <TableCell className="whitespace-normal wrap-anywhere">
          <Link
            aria-current={selected === item.name ? "true" : undefined}
            className="font-medium underline underline-offset-4"
            to={`/workloads/${kind}/${encodeURIComponent(item.name)}`}
            state={{ fromWorkloadList: true }}
          >{item.name}</Link>
        </TableCell>
        <TableCell><div className="flex flex-wrap gap-1">
          <Status value={item.status} />
          {item.stop_reason && <Status value={item.stop_reason} />}
        </div></TableCell>
        {devPods && <>
          <TableCell className={numeric}>{idleCountdown(item, now)}</TableCell>
          <TableCell className={numeric}>{runtimeCountdown(item, now)}</TableCell>
        </>}
      </TableRow>) : undefined}
    </GridTable>
  </QueryState>
}
