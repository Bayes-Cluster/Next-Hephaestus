import { lazy, Suspense, useState } from "react"
import { CircleDollarSign, Coins, Download, Gauge, Pencil, Wallet } from "lucide-react"
import { Choice, FormDialog, formText, GroupName, MetricCards, numeric, pageSize, QueryState, Section, Status, TextField } from "@/components/dashboard"
import { DataTable, dataTableColumns } from "@/components/data-table"
import { Button } from "@/components/ui/button"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { get, mutate, useGroupQuery, useQuery, withGroup } from "@/lib/api"
import { isLegacyGroupId } from "@/lib/groups"
import { amountInput, formatCredits, formatDate, humanize, maxMicros, number, parseAmount, parseCredits } from "@/lib/format"
import type { AdminBilling, BillingSummary, DailyBillingUsage, LedgerEntry, Page } from "@/lib/types"
import type { PageProps } from "./overview"
import type { DailyUsage } from "./billing-usage-chart"

function ExportCSV({ href }: { href: string }) {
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

const entryTypes = ["grant", "topup", "adjustment", "refund"]
const rateLabels = {
  cpu_core_hour_micros: "CPU core-hour",
  memory_gib_hour_micros: "Memory GiB-hour",
  gpu_hour_micros: "GPU-hour",
  storage_gib_day_micros: "Storage GiB-day",
} as const
type RateField = keyof typeof rateLabels
type RateVersion = Record<RateField, number> & {
  version: number
  currency: string
  created_at: string
  flavor_rates: Record<string, number | null> | null
}
const rateFields = Object.keys(rateLabels) as RateField[]

const rateColumn = dataTableColumns<{ unit: string; rate: string }>()
const rateColumns = rateColumn.columns([
  rateColumn.accessor("unit", { header: "Unit" }),
  rateColumn.accessor("rate", { header: "Rate", meta: { align: "right", className: numeric } }),
])

const historyColumn = dataTableColumns<RateVersion>()
const historyColumns = historyColumn.columns([
  historyColumn.accessor("version", { header: "Version", meta: { className: numeric } }),
  historyColumn.accessor("created_at", { header: "Date", cell: ({ getValue }) => formatDate(getValue()), meta: { className: numeric } }),
  ...rateFields.map((key) => historyColumn.accessor(key, {
    header: rateLabels[key], meta: { align: "right", className: numeric },
    cell: ({ row, getValue }) => formatCredits(getValue(), row.original.currency),
  })),
  historyColumn.display({ id: "flavor_rates", header: "Flavor rates / hour", cell: ({ row }) => {
    const { flavor_rates, currency } = row.original
    const rates = Object.entries(flavor_rates ?? {}).flatMap(([name, micros]) =>
      micros === null ? [] : <div key={name}>{name} <span className={numeric}>{formatCredits(micros, currency)}</span></div>,
    )
    return rates.length ? rates : "—"
  } }),
])

const groupColumn = dataTableColumns<NonNullable<AdminBilling["groups"]>[number] & { currency: string }>()

// A label spells a group by its display name and the ID that addresses it; internal legacy- IDs
// from the billing upgrade stay out of the interface.
type BillingGroup = Pick<NonNullable<AdminBilling["groups"]>[number], "display_name" | "group_id">
const groupLabel = (group: BillingGroup) => isLegacyGroupId(group.group_id) ? group.display_name : `${group.display_name} (${group.group_id})`
const groupColumns = groupColumn.columns([
  groupColumn.accessor("display_name", {
    header: "Group", meta: { className: "font-medium" },
    cell: ({ row, getValue }) => <GroupName name={getValue()} id={row.original.group_id} />,
  }),
  groupColumn.accessor("billing_state", { header: "Billing state", cell: ({ getValue }) => <Status value={getValue()} /> }),
  ...([
    ["balance_micros", "Balance"], ["topup_micros", "Top-ups"],
    ["month_spend_micros", "Monthly spend"], ["total_spend_micros", "Total spend"],
  ] as const).map(([key, header]) => groupColumn.accessor(key, {
    header, meta: { align: "right", className: numeric },
    cell: ({ row, getValue }) => formatCredits(getValue(), row.original.currency),
  })),
])

function EditRates({ current, onClose, refresh }: { current: RateVersion; onClose: () => void; refresh: () => void }) {
  return <FormDialog title="Update rate card" description="Save a new rate version." submit="Publish rates" onClose={onClose}
    onSubmit={async (form) => {
      // A rate saved above maxMicros arrives from the browser rounded. Publishing it as shown
      // would round it for good, so it has to be entered again.
      if (rateFields.some((key) => current[key] > maxMicros && formText(form, key) === amountInput(current[key]))) {
        throw new Error(`A saved rate is larger than ${amountInput(maxMicros)}, the largest the console keeps exact. Enter it again to publish.`)
      }
      // A rate is typed as a decimal amount and sent as integer micros, exactly as it is kept.
      const rates = Object.fromEntries(rateFields.map((key) => {
        const micros = parseAmount(formText(form, key))
        if (micros === null) throw new Error("Enter each rate as a non-negative amount with at most six decimal places.")
        return [key, micros]
      }))
      await mutate("/api/v1/admin/billing/rates", "PUT", { ...rates, currency: formText(form, "currency") })
      refresh()
    }}>
    <TextField label="Currency" name="currency" required pattern="[A-Z]{3}" defaultValue={current.currency} />
    {rateFields.map((key) => <TextField key={key} label={`${rateLabels[key]} (${current.currency}/${key === "storage_gib_day_micros" ? "day" : "h"})`} name={key} inputMode="decimal" required
      defaultValue={amountInput(current[key])} />)}
  </FormDialog>
}

function CreditDialog({ selected, groups, currency, onClose, refresh }: {
  selected: string; groups: { value: string; label: string }[]; currency?: string; onClose: () => void; refresh: () => void
}) {
  const [group, setGroup] = useState(selected)
  const [type, setType] = useState("grant")
  return <FormDialog title="Grant / Top Up Credits" description="Record a group ledger entry." submit="Apply credits" onClose={onClose}
    onSubmit={async (form) => {
      const amount = parseCredits(formText(form, "amount"))
      if (!group) throw new Error("Select a group.")
      if (amount === null || amount === 0 || (amount < 0 && type !== "adjustment")) throw new Error("Enter a valid amount with up to six decimal places. Only adjustments can be negative.")
      await mutate("/api/v1/admin/billing/credits", "POST", { group_id: group, entry_type: type, amount_micros: amount, note: formText(form, "note") })
      refresh()
    }}>
    <Choice label="Group" value={group} options={groups} onChange={setGroup} />
    <Choice label="Entry type" value={type} options={entryTypes.map((item) => ({ value: item, label: item === "topup" ? "Top up" : humanize(item) }))} onChange={setType} />
    <TextField label={`Amount (${currency || "credits"})`} name="amount" inputMode="decimal" required />
    <TextField label="Note" name="note" />
  </FormDialog>
}

export function BillingAdmin({ refresh }: PageProps) {
  const summary = useQuery<AdminBilling>("/api/v1/admin/billing/summary")
  const rates = useQuery<{ current: RateVersion; history: RateVersion[] | null }>("/api/v1/admin/billing/rates")
  const [selected, setSelected] = useState<string>()
  const [editingRates, setEditingRates] = useState(false)
  const data = summary.data
  const groups = data?.groups ?? []
  // Groups may share a display name, so the ID tells the options apart; internal legacy- IDs
  // stay out of the interface and the option value keeps addressing the group.
  const options = groups.map((group) => ({ value: group.group_id, label: groupLabel(group) }))
  const rateCard = rates.data?.current
  const rateHistory = rates.data?.history ?? []
  return <>
    <div className="flex flex-wrap justify-end gap-2">
        <ExportCSV href="/api/v1/admin/billing/summary?format=csv" />
        <Button size="sm" disabled={!options.length} onClick={() => setSelected("")}><Coins />Grant / Top Up Credits</Button>
    </div>
    <QueryState query={summary}>
      <MetricCards metrics={[
        { label: "Total balance", value: formatCredits(data?.total_balance_micros, data?.currency, { compact: true }), icon: <Wallet /> },
        { label: "Monthly spend", value: formatCredits(data?.month_spend_micros, data?.currency, { compact: true }), icon: <Coins /> },
        { label: "Total spend", value: formatCredits(data?.total_spend_micros, data?.currency, { compact: true }), icon: <CircleDollarSign /> },
        { label: "Mode", value: data?.mode ? humanize(data.mode) : "—", icon: <Gauge /> },
      ]} />
      <Section title={rateCard?.version ? `Rate card · Version ${rateCard.version}` : "Rate card"}
        actions={rateCard && <Button size="sm" variant="outline" onClick={() => setEditingRates(true)}><Pencil />Edit rates</Button>}>
        <QueryState query={rates}>
          <DataTable columns={rateColumns} enableSorting={false} empty="No rates configured"
            data={rateCard && rateFields.map((key) => ({ unit: rateLabels[key], rate: formatCredits(rateCard[key], rateCard.currency) }))} />
          <Section title="Rate history">
            <DataTable columns={historyColumns} data={rateHistory} enableSorting={false} empty="No rate history" />
          </Section>
        </QueryState>
      </Section>
      <Section title="Group balances">
        <DataTable columns={groupColumns} data={data?.groups?.map((group) => ({ ...group, currency: data.currency }))}
          enableSorting={false} empty="No group balances" rowId={(group) => group.group_id}
          actions={{ render: (group) => <Button variant="outline" size="sm"
            aria-label={`Grant credits to ${groupLabel(group)}`}
            onClick={() => setSelected(group.group_id)}>Grant credits</Button> }} />
      </Section>
    </QueryState>
    {selected !== undefined && <CreditDialog selected={selected} groups={options} currency={data?.currency} onClose={() => setSelected(undefined)} refresh={refresh} />}
    {editingRates && rateCard && <EditRates current={rateCard} onClose={() => setEditingRates(false)} refresh={refresh} />}
  </>
}
