import { useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { Activity, ChevronDown, Coins, Copy, Terminal, Wallet } from "lucide-react"
import { Link } from "react-router"
import { copyWithToast, ErrorAlert, GroupName, MetricCards, numeric, QueryState, Section, Status } from "@/components/dashboard"
import { DataTable, dataTableColumns } from "@/components/data-table"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card } from "@/components/ui/card"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Progress } from "@/components/ui/progress"
import { messageOf, useGroupQuery, useQuery } from "@/lib/api"
import { devPodInventoryInterval, devPodsPath, readDevPodInventory } from "@/lib/devpod-inventory"
import { formatCPU, formatCredits, formatMemory, humanize, number, quantity } from "@/lib/format"
import type { GroupScope } from "@/lib/groups"
import { workloadTypes, type BillingSummary, type DevPodInfo, type GroupMembership, type JobInfo, type MeResponse, type QueueInfo, type Quota, type WorkflowInfo } from "@/lib/types"
import { isWorkflowRunning } from "@/lib/status"
import { workloadLink } from "@/lib/workload-links"
import { usageTone } from "@/lib/utils"

export interface PageProps {
  me: MeResponse
  refresh: () => void
  /** The group the dashboard acts under. A user without a group gets none. */
  group?: string
  scope: GroupScope
}

export function QueueBars({ queue }: { queue: QueueInfo }) {
  const entries = Object.entries(queue.nominal_quota ?? {}).flatMap(([flavor, resources]) =>
    Object.entries(resources).map(([name, limit]) => ({ flavor, name, limit, used: queue.usage?.[flavor]?.[name] })))
  return <Card className="gap-4 rounded-lg p-4 shadow-xs">
    <div className="flex flex-wrap items-baseline justify-between gap-2">
      <span className="min-w-0 font-mono text-sm font-medium [overflow-wrap:anywhere]">{queue.name}</span>
      <span className="text-xs text-muted-foreground"><span className={numeric}>{queue.admitted_workloads}</span> admitted{queue.reserving_workloads != null && <> · <span className={numeric}>{queue.reserving_workloads}</span> reserving</>} · <span className={numeric}>{queue.pending_workloads}</span> pending</span>
    </div>
    {entries.length === 0 && <div className="text-sm text-muted-foreground">No nominal quota</div>}
    <div className="grid gap-x-6 gap-y-3 lg:grid-cols-2">
      {entries.map(({ flavor, name, limit, used }) => {
        const capacity = quantity(limit)
        const usage = used?.trim() ? quantity(used) : NaN
        const validUsage = Number.isFinite(usage) && usage >= 0
        const validCapacity = Boolean(limit.trim()) && Number.isFinite(capacity) && capacity >= 0
        const percent = validCapacity && capacity > 0 && validUsage ? 100 * usage / capacity : undefined
        const label = ({
          cpu: "CPU", "nvidia.com/gpu": "GPUs", "nvidia.com/total-gpumem": "VRAM", "nvidia.com/total-gpucores": "GPU cores",
        } as Record<string, string>)[name] ?? humanize(name)
        const formatResource = (value: string) => name === "cpu" ? formatCPU(value)
          : name === "nvidia.com/total-gpumem" ? formatMemory(quantity(value) * 1024 ** 2)
          : name === "memory" || name === "storage" || name === "ephemeral-storage" || name.startsWith("hugepages-") ? formatMemory(value)
          : number(quantity(value))
        const displayedUsage = validUsage && used != null ? formatResource(used) : "—"
        const displayedLimit = validCapacity ? formatResource(limit) : "—"
        return <div className="grid min-w-0 gap-1.5" key={`${flavor}/${name}`}>
          <div className="flex min-w-0 flex-wrap justify-between gap-1 text-xs [overflow-wrap:anywhere]">
            <span className="min-w-0">{flavor} / {label}</span>
            <span className={numeric}>{displayedUsage} / {displayedLimit}</span>
          </div>
          {percent != null
            ? <Progress value={Math.min(100, percent)} tone={usageTone(percent)} aria-label={`${queue.name} ${flavor} ${label} usage`} aria-valuetext={`${displayedUsage} of ${displayedLimit} nominal quota`} className="h-1.5" />
            : <span className="text-xs text-muted-foreground">{validCapacity && capacity === 0 ? "Zero nominal quota" : "Usage ratio unavailable"}</span>}
        </div>
      })}
    </div>
  </Card>
}

