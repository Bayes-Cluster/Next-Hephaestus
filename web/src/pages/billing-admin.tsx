import { useState } from "react"
import { CircleDollarSign, Coins, Gauge, Pencil, Wallet } from "lucide-react"
import { Choice, FormDialog, formText, GroupName, MetricCards, numeric, QueryState, Section, Status, TextField } from "@/components/dashboard"
import { DataTable, dataTableColumns } from "@/components/data-table"
import { Button } from "@/components/ui/button"
import { mutate, useQuery } from "@/lib/api"
import { isLegacyGroupId } from "@/lib/groups"
import { amountInput, formatCredits, formatDate, humanize, maxMicros, number, parseAmount, parseCredits } from "@/lib/format"
import type { AdminBilling } from "@/lib/types"
import type { PageProps } from "./overview"
import { ExportCSV } from "./billing"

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
