import { useRef, useState, type ReactNode } from "react"
import { MoreHorizontal, Pencil, Plus, Trash2, X } from "lucide-react"
import { Choice, ConfirmDialog, DetailField, DetailSheet, FormDialog, formText, numeric, QuantityField, QueryState, Section, TextField, cpuUnits, memoryUnits, quantityText } from "@/components/dashboard"
import { DataTable, dataTableColumns } from "@/components/data-table"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Sheet } from "@/components/ui/sheet"
import { useSearchParams } from "react-router"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { mutate, resource, useQuery } from "@/lib/api"
import { amountInput, formatCPU, formatCredits, formatMemory, maxMicros, parseAmount, quantity } from "@/lib/format"
import { candidateOptions, useAdminOptions } from "@/lib/options"
import type { AdminBilling, FlavorInfo, ImageInfo } from "@/lib/types"
import type { PageProps } from "./overview"

type CatalogImage = ImageInfo & { devpod_command?: string[] }
type Toleration = { key: string; operator?: string; value?: string; effect?: string; toleration_seconds?: number | null }
type CatalogFlavor = FlavorInfo & {
  hourly_rate_micros?: number
  card_memory_mib?: number
  max_shm_size?: string
  max_scratch_size?: string
  mig_resource?: string
  runtime_class?: string
  node_selector?: Record<string, string>
  tolerations?: Toleration[]
}

const splitList = (value: string) => value.split(",").map((part) => part.trim()).filter(Boolean)
const supportedKinds = "job, devpod, workflow"
const operatorChoices = ["Equal", "Exists"]
const effectChoices = ["NoSchedule", "PreferNoSchedule", "NoExecute"]
// pick keeps a saved choice that the form still offers and falls back for any other.
function pick<T>(choices: readonly T[], value: T | undefined, fallback: T): T {
  return value !== undefined && choices.includes(value) ? value : fallback
}

class CatalogFieldError extends Error {
  constructor(readonly field: string, message: string) {
    super(message)
  }
}

function defaultPorts(form: FormData) {
  const input = formText(form, "default_ports")
  if (!input) return []
  const tokens = input.split(",").map((part) => part.trim())
  const ports = tokens.map(Number)
  if (tokens.some((token) => !/^\d+$/.test(token)) ||
      ports.some((port) => port < 1024 || port > 65535) ||
      new Set(ports).size !== ports.length) {
    throw new CatalogFieldError("default_ports", "Enter unique integers between 1024 and 65535.")
  }
  return ports
}

function jsonField(form: FormData, field: string, fallback: string, valid: (value: unknown) => boolean, message: string) {
  let value: unknown
  try {
    value = JSON.parse(formText(form, field) || fallback)
  } catch {
    throw new CatalogFieldError(field, message)
  }
  if (!valid(value)) throw new CatalogFieldError(field, message)
  return value
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value)
}

function isToleration(value: unknown): value is Toleration {
  return isRecord(value) && typeof value.key === "string"
}

function hourlyPrice(flavor: CatalogFlavor, rates?: AdminBilling["rate_card"]) {
  const override = rates?.flavor_rates?.find((rate) => rate.flavor === flavor.name)?.hourly_rate_micros ?? flavor.hourly_rate_micros
  if (override != null) return override
  if (!rates) return undefined

  const gpu = flavor.gpu ?? 0
  const memory = flavor.gpu_mem_mib ?? 0
  const card = flavor.card_memory_mib ?? 0
  if (gpu && memory && !card && rates.gpu_hour_micros > 0) return undefined
  const fraction = flavor.mig_resource || (!memory && !flavor.gpu_cores) ? gpu
    : gpu * Math.max(card ? memory / card : 0, (flavor.gpu_cores ?? 0) / 100)
  return Math.round(quantity(flavor.cpu) * rates.cpu_core_hour_micros
    + quantity(flavor.memory) / 2 ** 30 * rates.memory_gib_hour_micros
    + fraction * rates.gpu_hour_micros)
}
function optionalInteger(form: FormData, key: string) {
  const value = formText(form, key)
  if (value === "") return undefined
  const number = Number(value)
  if (!Number.isSafeInteger(number) || number < 0) throw new Error("Enter a non-negative integer within the supported range.")
  return number
}

