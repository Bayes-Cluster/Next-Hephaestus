import { lazy, Suspense, useState } from "react"
import { CircleDollarSign, Coins, Download, Gauge, Pencil, Wallet } from "lucide-react"
import { Choice, FormDialog, formText, GridTable, GroupName, MetricCards, numeric, pageSize, Pagination, QueryState, Section, Status, TextField } from "@/components/dashboard"
import { Alert, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Progress } from "@/components/ui/progress"
import { TableCell, TableRow } from "@/components/ui/table"
import { get, mutate, useGroupQuery, useQuery, withGroup } from "@/lib/api"
import { amountInput, date, formatCredits, humanize, maxMicros, number, parseAmount, parseCredits } from "@/lib/format"
import type { AdminBilling, BillingSummary, DailyBillingUsage, LedgerEntry, Page } from "@/lib/types"
import type { PageProps } from "./overview"
import type { DailyUsage } from "./billing-usage-chart"

function ExportCSV({ href }: { href: string }) {
  return <Button asChild size="sm" variant="outline"><a href={href} download><Download />Export CSV</a></Button>
}

const usagePath = "/api/v1/billing/usage"
const dayMilliseconds = 24 * 60 * 60 * 1000
const DailyUsageChart = lazy(() => import("./billing-usage-chart"))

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
  const costs = [...(data?.breakdown ?? [])]
    .filter(({ cost_micros }) => Number.isFinite(cost_micros) && cost_micros >= 0)
    .sort((a, b) => b.cost_micros - a.cost_micros)
  const maxCost = costs[0]?.cost_micros ?? 0
  return <>
    <QueryState query={summary}>
      <MetricCards metrics={[
        { label: "Credit Balance", value: formatCredits(data?.balance_micros, data?.currency, { compact: true }), icon: <Wallet /> },
        { label: "Monthly Spend", value: formatCredits(data?.month_spend_micros, data?.currency, { compact: true }), icon: <Coins /> },
      ]} />
      <Alert>
        <Gauge />
        <AlertTitle className="flex flex-wrap items-center gap-2">Billing mode <Status value={data?.mode} /><Status value={data?.billing_state} />
          {data?.group_id && <span className="ml-auto flex items-center gap-2 text-xs text-muted-foreground">
            <span>{data.display_name}</span><span className="font-mono">{data.group_id}</span>
          </span>}
        </AlertTitle>
      </Alert>
    </QueryState>
    <Section title="Usage this month (UTC)">
      <QueryState query={usage}>
        {usage.data?.length ? <Suspense fallback={<p role="status" className="py-5 text-sm text-muted-foreground">Loading…</p>}>
          <div className="@container">
            <div className="grid gap-3 @3xl:grid-cols-2">
              <DailyUsageChart title="Daily spend" data={usage.data} metric="costMicros" color="var(--chart-1)" formatValue={credits} />
              <DailyUsageChart title="Daily GPU-hours" data={usage.data} metric="gpuHours" color="var(--chart-2)" formatValue={number} />
            </div>
          </div>
        </Suspense> : <p className="rounded-lg border px-4 py-5 text-sm text-muted-foreground">No daily usage this month.</p>}
      </QueryState>
    </Section>
    <Section title="Usage breakdown" actions={<ExportCSV href={withGroup(`${usagePath}?format=csv`, group)} />}>
      {costs.length > 0 && <ul aria-label="Cost by flavor and kind" className="grid gap-3">
        {costs.map(({ flavor, kind, cost_micros }) => <li key={`${flavor}/${kind}`} className="min-w-0 space-y-1.5">
          <div className="flex flex-wrap justify-between gap-x-3 text-sm [overflow-wrap:anywhere]">
            <span className="min-w-0">{flavor} · {kind}</span>
            <span className={numeric}>{credits(cost_micros)}</span>
          </div>
          <Progress aria-hidden="true" value={maxCost > 0 ? 100 * cost_micros / maxCost : 0} />
        </li>)}
      </ul>}
      {data && <GridTable columns={["Flavor", "Kind", "CPU core-hours", "Memory GiB-hours", "GPU-hours", "Cost"]} empty="No metered usage">
          {data?.breakdown?.length ? data.breakdown.map((entry) => <TableRow key={`${entry.flavor}/${entry.kind}`}>
            <TableCell>{entry.flavor}</TableCell><TableCell>{entry.kind}</TableCell>
            <TableCell className={numeric}>{number(entry.cpu_core_hours)}</TableCell><TableCell className={numeric}>{number(entry.memory_gib_hours)}</TableCell>
            <TableCell className={numeric}>{number(entry.gpu_hours)}</TableCell><TableCell className={numeric}>{credits(entry.cost_micros)}</TableCell>
          </TableRow>) : null}
        </GridTable>}
    </Section>
    <Section title="Ledger">
        <QueryState query={ledger}><GridTable columns={["Date", "Type", "Member", "Amount", "Balance after", "Note"]} empty="No ledger entries">
          {ledger.data?.entries?.length ? ledger.data.entries.map((entry, index) => <TableRow key={entry.id ?? index}>
            <TableCell>{date(entry.created_at)}</TableCell><TableCell>{humanize(entry.entry_type)}</TableCell><TableCell>{entry.tenant_id || "—"}</TableCell>
            <TableCell className={numeric}>{credits(entry.amount_micros)}</TableCell><TableCell className={numeric}>{credits(entry.balance_after_micros)}</TableCell>
            <TableCell className="max-w-96 whitespace-normal">{entry.note || "—"}</TableCell>
          </TableRow>) : null}
        </GridTable><Pagination offset={offset} total={ledger.data?.total ?? 0} onChange={setOffset} /></QueryState>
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
    {rateFields.map((key) => <TextField key={key} label={`${rateLabels[key]} (${current.currency}/h)`} name={key} inputMode="decimal" required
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
  const credits = (micros?: number) => formatCredits(micros, data?.currency)
  const groups = data?.groups ?? []
  // Groups may share a display name, so the ID tells the options apart.
  const options = groups.map((group) => ({ value: group.group_id, label: `${group.display_name} (${group.group_id})` }))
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
          <GridTable columns={["Unit", "Rate"]} empty="No rates configured">
            {rateCard && rateFields.map((key) => <TableRow key={key}><TableCell>{rateLabels[key]}</TableCell><TableCell className={numeric}>{formatCredits(rateCard[key], rateCard.currency)}</TableCell></TableRow>)}
          </GridTable>
          <Section title="Rate history">
            <GridTable columns={["Version", "Date", ...rateFields.map((key) => rateLabels[key]), "Flavor rates / hour"]} empty="No rate history">
              {rateHistory.length ? rateHistory.map((version) => {
                const flavorRates = Object.entries(version.flavor_rates ?? {}).flatMap(([name, micros]) =>
                  micros === null ? [] : <div key={name}>{name} <span className={numeric}>{formatCredits(micros, version.currency)}</span></div>,
                )
                return <TableRow key={version.version}>
                  <TableCell className={numeric}>{version.version}</TableCell>
                  <TableCell>{date(version.created_at)}</TableCell>
                  {rateFields.map((key) => <TableCell key={key} className={numeric}>{formatCredits(version[key], version.currency)}</TableCell>)}
                  <TableCell>{flavorRates.length ? flavorRates : "—"}</TableCell>
                </TableRow>
              }) : null}
            </GridTable>
          </Section>
        </QueryState>
      </Section>
      <Section title="Group balances"><GridTable columns={["Group", "Billing state", "Balance", "Top-ups", "Monthly spend", "Total spend", "Actions"]} empty="No group balances">
        {groups.length ? groups.map((group) => <TableRow key={group.group_id}>
          <TableCell className="font-medium"><GroupName name={group.display_name} id={group.group_id} /></TableCell><TableCell><Status value={group.billing_state} /></TableCell>
          <TableCell className={numeric}>{credits(group.balance_micros)}</TableCell><TableCell className={numeric}>{credits(group.topup_micros)}</TableCell>
          <TableCell className={numeric}>{credits(group.month_spend_micros)}</TableCell><TableCell className={numeric}>{credits(group.total_spend_micros)}</TableCell>
          <TableCell className="text-right"><Button variant="outline" size="sm" aria-label={`Grant credits to ${group.display_name} (${group.group_id})`} onClick={() => setSelected(group.group_id)}>Grant credits</Button></TableCell>
        </TableRow>) : null}
      </GridTable></Section>
    </QueryState>
    {selected !== undefined && <CreditDialog selected={selected} groups={options} currency={data?.currency} onClose={() => setSelected(undefined)} refresh={refresh} />}
    {editingRates && rateCard && <EditRates current={rateCard} onClose={() => setEditingRates(false)} refresh={refresh} />}
  </>
}
