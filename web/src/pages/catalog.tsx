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
  details: (entry: T) => string; columns?: { label: string; value: (entry: T) => ReactNode }[]; fields: (entry?: T) => ReactNode
  values: (form: FormData) => object; refresh: () => void
}) {
  const [editor, setEditor] = useState<{ entry?: T; remove?: boolean }>()
  const entry = editor?.entry
  const path = entry ? resource(collection, entry.name) : `/api/v1/${collection}`
  const close = () => setEditor(undefined)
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
          await mutate(path, entry ? "PUT" : "POST", { name: entry?.name ?? formText(form, "name"), description: formText(form, "description"), ...values(form) })
          refresh()
        }}>
        <TextField label="Name" name="name" required readOnly={!!entry} defaultValue={entry?.name} />
        <TextField label="Description" name="description" defaultValue={entry?.description} />
        {fields(entry)}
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
      fields={(image) => <>
        <TextField label="Container image" name="image" required defaultValue={image?.image} />
        <TextField label="Default ports (comma-separated)" name="default_ports" defaultValue={image?.default_ports?.join(", ")} />
        <TextField label="DevPod command (JSON array)" name="devpod_command" defaultValue={image?.devpod_command && JSON.stringify(image.devpod_command)} />
      </>}
      values={(form) => ({
        image: formText(form, "image"),
        default_ports: splitList(formText(form, "default_ports")).map(Number),
        devpod_command: JSON.parse(formText(form, "devpod_command") || "[]"),
      })} />
    <Entries collection="admin/flavors" title="Flavors" label="flavor" entries={query.data?.flavors ?? []} refresh={refresh}
      details={(flavor) => `${flavor.cpu} CPU / ${flavor.memory} / ${flavor.gpu ?? 0} GPU / ${flavor.local_queue}`}
      columns={[
        { label: currency && currency !== "USD" ? `${currency}/hr` : "$/hr", value: (flavor) => price(flavor, 1) },
        { label: currency && currency !== "USD" ? `~${currency}/mo` : "~$/mo", value: (flavor) => price(flavor, 730) },
      ]}
      fields={(flavor) => <>
        <TextField label="Local queue" name="local_queue" required defaultValue={flavor?.local_queue} />
        <div className="grid grid-cols-2 gap-3">
          <TextField label="CPU" name="cpu" required defaultValue={flavor?.cpu} />
          <TextField label="Memory" name="memory" required defaultValue={flavor?.memory} />
        </div>
        <TextField label="Supported kinds" name="supported_kinds" required placeholder={supportedKinds} defaultValue={flavor ? flavor.supported_kinds?.join(", ") : supportedKinds} />
        <TextField label="Hourly rate (micros)" name="hourly_rate_micros" type="number" min="0" placeholder="Use unit rates" defaultValue={flavor?.hourly_rate_micros} />
        <details className="text-sm">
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
            <TextField label="Node selector (JSON object)" name="node_selector" defaultValue={flavor?.node_selector && JSON.stringify(flavor.node_selector)} />
            <TextField label="Tolerations (JSON array)" name="tolerations" defaultValue={flavor?.tolerations && JSON.stringify(flavor.tolerations)} />
          </div>
        </details>
      </>}
      values={(form) => ({
        ...Object.fromEntries(["local_queue", "cpu", "memory", "max_shm_size", "max_scratch_size", "isolation_profile", "mig_resource", "runtime_class"].map((key) => [key, formText(form, key)])),
        ...Object.fromEntries(["gpu", "gpu_mem_mib", "gpu_cores", "card_memory_mib", "hourly_rate_micros"].map((key) => [key, optionalInteger(form, key)])),
        supported_kinds: splitList(formText(form, "supported_kinds")),
        node_selector: JSON.parse(formText(form, "node_selector") || "{}"),
        tolerations: JSON.parse(formText(form, "tolerations") || "[]"),
      })} />
  </QueryState>
}
