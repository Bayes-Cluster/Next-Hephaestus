import { useRef, useState } from "react"
import { Plus } from "lucide-react"
import { Combobox, FormDialog, TextField, formText } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Textarea } from "@/components/ui/textarea"
import { get, mutate, useGroupQuery, useQuery, withGroup } from "@/lib/api"
import { formatCPU, formatCredits, formatMemory, number } from "@/lib/format"
import type { CloneConfig, DatasetInfo, FlavorInfo, ImageInfo, JobInfo } from "@/lib/types"

export function FlavorField({ flavors, initial }: { flavors: FlavorInfo[]; initial?: string }) {
  return <Combobox name="flavor" label="Flavor" defaultValue={initial} options={flavors.map((flavor) => {
    const rate = flavor.estimated_hourly_rate_micros ?? flavor.hourly_rate_micros
    const vram = flavor.gpu_mem_mib ?? (flavor.gpu ?? 0) * (flavor.card_memory_mib ?? 0)
    return {
      value: flavor.name,
      description: [formatCPU(flavor.cpu), formatMemory(flavor.memory), flavor.gpu ? `${number(flavor.gpu)} GPU` : "",
        vram ? `${formatMemory(vram * 1024 ** 2)} VRAM` : "",
        rate == null ? "Rate unavailable" : `${formatCredits(rate, flavor.rate_currency || "credits")}/hr`].filter(Boolean).join(" / "),
    }
  })} />
}

type Binding = NonNullable<CloneConfig["bindings"]>[number]
type Artifact = { owner: string; name: string; versions: { version: number; status: string }[] }

const artifactsPath = "/api/v1/artifacts?limit=100"
async function bindingArtifacts(group?: string, signal?: AbortSignal) {
    const items: Artifact[] = []
    let total: number
    do {
      const page = await get<{ artifacts: Artifact[]; total: number }>(
        withGroup(items.length ? `${artifactsPath}&offset=${items.length}` : artifactsPath, group), signal,
      )
      if (!page.artifacts?.length) break
      items.push(...page.artifacts)
      total = page.total
    } while (items.length < total)
    return items
}

function artifactOptions(items: Artifact[]) {
  return items.flatMap((item) => item.versions.filter((version) =>
    version.status === "approved" || (version.status === "private" && !item.owner.startsWith("group/")))
    .map((version) => ({ value: `${version.status === "private" ? "me" : item.owner}/${item.name}@v${version.version}` })))
}

export async function validateCatalogBinding(bindings: Binding[], source?: string, group?: string) {
  if (!source || !bindings.some((binding) => binding.source === source)) return
  if (!group || !artifactOptions(await bindingArtifacts(group)).some((option) => option.value === source)) {
    throw new Error("This artifact version is unavailable in the selected group.")
  }
}

export function BindingFields({ group, initial, datasetNames }: { group?: string; initial?: Binding[]; datasetNames?: string[] }) {
  const datasets = useGroupQuery<DatasetInfo[]>("/api/v1/datasets", group)
  const artifacts = useGroupQuery(artifactsPath, group, (_path, signal) => bindingArtifacts(group, signal))
  const options = [
    ...(datasets.data ?? []).map((item) => ({ value: `public/${item.name}@v1`, description: item.mount_path })),
    ...artifactOptions(artifacts.data ?? []),
  ].filter((option, index, list) => list.findIndex(({ value }) => value === option.value) === index)
  const defaults = [...(initial ?? []), ...(datasetNames ?? []).map((name) => ({
    source: `public/${name}@v1`, mount_path: datasets.data?.find((item) => item.name === name)?.mount_path,
  }))]
  const [rows, setRows] = useState(defaults.length)
  return <>
    {Array.from({ length: rows }, (_, index) => <div key={index} className="grid gap-2">
      <Combobox label="Artifact or dataset" name="binding_source" options={options} defaultValue={defaults[index]?.source} />
      <TextField key={defaults[index]?.mount_path} label="Mount path" name="binding_path" defaultValue={defaults[index]?.mount_path} required />
    </div>)}
    <Button type="button" variant="outline" onClick={() => setRows(rows + 1)}>Add data binding</Button>
    {rows > 0 && <Button type="button" variant="ghost" onClick={() => setRows(rows - 1)}>Remove last binding</Button>}
  </>
}

export function readBindings(form: FormData): Binding[] {
  const paths = form.getAll("binding_path")
  return form.getAll("binding_source").map((source, index) => {
    const mount_path = String(paths[index] ?? "").trim()
    if (!source || !mount_path.startsWith("/")) throw new Error("Select an artifact or dataset and enter an absolute mount path.")
    return { type: "artifact", source: String(source), mount_path, mode: "ro" }
  })
}