function Connect() {
  const [error, setError] = useState("")
  const origin = window.location.origin
  const snippets = [
    { label: "CLI login", value: `heph login ${origin}` },
    { label: "Agent skills", value: "heph skills install" },
    { label: "heph.yaml", value: `profiles:
  train:
    setup: pip install numpy
    run: python train.py` },
    { label: "Remote MCP", value: `${origin}/mcp` },
  ]

  async function copy(value: string) {
    setError("")
    if (!await copyWithToast(value)) setError("Clipboard access failed. Select the text to copy it manually.")
  }

  return <Collapsible className="rounded-lg border bg-card">
    <CollapsibleTrigger asChild>
      <Button variant="ghost" className="group h-10 w-full justify-start px-3">
        <Terminal className="text-muted-foreground" />Connect<ChevronDown className="ml-auto text-muted-foreground group-data-[state=open]:rotate-180" />
      </Button>
    </CollapsibleTrigger>
    <CollapsibleContent className="space-y-2 p-3 pt-1">
      {snippets.map(({ label, value }) => <div key={label} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 rounded-lg border px-3 py-2 sm:grid-cols-[7rem_minmax(0,1fr)_auto]">
        <span className="col-span-2 text-xs font-medium text-muted-foreground sm:col-span-1">{label}</span>
        <code className="select-all whitespace-pre-wrap text-xs [overflow-wrap:anywhere] sm:text-sm">{value}</code>
        <Button size="icon-sm" variant="ghost" aria-label={`Copy ${label}`} onClick={() => void copy(value)}><Copy /></Button>
      </div>)}
      {error && <ErrorAlert>{error}</ErrorAlert>}
    </CollapsibleContent>
  </Collapsible>
}

const membershipColumn = dataTableColumns<GroupMembership>()
const membershipColumns = [
  membershipColumn.display({ id: "group", header: "Group", meta: { className: "font-medium" },
    cell: ({ row: { original } }) => <GroupName name={original.display_name} id={original.id} /> }),
  membershipColumn.display({ id: "role", header: "Role",
    cell: ({ row: { original } }) => <Badge variant="secondary">{humanize(original.role)}</Badge> }),
  membershipColumn.display({ id: "default", header: "Default",
    cell: ({ row: { original } }) => original.default ? <Badge variant="secondary">Default</Badge> : "—" }),
]

// Memberships lists the caller's groups. The default group is selected on the server, so it
// applies to the CLI and MCP as well.
function Memberships({ scope }: { scope: GroupScope }) {
  const [busy, setBusy] = useState("")
  const [error, setError] = useState("")

  async function setDefault(id: string) {
    setBusy(id)
    setError("")
    try {
      await scope.setDefault(id)
    } catch (err) {
      setError(messageOf(err))
    } finally {
      setBusy("")
    }
  }

  return <Section title="Groups">
    {error && <ErrorAlert>{error}</ErrorAlert>}
    <DataTable columns={membershipColumns} data={scope.memberships} rowId={(membership) => membership.id}
      empty={scope.pending ? "Loading…" : "No groups"}
      actions={{ render: (membership) => <Button size="sm" variant="outline" disabled={membership.default || busy !== ""}
        onClick={() => void setDefault(membership.id)}>Set default</Button> }} />
  </Section>
}

// A workload is blocked while it cannot make progress on its own: it waits to start, failed to
// start, or is held until the group balance recovers.
const blockedStatuses: Record<string, readonly string[]> = {
  job: ["Queued", "Pending"], devpod: ["Queued", "Pending", "Failed"], workflow: ["Pending"],
}

// The DevPod inventory rows carry the lifecycle fields.
type DevPodRow = Pick<DevPodInfo, "name" | "status"> & Partial<Pick<DevPodInfo, "uid" | "stop_reason" | "group">>

type ActiveWorkload = { kind: string; name: string; status: string; stopReason?: string; reason?: string; to: string }

function activeWorkloads(jobs: JobInfo[], devPods: DevPodRow[], workflows: WorkflowInfo[], group?: string) {
  const rows: ActiveWorkload[] = [
    ...jobs.filter((job) => !group || job.group === group).map((job) => ({
      kind: job.kind, name: job.name, status: job.status, reason: job.admission?.message ?? job.admission?.reason,
      to: workloadLink("jobs", job.name, job),
    })),
    ...devPods.filter((pod) => !group || pod.group === group).map((pod) => ({
      kind: "devpod", name: pod.name, status: pod.status, stopReason: pod.stop_reason, to: workloadLink("devpods", pod.name),
    })),
    ...workflows.filter((workflow) => !group || workflow.group === group)
      .map(({ name, status }) => ({ kind: "workflow", name, status, to: workloadLink("workflows", name) })),
  ]
  return {
    running: rows.filter((row) => isWorkflowRunning(row.status)),
    blocked: rows.filter((row) => blockedStatuses[row.kind]?.includes(row.status) || row.stopReason === "billing_hold"),
  }
}

