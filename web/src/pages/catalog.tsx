import { useState, type ReactNode } from "react"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { FormDialog, formText, GridTable, QueryState, Section, TextField } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { TableCell, TableRow } from "@/components/ui/table"
import { mutate, resource, useQuery } from "@/lib/api"
import { formatCredits, quantity } from "@/lib/format"
import type { AdminBilling, FlavorInfo, ImageInfo } from "@/lib/types"
import type { PageProps } from "./overview"

type CatalogImage = ImageInfo & { devpod_command?: string[] }
type CatalogFlavor = FlavorInfo & {
  hourly_rate_micros?: number
  card_memory_mib?: number
  max_shm_size?: string
  max_scratch_size?: string
  mig_resource?: string
  runtime_class?: string
  node_selector?: Record<string, string>
  tolerations?: object[]
}

const splitList = (value: string) => value.split(",").map((part) => part.trim()).filter(Boolean)
const supportedKinds = "job, jobset, devpod, workflow"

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

function isToleration(value: unknown) {
  return isRecord(value) && Object.entries(value).every(([key, entry]) => {
    if (key === "toleration_seconds") return entry === null || Number.isSafeInteger(entry)
    return ["key", "operator", "value", "effect"].includes(key) && typeof entry === "string"
  })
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
export function optionalInteger(form: FormData, key: string) {
  const value = formText(form, key)
  if (value === "") return undefined
  const number = Number(value)
  if (!Number.isSafeInteger(number) || number < 0) throw new Error("Enter a non-negative integer within the supported range.")
  return number
}

interface CatalogEntry { name: string; description?: string }

function Entries<T extends CatalogEntry>({ collection, title, label, entries, details, columns = [], fields, values, refresh }: {
  collection: string; title: string; label: string; entries: T[]
  details: (entry: T) => string; columns?: { label: string; value: (entry: T) => ReactNode }[]
  fields: (entry: T | undefined, fieldError: (name: string) => string | undefined) => ReactNode
  values: (form: FormData) => object; refresh: () => void
}) {
  const [editor, setEditor] = useState<{ entry?: T; remove?: boolean }>()
  const [error, setError] = useState<CatalogFieldError>()
  const entry = editor?.entry
  const path = entry ? resource(collection, entry.name) : `/api/v1/${collection}`
  const close = () => {
    setEditor(undefined)
    setError(undefined)
  }
  return <Section title={title} actions={<Button size="sm" onClick={() => setEditor({})}><Plus />Add {label}</Button>}>
    <GridTable columns={["Name", "Details", ...columns.map((column) => column.label), "Actions"]} empty={`No ${title.toLowerCase()}`}>
      {entries.length ? entries.map((item) => <TableRow key={item.name}>
        <TableCell className="font-medium">{item.name}</TableCell>
        <TableCell className="whitespace-normal break-all">{details(item)}{item.description && <p className="text-muted-foreground">{item.description}</p>}</TableCell>
        {columns.map((column) => <TableCell className="tabular-nums" key={column.label}>{column.value(item)}</TableCell>)}
        <TableCell className="space-x-1 text-right">
          <Button variant="ghost" size="icon-sm" aria-label={`Edit ${item.name}`} title={`Edit ${item.name}`} onClick={() => setEditor({ entry: item })}><Pencil /></Button>
          <Button variant="ghost" size="icon-sm" aria-label={`Delete ${item.name}`} title={`Delete ${item.name}`} onClick={() => setEditor({ entry: item, remove: true })}><Trash2 /></Button>
        </TableCell>
      </TableRow>) : null}
    </GridTable>
    {editor?.remove ? <FormDialog title={`Delete ${entry?.name}?`} description="Remove this entry from the catalog." submit="Delete" destructive onClose={close}
      onSubmit={async () => { await mutate(path, "DELETE"); refresh() }} />
      : editor && <FormDialog title={entry ? `Edit ${entry.name}` : `Add ${label}`} description={title} submit={`Save ${label}`} onClose={close}
        onSubmit={async (form) => {
          setError(undefined)
          let payload: object
          try {
            payload = values(form)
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

export function Catalog({ revision, refresh }: PageProps) {
  const query = useQuery<{ images: CatalogImage[]; flavors: CatalogFlavor[] }>("/api/v1/admin/catalog", revision)
  const billing = useQuery<AdminBilling>("/api/v1/admin/billing/summary", revision)
  const currency = billing.data?.currency
  function price(flavor: CatalogFlavor, hours: number) {
    const hourly = hourlyPrice(flavor, billing.data?.rate_card)
    return formatCredits(hourly == null ? undefined : hourly * hours, currency)
  }
  return <QueryState query={query}>
    <Entries collection="admin/images" title="Images" label="image" entries={query.data?.images ?? []} refresh={refresh}
      details={(image) => image.image}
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
    <Entries collection="admin/flavors" title="Flavors" label="flavor" entries={query.data?.flavors ?? []} refresh={refresh}
      details={(flavor) => `${flavor.cpu} CPU / ${flavor.memory} / ${flavor.gpu ?? 0} GPU / ${flavor.local_queue}`}
      columns={[
        { label: currency && currency !== "USD" ? `${currency}/hr` : "$/hr", value: (flavor) => price(flavor, 1) },
        { label: currency && currency !== "USD" ? `~${currency}/mo` : "~$/mo", value: (flavor) => price(flavor, 730) },
      ]}
      fields={(flavor, fieldError) => <>
        <TextField label="Local queue" name="local_queue" required defaultValue={flavor?.local_queue} />
        <div className="grid grid-cols-2 gap-3">
          <TextField label="CPU" name="cpu" required defaultValue={flavor?.cpu} />
          <TextField label="Memory" name="memory" required defaultValue={flavor?.memory} />
        </div>
        <TextField label="Supported kinds" name="supported_kinds" required placeholder={supportedKinds} defaultValue={flavor ? flavor.supported_kinds?.join(", ") : supportedKinds} />
        <TextField label="Hourly rate (micros)" name="hourly_rate_micros" type="number" min="0" placeholder="Use unit rates" defaultValue={flavor?.hourly_rate_micros} />
        <details className="text-sm" open={fieldError("node_selector") || fieldError("tolerations") ? true : undefined}>
          <summary className="cursor-pointer font-medium">GPU, scheduling, and storage</summary>
          <div className="mt-3 grid gap-3">
            <div className="grid grid-cols-2 gap-3">
              <TextField label="GPU count" name="gpu" type="number" min="0" defaultValue={flavor?.gpu} />
              <TextField label="GPU cores (%)" name="gpu_cores" type="number" min="0" max="100" defaultValue={flavor?.gpu_cores} />
              <TextField label="GPU memory (MiB)" name="gpu_mem_mib" type="number" min="0" defaultValue={flavor?.gpu_mem_mib} />
              <TextField label="Card memory (MiB)" name="card_memory_mib" type="number" min="0" defaultValue={flavor?.card_memory_mib} />
              <TextField label="Maximum shared memory" name="max_shm_size" defaultValue={flavor?.max_shm_size} />
              <TextField label="Maximum scratch space" name="max_scratch_size" defaultValue={flavor?.max_scratch_size} />
            </div>
            <TextField label="Isolation profile" name="isolation_profile" defaultValue={flavor?.isolation_profile} />
            <TextField label="MIG resource" name="mig_resource" defaultValue={flavor?.mig_resource} />
            <TextField label="Runtime class" name="runtime_class" defaultValue={flavor?.runtime_class} />
            <TextField label="Node selector (JSON object)" name="node_selector" error={fieldError("node_selector")} defaultValue={flavor?.node_selector && JSON.stringify(flavor.node_selector)} />
            <TextField label="Tolerations (JSON array)" name="tolerations" error={fieldError("tolerations")} defaultValue={flavor?.tolerations && JSON.stringify(flavor.tolerations)} />
          </div>
        </details>
      </>}
      values={(form) => ({
        ...Object.fromEntries(["local_queue", "cpu", "memory", "max_shm_size", "max_scratch_size", "isolation_profile", "mig_resource", "runtime_class"].map((key) => [key, formText(form, key)])),
        ...Object.fromEntries(["gpu", "gpu_mem_mib", "gpu_cores", "card_memory_mib", "hourly_rate_micros"].map((key) => [key, optionalInteger(form, key)])),
        supported_kinds: splitList(formText(form, "supported_kinds")),
        node_selector: jsonField(form, "node_selector", "{}",
          (value) => isRecord(value) && Object.values(value).every((item) => typeof item === "string"),
          "Enter a JSON object with string values."),
        tolerations: jsonField(form, "tolerations", "[]",
          (value) => Array.isArray(value) && value.every(isToleration),
          "Enter a JSON array of toleration objects with string fields and optional integer toleration_seconds."),
      })} />
  </QueryState>
}