// nodeSelector reads the label rows. A row whose key was left out was not filled in and is left
// out. A label may be saved with an empty value, which Kubernetes accepts.
function nodeSelector(form: FormData) {
  const column = (name: string) => form.getAll(name).map(String).map((value) => value.trim())
  const keys = column("selector_key")
  const values = column("selector_value")
  const labels: Record<string, string> = Object.create(null)
  keys.forEach((key, index) => {
    if (!key) return
    if (Object.hasOwn(labels, key)) throw new CatalogFieldError("node_selector", `Enter the label ${key} once.`)
    labels[key] = values[index]
  })
  return labels
}

// tolerationRows reads the toleration rows and leaves out the ones that were left empty.
function tolerationRows(form: FormData) {
  const column = (name: string) => form.getAll(`toleration_${name}`).map(String).map((value) => value.trim())
  const [keys, values, operatorOf, effectOf, secondCounts] = ["key", "value", "operator", "effect", "seconds"].map(column)
  return keys.flatMap((key, index): Toleration[] => {
    const operator = pick(operatorChoices, operatorOf[index], "Equal")
    const effect = pick(effectChoices, effectOf[index], "")
    const value = values[index]
    if (!key && operator === "Equal" && !value && !effect && !secondCounts[index]) return []
    // Only the Exists operator tolerates every taint, with no key to match.
    if (!key && operator !== "Exists") throw new CatalogFieldError("tolerations", "Enter a key, or use the Exists operator.")
    const row: Toleration = { key, operator }
    if (value) row.value = value
    if (effect) row.effect = effect
    if (effect === "NoExecute" && secondCounts[index]) {
      const seconds = Number(secondCounts[index])
      if (!Number.isSafeInteger(seconds) || seconds < 0) throw new CatalogFieldError("tolerations", "Enter a whole number of seconds.")
      row.toleration_seconds = seconds
    }
    return [row]
  })
}

// Scheduling edits the node selector labels and the tolerations of a flavor as rows instead of
// the JSON objects the API takes. Every row carries an identity of its own: without one, React
// hands the inputs of a removed row to the row that takes its place, and a save would submit a
// label or a toleration that was just deleted.
let lastRow = 0
const nextRow = () => ++lastRow
function Scheduling({ flavor, fieldError }: { flavor?: CatalogFlavor; fieldError: (name: string) => string | undefined }) {
  const [labels, setLabels] = useState(() => Object.entries(flavor?.node_selector ?? {}).map(([key, value]) => ({ id: nextRow(), key, value })))
  const [tolerations, setTolerations] = useState(() => (flavor?.tolerations ?? []).filter(isToleration).map((toleration) => ({ id: nextRow(), toleration })))
  const problem = (name: string) => fieldError(name) && <p role="alert" className="text-sm text-destructive">{fieldError(name)}</p>
  return <div className="grid gap-3">
    <div className="grid gap-2">
      <span className="text-sm font-medium">Node selector</span>
      {labels.map((label) => <div key={label.id} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-2">
        <div className="grid grid-cols-2 gap-2">
          <Input name="selector_key" aria-label="Label key" placeholder="Key" defaultValue={label.key} />
          <Input name="selector_value" aria-label="Label value" placeholder="Value" defaultValue={label.value} />
        </div>
        <Button type="button" size="icon-sm" variant="ghost" aria-label="Remove label" onClick={() => setLabels(labels.filter((row) => row !== label))}><X /></Button>
      </div>)}
      <div><Button type="button" size="sm" variant="outline" onClick={() => setLabels([...labels, { id: nextRow(), key: "", value: "" }])}><Plus />Add label</Button></div>
      {problem("node_selector")}
    </div>
    <div className="grid gap-2">
      <span className="text-sm font-medium">Tolerations</span>
      {tolerations.map((row) => <TolerationRow key={row.id} initial={row.toleration} onRemove={() => setTolerations(tolerations.filter((other) => other !== row))} />)}
      <div><Button type="button" size="sm" variant="outline" onClick={() => setTolerations([...tolerations, { id: nextRow(), toleration: { key: "" } }])}><Plus />Add toleration</Button></div>
      {problem("tolerations")}
    </div>
  </div>
}