const workloadColumn = dataTableColumns<ActiveWorkload>()
const runningColumns = [
  workloadColumn.display({ id: "name", header: "Name", meta: { className: "w-64 font-medium" },
    cell: ({ row: { original } }) => <Link className="underline underline-offset-4" to={original.to} state={{ fromWorkloadList: true }}>{original.name}</Link> }),
  workloadColumn.display({ id: "type", header: "Type", meta: { className: "w-44" },
    cell: ({ row: { original } }) => workloadTypes[original.kind] ?? original.kind }),
  workloadColumn.display({ id: "status", header: "Status", meta: { className: "w-56" },
    cell: ({ row: { original } }) => <div className="flex flex-wrap gap-1"><Status value={original.status} />{original.stopReason && <Status value={original.stopReason} />}</div> }),
]
const blockedColumns = [...runningColumns,
  workloadColumn.display({ id: "reason", header: "Reason", meta: { className: "whitespace-normal wrap-anywhere" },
    cell: ({ row: { original } }) => original.reason || "—" }),
]

function WorkloadTable({ title, rows, reason }: { title: string; rows: ActiveWorkload[]; reason?: boolean }) {
  return <Section title={title}>
    <DataTable columns={reason ? blockedColumns : runningColumns} data={rows}
      rowId={(row) => `${row.kind}/${row.name}`} empty={`No ${title.toLowerCase()} workloads`} />
  </Section>
}

export function Overview({ group, scope }: PageProps) {
  const client = useQueryClient()
  const quota = useGroupQuery<Quota>("/api/v1/quota", group)
  const billing = useGroupQuery<BillingSummary>("/api/v1/billing/summary", group)
  // The API counts active workloads in this tenant for the selected group.
  const usage = useGroupQuery<{ active_jobs: number; active_devpods: number; active_workflows: number }>("/api/v1/usage", group)
  const active = usage.data ? usage.data.active_jobs + usage.data.active_devpods + usage.data.active_workflows : "—"
  // A workload that runs or waits is still in the cluster, so the live inventories cover them.
  const jobs = useQuery<JobInfo[]>("/api/v1/jobs")
  const devPods = useQuery<DevPodRow[] | null>(devPodsPath, (_, signal) => readDevPodInventory(client, signal),
    { refetchInterval: () => devPodInventoryInterval(client) })
  const workflows = useQuery<WorkflowInfo[] | null>("/api/v1/workflows")
  const lists = [jobs, devPods, workflows]
  const workloads = lists.every((list) => list.data !== undefined)
    ? activeWorkloads(jobs.data ?? [], devPods.data ?? [], workflows.data ?? [], group) : undefined

  return <>
    <MetricCards metrics={[
      { label: "Credit Balance", value: formatCredits(billing.data?.balance_micros, billing.data?.currency, { compact: true }), icon: <Wallet />, to: group ? "/billing" : undefined },
      { label: "Monthly Spend", value: formatCredits(billing.data?.month_spend_micros, billing.data?.currency, { compact: true }), icon: <Coins />, to: group ? "/billing" : undefined },
      { label: "Active Workloads", value: active, icon: <Activity />, to: "/workloads" },
    ]} />
    {([["Billing", billing], ["Usage", usage]] as const).map(([label, query]) =>
      query.error && <QueryState key={label} query={{ ...query, error: `${label}: ${query.error}` }}>{null}</QueryState>)}
    <QueryState query={{ error: lists.find((list) => list.error)?.error, loading: lists.some((list) => list.loading), data: workloads }}>
      {workloads && <>
        <WorkloadTable title="Running" rows={workloads.running} />
        <WorkloadTable title="Blocked" rows={workloads.blocked} reason />
      </>}
    </QueryState>
    <Memberships scope={scope} />
    {group && <Section title="Kueue Quota">
      <QueryState query={quota}>{quota.data && <div className="grid gap-3">
        {!quota.data.local_queue && !quota.data.cluster_queue && <p className="text-sm text-muted-foreground">No queues</p>}
        {quota.data.local_queue && <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm"><span className="text-muted-foreground">Local queue</span><span className={numeric}>{quota.data.local_queue.name}</span></div>}
        {quota.data.cluster_queue && <QueueBars queue={quota.data.cluster_queue} />}
      </div>}</QueryState>
    </Section>}
    <Connect />
  </>
}
