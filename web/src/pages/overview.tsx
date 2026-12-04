import { useState } from "react"
import { Activity, Check, ChevronDown, Coins, Copy, Layers3, Terminal, Wallet } from "lucide-react"
import { ErrorAlert, GridTable, GroupName, MetricCards, numeric, QueryState, Section, Status } from "@/components/dashboard"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card } from "@/components/ui/card"
import { Progress } from "@/components/ui/progress"
import { TableCell, TableRow } from "@/components/ui/table"
import { messageOf, useGroupQuery } from "@/lib/api"
import { copyText } from "@/lib/clipboard"
import { formatCredits, quantity } from "@/lib/format"
import type { GroupScope } from "@/lib/groups"
import type { BillingSummary, MeResponse, QueueInfo, Quota } from "@/lib/types"

export interface PageProps {
  me: MeResponse
  refresh: () => void
  /** The group the dashboard acts under. A user without a group gets none. */
  group?: string
  scope: GroupScope
}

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

function Connect() {
  const [copied, setCopied] = useState("")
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

  async function copy(label: string, value: string) {
    setCopied("")
    setError("")
    try {
      await copyText(value)
      setCopied(label)
    } catch {
      setError("Clipboard access failed. Select the text to copy it manually.")
    }
  }

  return <details className="group rounded-lg border bg-card">
    <summary className="flex min-h-10 cursor-pointer list-none items-center gap-2 rounded-lg px-3 text-sm font-medium outline-none hover:bg-muted/50 focus-visible:ring-2 focus-visible:ring-ring [&::-webkit-details-marker]:hidden">
      <Terminal className="size-4 text-muted-foreground" />Connect<ChevronDown className="ml-auto size-4 text-muted-foreground group-open:rotate-180" />
    </summary>
    <div className="space-y-2 p-3 pt-1">
      {snippets.map(({ label, value }) => <div key={label} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 rounded-lg border px-3 py-2 sm:grid-cols-[7rem_minmax(0,1fr)_auto]">
        <span className="col-span-2 text-xs font-medium text-muted-foreground sm:col-span-1">{label}</span>
        <code className="select-all whitespace-pre-wrap text-xs [overflow-wrap:anywhere] sm:text-sm">{value}</code>
        <Button size="icon-sm" variant="ghost" aria-label={`Copy ${label}`} title={copied === label ? "Copied" : "Copy"} onClick={() => void copy(label, value)}>
          {copied === label ? <Check /> : <Copy />}
        </Button>
      </div>)}
      <span role="status" className="sr-only">{copied && `${copied} copied`}</span>
      {error && <ErrorAlert>{error}</ErrorAlert>}
    </div>
  </details>
}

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
    <GridTable columns={["Group", "Role", "Default", "Actions"]} empty={scope.pending ? "Loading…" : "No groups"}>
      {scope.memberships.map((membership) => <TableRow key={membership.id}>
        <TableCell className="font-medium"><GroupName name={membership.display_name} id={membership.id} /></TableCell>
        <TableCell><Status value={membership.role} /></TableCell>
        <TableCell>{membership.default ? <Badge variant="secondary">Default</Badge> : "—"}</TableCell>
        <TableCell className="text-right"><Button size="sm" variant="outline" disabled={membership.default || busy !== ""}
          onClick={() => void setDefault(membership.id)}>Set default</Button></TableCell>
      </TableRow>)}
    </GridTable>
  </Section>
}

export function Overview({ me, group, scope }: PageProps) {
  const quota = useGroupQuery<Quota>("/api/v1/quota", group)
  const billing = useGroupQuery<BillingSummary>("/api/v1/billing/summary", group)
  // The API counts active workloads in this tenant for the selected group.
  const usage = useGroupQuery<{ active_jobs: number; active_devpods: number; active_workflows: number }>("/api/v1/usage", group)
  const active = usage.data ? usage.data.active_jobs + usage.data.active_devpods + usage.data.active_workflows : "—"

  return <>
    <MetricCards metrics={[
      { label: "Namespace", value: me.namespace || "—", icon: <Layers3 /> },
      { label: "Credit Balance", value: formatCredits(billing.data?.balance_micros, billing.data?.currency), icon: <Wallet /> },
      { label: "Monthly Spend", value: formatCredits(billing.data?.month_spend_micros, billing.data?.currency), icon: <Coins /> },
      { label: "Active Workloads", value: active, icon: <Activity />, to: "/workloads" },
    ]} />
    {([["Billing", billing], ["Usage", usage]] as const).map(([label, query]) =>
      query.error && <QueryState key={label} query={{ ...query, error: `${label}: ${query.error}` }}>{null}</QueryState>)}
    <Memberships scope={scope} />
    {group && <Section title="Kueue Quota">
      <QueryState query={quota}>{quota.data && <div className="grid gap-3">
        {quota.data.local_queue && <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm"><span className="text-muted-foreground">Local queue</span><span className={numeric}>{quota.data.local_queue.name}</span></div>}
        {quota.data.cluster_queue && <QueueBars queue={quota.data.cluster_queue} />}
      </div>}</QueryState>
    </Section>}
    <Connect />
  </>
}