export function initialBinding(source?: string): Binding[] | undefined {
  return source ? [{ type: "artifact", source, mount_path: "", mode: "ro" }] : undefined
}

// Rendered inside the dialog so every open starts from the initial values
// instead of reusing whatever the previous dialog left in the fields.
function JobFormFields({ initial }: { initial?: CloneConfig & { flavor?: string } }) {
  const [raw, setRaw] = useState(String(Math.max(1, initial?.replicas ?? 1)))
  const [workspace, setWorkspace] = useState(true)
  const parsed = Number(raw)
  const count = Math.max(1, Number.isFinite(parsed) ? Math.trunc(parsed) : 1)
  return <>
    <TextField label="Name" name="name" placeholder="Auto-generated"
      maxLength={47 - String(count - 1).length} pattern="[a-z]([-a-z0-9]*[a-z0-9])?" />
    <TextField label="Replicas" name="replicas" type="number" min={1} value={raw}
      onChange={(event) => setRaw(event.target.value)} />
    <label className="flex items-center gap-2 text-sm">
      <Checkbox name="mount_workspace" checked={workspace} onCheckedChange={(checked) => setWorkspace(checked === true)} />
      Mount workspace
    </label>
  </>
}

export function CreateJob({ group, onCreated, initial, binding, onBindingClose, renderTrigger }: {
  group?: string; onCreated: (job: JobInfo) => void
  initial?: CloneConfig & { flavor?: string }
  binding?: string; onBindingClose?: () => void
  renderTrigger?: (trigger: React.ReactNode) => React.ReactNode
}) {
  const [manualOpen, setOpen] = useState(false)
  const created = useRef(false)
  const opener = useRef<HTMLButtonElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const open = manualOpen || Boolean(binding)
  const images = useQuery<ImageInfo[]>("/api/v1/images", get, { enabled: open })
  const flavors = useQuery<FlavorInfo[]>("/api/v1/flavors", get, { enabled: open })
  const initialCommand = initial?.command?.join("\n")
  const trigger = <Button ref={triggerRef} size="sm" variant={initial ? "outline" : "default"} onClick={(event) => {
    opener.current = event.currentTarget
    created.current = false
    setOpen(true)
  }}>{initial ? "Clone" : <><Plus />Create Job</>}</Button>
  return <>
    {renderTrigger ? renderTrigger(trigger) : trigger}
    {open && <FormDialog key={binding ? `${group}:${binding}` : undefined} title="Create Job" submit="Create Job" onClose={() => {
      setOpen(false)
      if (binding && !created.current) onBindingClose?.()
    }} onCloseAutoFocus={(event) => {
      event.preventDefault()
      if (!created.current) (opener.current?.isConnected ? opener.current : triggerRef.current)?.focus()
    }} onSubmit={async (form) => {
      const image = formText(form, "image")
      const flavor = formText(form, "flavor")
      if (!image || !flavor) throw new Error("Select an image and flavor.")
      const commandText = String(form.get("command") ?? "")
      const command = commandText === initialCommand?.replace(/\r\n?/g, "\n")
        ? initial?.command
        : commandText.split("\n").map((argument) => argument.trim()).filter(Boolean)
      const bindings = readBindings(form)
      await validateCatalogBinding(bindings, binding, group)
      const count = Math.max(1, Math.trunc(Number(form.get("replicas")) || 1))
      const result = await mutate("/api/v1/jobs", "POST", {
        group, name: formText(form, "name"), image, flavor, command,
        replicas: count === 1 ? undefined : count,
        mount_workspace: form.has("mount_workspace") ? undefined : false, bindings,
      })
      const job: JobInfo = await result.json()
      created.current = true
      onCreated(job)
    }}>
      <JobFormFields initial={initial} />
      <Combobox name="image" label="Image" defaultValue={initial?.image} options={(images.data ?? []).map(({ name, image }) => ({ value: name, description: image }))} />
      <FlavorField flavors={(flavors.data ?? []).filter((item) => item.supported_kinds?.includes("job"))} initial={initial?.flavor} />
      <label className="grid gap-2 text-sm">Command arguments (one per line)
        <Textarea name="command" required defaultValue={initialCommand} />
      </label>
      <BindingFields group={group} initial={initial?.bindings ?? initialBinding(binding)} datasetNames={initial?.datasets} />
    </FormDialog>}
  </>
}
