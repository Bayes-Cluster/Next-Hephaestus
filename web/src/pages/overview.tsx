import { useState } from "react"
import { Activity, Check, Coins, Copy, Layers3, Wallet } from "lucide-react"
import { ErrorAlert, MetricCards, numeric, QueryState, Section } from "@/components/dashboard"
import { UserAvatar } from "@/components/user-avatar"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader } from "@/components/ui/card"
import { Progress } from "@/components/ui/progress"
import { useQuery } from "@/lib/api"
import { formatCredits, quantity } from "@/lib/format"
import type { BillingSummary, DevPodInfo, JobInfo, MeResponse, QueueInfo, Quota, WorkflowInfo } from "@/lib/types"

export interface PageProps { revision: number; refresh: () => void }

export function QueueBars({ queue }: { queue: QueueInfo }) {
  const entries = Object.entries(queue.nominal_quota ?? {}).flatMap(([flavor, resources]) =>
    Object.entries(resources).map(([name, limit]) => ({ flavor, name, limit, used: queue.usage?.[flavor]?.[name] ?? "0" })))
  return <Card className="gap-4 rounded-lg p-4 shadow-xs">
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
  </Card>
}

const activeStates = new Set(["queued", "pending", "running"])

function copyOnHTTP(value: string) {
  const active = document.activeElement
  const input = document.createElement("textarea")
  input.value = value
  input.readOnly = true
  input.className = "fixed opacity-0"
  document.body.append(input)
  try {
    input.select()
    return document.execCommand("copy")
  } finally {
    input.remove()
    if (active instanceof HTMLElement) active.focus()
  }
}

function Connect() {
  const [copied, setCopied] = useState("")
  const [error, setError] = useState("")
  const origin = window.location.origin
  const snippets = [
    { label: "CLI login", value: `heph login ${origin}` },
    { label: "Agent skills", value: "heph skills install" },
    { label: "Remote MCP", value: `${origin}/mcp` },
  ]

  async function copy(label: string, value: string) {
    setCopied("")
    setError("")
    try {
      if (navigator.clipboard?.writeText) await navigator.clipboard.writeText(value)
      else if (!copyOnHTTP(value)) throw new Error("Copy unavailable")
      setCopied(label)
    } catch {
      setError("Clipboard access failed. Select the text to copy it manually.")
    }
  }

  return <Card className="gap-3 py-4 shadow-xs">
    <CardHeader className="px-4"><h2 className="text-base font-semibold">Connect</h2></CardHeader>
    <CardContent className="space-y-2 px-4">
      {snippets.map(({ label, value }) => <div key={label} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 rounded-lg border px-3 py-2 sm:grid-cols-[7rem_minmax(0,1fr)_auto]">
        <span className="col-span-2 text-xs font-medium text-muted-foreground sm:col-span-1">{label}</span>
        <code className="select-all text-xs [overflow-wrap:anywhere] sm:text-sm">{value}</code>
        <Button size="icon-sm" variant="ghost" aria-label={`Copy ${label}`} title={copied === label ? "Copied" : "Copy"} onClick={() => void copy(label, value)}>
          {copied === label ? <Check /> : <Copy />}
        </Button>
      </div>)}
      <span role="status" className="sr-only">{copied && `${copied} copied`}</span>
      {error && <ErrorAlert>{error}</ErrorAlert>}
    </CardContent>
  </Card>
}

export function Account({ revision, me }: PageProps & { me: MeResponse }) {
  const quota = useQuery<Quota>("/api/v1/quota", revision)
  const billing = useQuery<BillingSummary>("/api/v1/billing/summary", revision)
  const jobs = useQuery<JobInfo[] | null>("/api/v1/jobs", revision)
  const devpods = useQuery<DevPodInfo[] | null>("/api/v1/devpods", revision)
  const workflows = useQuery<WorkflowInfo[] | null>("/api/v1/workflows", revision)

  const workloads: ({ status: string }[] | null | undefined)[] = [jobs.data, devpods.data, workflows.data]
  const active = workloads.some((items) => items === undefined) ? "—"
    : workloads.flatMap((items) => items ?? []).filter((item) => activeStates.has(item.status.toLowerCase())).length

  return <>
    <div className="flex min-w-0 items-center gap-3">
      <UserAvatar account={me} className="size-12" />
      <div className="min-w-0">
        <h2 className="truncate font-semibold">{me.username}</h2>
        {me.email && <p className="truncate text-sm text-muted-foreground">{me.email}</p>}
      </div>
    </div>
    <MetricCards metrics={[
      { label: "Namespace", value: me.namespace || "—", icon: <Layers3 /> },
      { label: "Credit Balance", value: formatCredits(billing.data?.balance_micros ?? me.balance_micros, billing.data?.currency), icon: <Wallet /> },
      { label: "Monthly Spend", value: formatCredits(billing.data?.month_spend_micros, billing.data?.currency), icon: <Coins /> },
      { label: "Active Workloads", value: active, icon: <Activity /> },
    ]} />
    {([["Billing", billing], ["Jobs", jobs], ["DevPods", devpods], ["Workflows", workflows]] as const).map(([label, query]) =>
      query.error && <QueryState key={label} query={{ ...query, error: `${label}: ${query.error}` }}>{null}</QueryState>)}
    <Connect />
    <Section title="Kueue Quota">
      <QueryState query={quota}>{quota.data && <div className="grid gap-3">
        {quota.data.local_queue && <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm"><span className="text-muted-foreground">Local queue</span><span className={numeric}>{quota.data.local_queue.name}</span></div>}
        {quota.data.cluster_queue && <QueueBars queue={quota.data.cluster_queue} />}
      </div>}</QueryState>
    </Section>
  </>
}