// TolerationRow is one toleration on two lines: the key with its operator, then the value with
// the effect, and the seconds an eviction may be delayed by. Each column submits one control for
// every row, so that the columns can be read back together by row. A column that does not apply
// to the row sends an empty value from a hidden input and keeps its place with an empty cell.
function TolerationRow({ initial, onRemove }: { initial: Toleration; onRemove: () => void }) {
  const [operator, setOperator] = useState(pick(operatorChoices, initial.operator, "Equal"))
  const [effect, setEffect] = useState(initial.effect ?? "")
  return <div className="grid grid-cols-[minmax(0,1fr)_11rem_auto] items-center gap-2">
    <Input type="hidden" name="toleration_operator" value={operator} />
    <Input type="hidden" name="toleration_effect" value={effect} />
    <Input name="toleration_key" aria-label="Toleration key" placeholder={operator === "Exists" ? "Any key" : "Key"} defaultValue={initial.key} />
    <Choice label="Operator" value={operator} options={candidateOptions(operatorChoices, operator, "unknown")} onChange={setOperator} />
    <Button type="button" size="icon-sm" variant="ghost" aria-label="Remove toleration" className="col-start-3 row-span-2 self-center" onClick={onRemove}><X /></Button>
    {operator === "Equal" ? <Input name="toleration_value" aria-label="Toleration value" placeholder="Value" className="col-start-1 row-start-2" defaultValue={initial.value} />
      : <><Input type="hidden" name="toleration_value" value="" /><span className="col-start-1 row-start-2" /></>}
    <Choice label="Effect" value={effect} options={[{ value: "", label: "Any" }, ...candidateOptions(effectChoices, effect, "unknown")]} onChange={setEffect} />
    {effect === "NoExecute" ? <div className="col-span-2 row-start-3">
      <TextField label="Toleration seconds" name="toleration_seconds" type="number" min="0" step="1" placeholder="Seconds" defaultValue={initial.toleration_seconds ?? ""} />
    </div> : <Input type="hidden" name="toleration_seconds" value="" />}
  </div>
}

function FlavorFields({ flavor, currency, fieldError }: {
  flavor?: CatalogFlavor; currency?: string; fieldError: (name: string) => string | undefined
}) {
  const options = useAdminOptions()
  const [profile, setProfile] = useState(flavor?.isolation_profile ?? "")
  const [advanced, setAdvanced] = useState(false)
  const expanded = advanced || Boolean(fieldError("node_selector") || fieldError("tolerations"))
  return <>
    <div className="grid grid-cols-2 gap-3">
      <QuantityField label="CPU" name="cpu" units={cpuUnits} defaultValue={flavor?.cpu} required />
      <QuantityField label="Memory" name="memory" units={memoryUnits} defaultValue={flavor?.memory} required />
    </div>
    <TextField label="Supported kinds" name="supported_kinds" required placeholder={supportedKinds} defaultValue={flavor ? flavor.supported_kinds?.join(", ") : supportedKinds} />
    <TextField label={`Hourly rate (${currency || "credits"}/h)`} name="hourly_rate" inputMode="decimal" placeholder="Use unit rates"
      error={fieldError("hourly_rate")} defaultValue={flavor?.hourly_rate_micros == null ? "" : amountInput(flavor.hourly_rate_micros)} />
    <Button type="button" variant="outline" aria-expanded={expanded} onClick={() => setAdvanced(!advanced)}>GPU, scheduling, and storage</Button>
    <div hidden={!expanded} onInvalidCapture={(event) => {
      if (expanded) return
      const target = event.target as HTMLElement
      setAdvanced(true)
      requestAnimationFrame(() => target.focus())
    }}>
      <div className="grid gap-3">
        <div className="grid grid-cols-2 gap-3">
          <TextField label="GPU count" name="gpu" type="number" min="0" defaultValue={flavor?.gpu} />
          <TextField label="GPU cores (%)" name="gpu_cores" type="number" min="0" max="100" defaultValue={flavor?.gpu_cores} />
          <TextField label="GPU memory (MiB)" name="gpu_mem_mib" type="number" min="0" defaultValue={flavor?.gpu_mem_mib} />
          <TextField label="Card memory (MiB)" name="card_memory_mib" type="number" min="0" defaultValue={flavor?.card_memory_mib} />
          <QuantityField label="Maximum shared memory" name="max_shm_size" units={memoryUnits} defaultValue={flavor?.max_shm_size} />
          <QuantityField label="Maximum scratch space" name="max_scratch_size" units={memoryUnits} defaultValue={flavor?.max_scratch_size} />
        </div>
        <Choice label="Isolation profile" name="isolation_profile" value={profile} onChange={setProfile}
          options={[{ value: "", label: "Default" }, ...candidateOptions(options.data?.isolation_profiles, profile, "unknown")]} />
        {options.error && <p role="alert" className="text-sm text-destructive">{options.error}</p>}
        <TextField label="MIG resource" name="mig_resource" defaultValue={flavor?.mig_resource} />
        <TextField label="Runtime class" name="runtime_class" defaultValue={flavor?.runtime_class} />
        <Scheduling flavor={flavor} fieldError={fieldError} />
      </div>
    </div>
  </>
}

