import { lazy, Suspense, useState } from "react"
import { Download } from "lucide-react"
import { numeric, pageSize, QueryState, Section, Status } from "@/components/dashboard"
import { DataTable, dataTableColumns } from "@/components/data-table"
import { Button } from "@/components/ui/button"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { get, useGroupQuery, withGroup } from "@/lib/api"
import { formatCredits, formatDate, humanize, number } from "@/lib/format"
import type { BillingSummary, DailyBillingUsage, LedgerEntry, Page } from "@/lib/types"
import type { PageProps } from "./overview"
import type { DailyUsage } from "./billing-usage-chart"

export function ExportCSV({ href }: { href: string }) {
  return <Button asChild size="sm" variant="outline"><a href={href} download><Download />Export CSV</a></Button>
}

const usagePath = "/api/v1/billing/usage"
const dayMilliseconds = 24 * 60 * 60 * 1000
const DailyUsageChart = lazy(() => import("./billing-usage-chart"))
const usageColumn = dataTableColumns<NonNullable<BillingSummary["breakdown"]>[number] & { currency: string }>()
const usageColumns = usageColumn.columns([
  usageColumn.accessor("flavor", { header: "Flavor" }),
  usageColumn.accessor("kind", { header: "Kind" }),
  usageColumn.accessor("cpu_core_hours", { header: "CPU core-hours", cell: ({ getValue }) => number(getValue()), meta: { align: "right" } }),
  usageColumn.accessor("memory_gib_hours", { header: "Memory GiB-hours", cell: ({ getValue }) => number(getValue()), meta: { align: "right" } }),
  usageColumn.accessor("gpu_hours", { header: "GPU-hours", cell: ({ getValue }) => number(getValue()), meta: { align: "right" } }),
  usageColumn.accessor("cost_micros", { header: "Cost", cell: ({ getValue, row }) => formatCredits(getValue(), row.original.currency), meta: { align: "right" } }),
])

const ledgerColumn = dataTableColumns<LedgerEntry & { currency?: string }>()
const ledgerColumns = ledgerColumn.columns([
  ledgerColumn.accessor("created_at", { header: "Date", cell: ({ getValue }) => formatDate(getValue()), meta: { className: numeric } }),
  ledgerColumn.accessor("entry_type", { header: "Type", cell: ({ getValue }) => humanize(getValue()) }),
  ledgerColumn.accessor("username", { header: "Member", cell: ({ getValue }) => getValue()?.trim() || "—" }),
  ledgerColumn.accessor("amount_micros", { header: "Amount", cell: ({ getValue, row }) => formatCredits(getValue(), row.original.currency), meta: { align: "right" } }),
  ledgerColumn.accessor("balance_after_micros", { header: "Balance after", cell: ({ getValue, row }) => formatCredits(getValue(), row.original.currency), meta: { align: "right" } }),
  ledgerColumn.accessor("note", { header: "Note", cell: ({ getValue }) => getValue() || "—", meta: { className: "max-w-96 whitespace-normal" } }),
])

async function getDailyUsage(path: string, signal: AbortSignal) {
  const { daily = [] } = await get<DailyBillingUsage>(path, signal)
  if (!daily.length) return []

  const totals = new Map(daily.map((point) => [Date.parse(point.day), point]))
  const dailyUsage: DailyUsage[] = []
  const lastDay = Date.parse(daily[daily.length - 1].day)
  for (let day = Date.parse(daily[0].day); day <= lastDay; day += dayMilliseconds) {
    const total = totals.get(day)
    dailyUsage.push({ day, costMicros: total?.cost_micros ?? 0, gpuHours: total?.gpu_hours ?? 0 })
  }
  return dailyUsage
}

export function Billing({ group }: PageProps) {
  const summary = useGroupQuery<BillingSummary>("/api/v1/billing/summary", group)
  const usage = useGroupQuery(`${usagePath}?aggregate=daily`, group, getDailyUsage)
  const [offset, setOffset] = useState(0)
  const ledger = useGroupQuery<Page<LedgerEntry>>(`/api/v1/billing/ledger?limit=${pageSize}&offset=${offset}`, group)
  const data = summary.data
  const credits = (micros?: number) => formatCredits(micros, data?.currency)
  const compactCredits = (micros?: number) => formatCredits(micros, data?.currency, { compact: true })
  const gpuHours = usage.data?.reduce((total, day) => total + day.gpuHours, 0)
  const [metric, setMetric] = useState("costMicros")
  const spend = metric === "costMicros"
  return <>
    <QueryState query={summary}>
      <div className="@container">
        <dl className="grid grid-cols-2 gap-3 @4xl:grid-cols-4">
          {[
            { label: "Group Balance", value: compactCredits(data?.balance_micros), detail: data?.display_name },
            { label: "Monthly Spend", value: compactCredits(data?.month_spend_micros) },
            { label: "GPU Hours", value: gpuHours === undefined ? "—" : `${number(gpuHours)} h` },
            { label: "Billing Mode", value: data?.mode ? humanize(data.mode) : "—", detail: <Status value={data?.billing_state} /> },
          ].map(({ label, value, detail }) => <div key={label} className="min-w-0 space-y-1 rounded-lg border bg-card p-4">
            <dt className="text-xs font-medium text-muted-foreground">{label}</dt>
            <dd className="font-mono text-2xl font-semibold tabular-nums [overflow-wrap:anywhere]">{value}</dd>
            {detail && <dd className="break-words text-xs text-muted-foreground">{detail}</dd>}
          </div>)}
        </dl>
      </div>
    </QueryState>
    <Tabs value={metric} onValueChange={setMetric} className="min-w-0 rounded-lg border bg-card p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-sm font-semibold">Daily Usage This Month (UTC)</h2>
        <TabsList aria-label="Usage metric">
          <TabsTrigger value="costMicros">Spend</TabsTrigger>
          <TabsTrigger value="gpuHours">GPU-h</TabsTrigger>
        </TabsList>
      </div>
      <TabsContent value={metric}>
        <QueryState query={usage}>
          {usage.data?.length ? <Suspense fallback={<div role="status" className="h-56 animate-pulse rounded-md bg-muted" aria-label="Loading daily usage" />}>
            <DailyUsageChart key={metric} title={spend ? "Daily spend" : "Daily GPU-hours"} data={usage.data}
              metric={spend ? "costMicros" : "gpuHours"} color={spend ? "var(--chart-1)" : "var(--chart-2)"}
              formatTick={spend ? compactCredits : number}
              formatValue={spend ? credits : (value) => `${number(value)} GPU-h`} />
          </Suspense> : <p className="py-5 text-sm text-muted-foreground">No daily usage this month.</p>}
        </QueryState>
      </TabsContent>
    </Tabs>
    <Section title="Usage breakdown" actions={<ExportCSV href={withGroup(`${usagePath}?format=csv`, group)} />}>
      <QueryState query={summary}>
        <DataTable columns={usageColumns} data={data?.breakdown?.map((entry) => ({ ...entry, currency: data.currency }))} empty="No metered usage" />
      </QueryState>
    </Section>
    <Section title="Ledger">
      <QueryState query={ledger}>
        <DataTable columns={ledgerColumns} data={ledger.data?.entries?.map((entry) => ({ ...entry, currency: data?.currency }))}
          empty="No ledger entries" pageSize={pageSize}
          page={{ index: offset / pageSize, total: ledger.data?.total ?? 0, onChange: (page) => setOffset(page * pageSize) }} />
      </QueryState>
    </Section>
  </>
}
