import { Box, Coins, GitBranch, Layers3, ListTodo, Wallet } from "lucide-react"
import { Metric, numeric, QueryState, Section } from "@/components/dashboard"
import { Progress } from "@/components/ui/progress"
import { useQuery } from "@/lib/api"
import { formatCredits, quantity } from "@/lib/format"
import type { BillingSummary, DevPodInfo, JobInfo, MeResponse, QueueInfo, Quota, WorkflowInfo } from "@/lib/types"

export interface PageProps { revision: number; refresh: () => void }

export function QueueBars({ queue }: { queue: QueueInfo }) {
  const entries = Object.entries(queue.nominal_quota ?? {}).flatMap(([flavor, resources]) =>
    Object.entries(resources).map(([name, limit]) => ({ flavor, name, limit, used: queue.usage?.[flavor]?.[name] ?? "0" })))
  return <div className="grid gap-4 rounded-lg border bg-card p-4">
    <div className="flex flex-wrap items-baseline justify-between gap-2">
      <span className="font-mono text-sm font-medium">{queue.name}</span>
      <span className="text-xs text-muted-foreground"><span className={numeric}>{queue.admitted_workloads}</span> admitted{queue.reserving_workloads != null && <> · <span className={numeric}>{queue.reserving_workloads}</span> reserving</>} · <span className={numeric}>{queue.pending_workloads}</span> pending</span>
    </div>
    {entries.length === 0 && <div className="text-sm text-muted-foreground">No nominal quota</div>}
    <div className="grid gap-x-6 gap-y-3 lg:grid-cols-2">
      {entries.map(({ flavor, name, limit, used }) => {
        const capacity = quantity(limit)
        const usage = quantity(used)
        const percent = capacity > 0 && Number.isFinite(usage) ? Math.min(100, Math.max(0, 100 * usage / capacity)) : 0
        return <div className="grid gap-1.5" key={`${flavor}/${name}`}>
          <div className="flex flex-wrap justify-between gap-1 text-xs"><span>{flavor} / {name}</span><span className={numeric}>{used} / {limit}</span></div>
          <Progress value={percent} aria-label={`${queue.name} ${flavor} ${name} usage`} className="h-1.5" />
        </div>
      })}
    </div>
  </div>
}

const activeStates = new Set(["queued", "pending", "running"])

export function Overview({ revision, me }: PageProps & { me: MeResponse }) {
  const quota = useQuery<Quota>("/api/v1/quota", revision)
  const billing = useQuery<BillingSummary>("/api/v1/billing/summary", revision)
  const jobs = useQuery<JobInfo[] | null>("/api/v1/jobs", revision)
  const devpods = useQuery<DevPodInfo[] | null>("/api/v1/devpods", revision)
  const workflows = useQuery<WorkflowInfo[] | null>("/api/v1/workflows", revision)

  function active(items?: { status: string }[] | null) {
    return items === undefined ? "—" : (items ?? []).filter((item) => activeStates.has(item.status.toLowerCase())).length
  }

  return <>
    <div className="grid grid-cols-2 gap-3 lg:grid-cols-3 xl:grid-cols-6">
      <Metric label="Namespace" value={me.namespace || "—"} icon={<Layers3 />} />
      <Metric label="Credit balance" value={formatCredits(billing.data?.balance_micros ?? me.balance_micros, billing.data?.currency)} icon={<Wallet />} />
      <Metric label="Monthly spend" value={formatCredits(billing.data?.month_spend_micros, billing.data?.currency)} icon={<Coins />} />
      <Metric label="Active jobs" value={active(jobs.data)} icon={<ListTodo />} />
      <Metric label="Active DevPods" value={active(devpods.data)} icon={<Box />} />
      <Metric label="Active workflows" value={active(workflows.data)} icon={<GitBranch />} />
    </div>
    {([["Billing", billing], ["Jobs", jobs], ["DevPods", devpods], ["Workflows", workflows]] as const).map(([label, query]) =>
      query.error && <QueryState key={label} query={{ ...query, error: `${label}: ${query.error}` }}>{null}</QueryState>)}
    <Section title="Kueue quota">
      <QueryState query={quota}>{quota.data && <div className="grid gap-3">
        {quota.data.local_queue && <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm"><span className="text-muted-foreground">Local queue</span><span className={numeric}>{quota.data.local_queue.name}</span></div>}
        {quota.data.cluster_queue && <QueueBars queue={quota.data.cluster_queue} />}
      </div>}</QueryState>
    </Section>
  </>
}