interface CatalogEntry { name: string; description?: string }

function Entries<T extends CatalogEntry>({ collection, title, label, entries, details, columns, fields, values, refresh, wide }: {
  collection: string; title: string; label: string; entries: T[]
  details: (entry: T) => ReactNode; columns: React.ComponentProps<typeof DataTable<T>>["columns"]
  fields: (entry: T | undefined, fieldError: (name: string) => string | undefined) => ReactNode
  values: (form: FormData, entry: T | undefined) => object; refresh: () => void; wide?: boolean
}) {
  const [editor, setEditor] = useState<{ entry?: T; remove?: boolean }>()
  const [error, setError] = useState<CatalogFieldError>()
  const [params, setParams] = useSearchParams()
  const detailOpener = useRef<HTMLButtonElement | null>(null)
  const selected = entries.find((item) => params.get("selected") === `${label}:${item.name}`)
  // The last selected entry keeps the closing sheet's content mounted until Radix removes it,
  // so closing slides the details out instead of vanishing.
  const lastSelected = useRef<T | undefined>(undefined)
  if (selected) lastSelected.current = selected
  const shown = lastSelected.current
  function select(item?: T) {
    setParams((current) => {
      const next = new URLSearchParams(current)
      if (item) next.set("selected", `${label}:${item.name}`)
      else next.delete("selected")
      return next
    }, { replace: true })
  }
  const entry = editor?.entry
  const path = entry ? resource(collection, entry.name) : `/api/v1/${collection}`
  const close = () => {
    setEditor(undefined)
    setError(undefined)
  }
  return <Section title={title} actions={<Button size="sm" onClick={() => setEditor({})}><Plus />Add {label}</Button>}>
    <DataTable data={entries} columns={columns} rowId={(item) => item.name} empty={`No ${title.toLowerCase()}`}
      actions={{ render: (item) => <div className="flex justify-end gap-1">
        <Button variant="ghost" size="icon-sm" aria-label={`Edit ${item.name}`} onClick={() => setEditor({ entry: item })}><Pencil /></Button>
        <DropdownMenu>
          <DropdownMenuTrigger asChild><Button variant="ghost" size="icon-sm" aria-label={`Actions for ${item.name}`}><MoreHorizontal /></Button></DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem onSelect={(event) => {
              const menu = (event.target as HTMLElement).closest("[aria-labelledby]")
              const trigger = document.getElementById(menu?.getAttribute("aria-labelledby") ?? "")
              detailOpener.current = trigger instanceof HTMLButtonElement ? trigger : null
              select(item)
            }}>View details</DropdownMenuItem>
            <DropdownMenuItem variant="destructive" onSelect={() => setEditor({ entry: item, remove: true })}><Trash2 />Delete</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div> }} />
    <Sheet modal={false} open={Boolean(selected)} onOpenChange={(open) => { if (!open) select() }}>
      {shown && <DetailSheet title={shown.name} description={shown.description} onCloseAutoFocus={(event) => {
        if (!detailOpener.current?.isConnected) return
        event.preventDefault()
        detailOpener.current.focus()
      }}>{details(shown)}</DetailSheet>}
    </Sheet>
    {editor?.remove ? <ConfirmDialog title={`Delete ${entry?.name}?`} description="Remove this entry from the catalog." submit="Delete" onClose={close}
      onConfirm={async () => { await mutate(path, "DELETE"); refresh() }} />
      : editor && <FormDialog title={entry ? `Edit ${entry.name}` : `Add ${label}`} description={title} submit={`Save ${label}`} wide={wide} onClose={close}
        onSubmit={async (form) => {
          setError(undefined)
          let payload: object
          try {
            payload = values(form, entry)
          } catch (err) {
            if (!(err instanceof CatalogFieldError)) throw err
            setError(err)
            return false
          }
          await mutate(path, entry ? "PUT" : "POST", { name: entry?.name ?? formText(form, "name"), description: formText(form, "description"), ...payload })
          refresh()
        }}>
        <TextField label="Name" name="name" required readOnly={!!entry} defaultValue={entry?.name} />
        <TextField label="Description" name="description" defaultValue={entry?.description} />
        {fields(entry, (name) => error?.field === name ? error.message : undefined)}
      </FormDialog>}
  </Section>
}

const imageColumn = dataTableColumns<CatalogImage>()
const imageColumns = imageColumn.columns([
  imageColumn.accessor("name", { header: "Name", cell: ({ getValue }) => <span className="font-medium">{getValue()}</span> }),
  imageColumn.accessor("image", { header: "Container image", cell: ({ getValue }) => <code>{getValue()}</code>, meta: { className: "max-w-96 whitespace-normal wrap-anywhere" } }),
  imageColumn.accessor("default_ports", { header: "Default ports", cell: ({ getValue }) => <span className={numeric}>{getValue()?.join(", ") || "—"}</span> }),
])

const flavorColumn = dataTableColumns<CatalogFlavor>()
const flavorSpecs = flavorColumn.columns([
  flavorColumn.accessor("name", { header: "Name", cell: ({ getValue }) => <span className="font-medium">{getValue()}</span> }),
  flavorColumn.accessor((flavor) => quantity(flavor.cpu), { id: "cpu", header: "CPU", cell: ({ row }) => <span className={numeric}>{formatCPU(row.original.cpu)}</span> }),
  flavorColumn.accessor((flavor) => quantity(flavor.memory), { id: "memory", header: "Memory", cell: ({ row }) => <span className={numeric}>{formatMemory(row.original.memory)}</span> }),
  flavorColumn.accessor((flavor) => flavor.gpu ?? 0, { id: "gpu", header: "GPUs", cell: ({ getValue }) => <span className={numeric}>{getValue()}</span> }),
])

export function Catalog({ refresh }: PageProps) {
  const query = useQuery<{ images: CatalogImage[]; flavors: CatalogFlavor[] }>("/api/v1/admin/catalog")
  const billing = useQuery<AdminBilling>("/api/v1/admin/billing/summary")
  const currency = billing.data?.currency
  function price(flavor: CatalogFlavor, hours: number) {
    const hourly = hourlyPrice(flavor, billing.data?.rate_card)
    return formatCredits(hourly == null ? undefined : hourly * hours, currency)
  }
  const flavorColumns = [
    ...flavorSpecs,
    flavorColumn.display({ id: "hourly", header: "Hourly", cell: ({ row }) => <span className={numeric}>{price(row.original, 1)}</span> }),
    flavorColumn.display({ id: "monthly", header: "Monthly estimate", cell: ({ row }) => <span className={numeric}>{price(row.original, 730)}</span> }),
  ]
  return <QueryState query={query}>
    <Entries collection="admin/images" title="Images" label="image" entries={query.data?.images ?? []} refresh={refresh}
      columns={imageColumns}
      details={(image) => <dl className="grid gap-4">
        <DetailField label="Container image"><code>{image.image}</code></DetailField>
        <DetailField label="Default ports"><span className={numeric}>{image.default_ports?.join(", ")}</span></DetailField>
        <DetailField label="DevPod command"><code>{image.devpod_command?.length ? JSON.stringify(image.devpod_command) : "—"}</code></DetailField>
      </dl>}
      fields={(image, fieldError) => <>
        <TextField label="Container image" name="image" required defaultValue={image?.image} />
        <TextField label="Default ports (comma-separated)" name="default_ports" error={fieldError("default_ports")} defaultValue={image?.default_ports?.join(", ")} />
        <TextField label="DevPod command (JSON array)" name="devpod_command" error={fieldError("devpod_command")} defaultValue={image?.devpod_command && JSON.stringify(image.devpod_command)} />
      </>}
      values={(form) => ({
        image: formText(form, "image"),
        default_ports: defaultPorts(form),
        devpod_command: jsonField(form, "devpod_command", "[]",
          (value) => Array.isArray(value) && value.every((item) => typeof item === "string"),
          "Enter a JSON array of strings."),
      })} />
    <Entries collection="admin/flavors" title="Flavors" label="flavor" entries={query.data?.flavors ?? []} refresh={refresh} wide
      columns={flavorColumns}
      details={(flavor) => <dl className="grid grid-cols-2 gap-4">
        <DetailField label="CPU"><span className={numeric}>{formatCPU(flavor.cpu)}</span></DetailField>
        <DetailField label="Memory"><span className={numeric}>{formatMemory(flavor.memory)}</span></DetailField>
        <DetailField label="GPUs"><span className={numeric}>{flavor.gpu ?? 0}</span></DetailField>
        <DetailField label="GPU memory per device"><span className={numeric}>{formatMemory(flavor.gpu_mem_mib == null ? undefined : flavor.gpu_mem_mib * 2 ** 20)}</span></DetailField>
        <DetailField label="Maximum shared memory"><span className={numeric}>{formatMemory(flavor.max_shm_size)}</span></DetailField>
        <DetailField label="Maximum scratch storage"><span className={numeric}>{formatMemory(flavor.max_scratch_size)}</span></DetailField>
        <DetailField label="Supported kinds">{flavor.supported_kinds?.join(", ")}</DetailField>
        <DetailField label="Isolation profile">{flavor.isolation_profile}</DetailField>
        <DetailField label="Hourly"><span className={numeric}>{price(flavor, 1)}</span></DetailField>
        <DetailField label="Monthly estimate"><span className={numeric}>{price(flavor, 730)}</span></DetailField>
      </dl>}
      fields={(flavor, fieldError) => <FlavorFields flavor={flavor} currency={currency} fieldError={fieldError} />}
      values={(form, flavor) => {
        const rate = formText(form, "hourly_rate")
        const saved = flavor?.hourly_rate_micros
        // A rate saved above maxMicros arrives from the browser rounded. Saving it as shown
        // would round it for good, so it has to be entered again.
        if (saved != null && saved > maxMicros && rate === amountInput(saved)) {
          throw new CatalogFieldError("hourly_rate", "The saved rate is larger than the console keeps exact. Enter it again to save.")
        }
        const micros = rate === "" ? undefined : parseAmount(rate)
        if (rate !== "" && micros === null) throw new CatalogFieldError("hourly_rate", "Enter a rate of at most six decimal places.")
        return {
          ...Object.fromEntries(["mig_resource", "runtime_class"].map((key) => [key, formText(form, key)])),
          ...Object.fromEntries(["cpu", "memory", "max_shm_size", "max_scratch_size"].map((key) => [key, quantityText(form, key)])),
          ...Object.fromEntries(["gpu", "gpu_mem_mib", "gpu_cores", "card_memory_mib"].map((key) => [key, optionalInteger(form, key)])),
          hourly_rate_micros: micros,
          supported_kinds: splitList(formText(form, "supported_kinds")),
          isolation_profile: formText(form, "isolation_profile"),
          node_selector: nodeSelector(form),
          tolerations: tolerationRows(form),
        }
      }} />
  </QueryState>
}
