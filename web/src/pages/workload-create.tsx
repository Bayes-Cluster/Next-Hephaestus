import { useState } from "react"
import { Plus } from "lucide-react"
import { Combobox, FormDialog, TextField, formText } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { get, mutate, useGroupQuery, useQuery, withGroup } from "@/lib/api"
import type { CloneConfig, DatasetInfo, FlavorInfo, ImageInfo, JobInfo } from "@/lib/types"

export function FlavorField({ flavors, initial }: { flavors: FlavorInfo[]; initial?: string }) {
  return <Combobox name="flavor" label="Flavor" defaultValue={initial} options={flavors.map((flavor) => {
    const rate = flavor.estimated_hourly_rate_micros ?? flavor.hourly_rate_micros
    const vram = flavor.gpu_mem_mib ?? (flavor.gpu ?? 0) * (flavor.card_memory_mib ?? 0)
    return {
    value: flavor.name,
    description: [`${flavor.cpu} CPU`, flavor.memory, flavor.gpu ? `${flavor.gpu} GPU` : "",
      vram ? `${vram} MiB VRAM` : "",
      rate == null ? "Rate unavailable" : `${rate / 1e6} ${flavor.rate_currency || "credits"}/hr`].filter(Boolean).join(" / "),
    }
  })} />
}

type Binding = NonNullable<CloneConfig["bindings"]>[number]
type Artifact = { owner: string; name: string; versions: { version: number; status: string }[] }

export function BindingFields({ group, initial, datasetNames }: { group?: string; initial?: Binding[]; datasetNames?: string[] }) {
  const datasets = useGroupQuery<DatasetInfo[]>("/api/v1/datasets", group)
  const artifacts = useGroupQuery("/api/v1/artifacts?limit=100", group, async (path, signal) => {
    const items: Artifact[] = []
    let total: number
    do {
      const page = await get<{ artifacts: Artifact[]; total: number }>(
        items.length ? withGroup(`/api/v1/artifacts?limit=100&offset=${items.length}`, group) : path, signal,
      )
      if (!page.artifacts?.length) break
      items.push(...page.artifacts)
      total = page.total
    } while (items.length < total)
    return items
  })
  const options = [
    ...(datasets.data ?? []).map((item) => ({ value: `public/${item.name}@v1`, description: item.mount_path })),
    ...(artifacts.data ?? []).flatMap((item) => item.versions.filter((version) => ["private", "approved"].includes(version.status))
      .map((version) => ({ value: `${version.status === "private" ? "me" : item.owner}/${item.name}@v${version.version}` }))),
  ]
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

export function CreateJob({ group, onCreated, initial }: {
  group?: string; onCreated: (job: JobInfo) => void
  initial?: CloneConfig & { flavor?: string; kind?: string }
}) {
  const [open, setOpen] = useState(false)
  const images = useQuery<ImageInfo[]>("/api/v1/images", get, { enabled: open })
  const flavors = useQuery<FlavorInfo[]>("/api/v1/flavors", get, { enabled: open })
  const initialCommand = initial?.command?.join("\n")
  return <>
    <Button size="sm" onClick={() => setOpen(true)}>{initial ? "Clone" : <><Plus />Create Job</>}</Button>
    {open && <FormDialog title="Create Job" submit="Create Job" onClose={() => setOpen(false)} onSubmit={async (form) => {
      const image = formText(form, "image")
      const flavor = formText(form, "flavor")
      if (!image || !flavor) throw new Error("Select an image and flavor.")
      const commandText = String(form.get("command") ?? "")
      const command = commandText === initialCommand?.replace(/\r\n?/g, "\n")
        ? initial?.command
        : commandText.split("\n").map((argument) => argument.trim()).filter(Boolean)
      const result = await mutate("/api/v1/jobs", "POST", {
        group, name: formText(form, "name"), kind: initial?.kind ?? "job", image, flavor, command,
        replicas: initial?.replicas, bindings: readBindings(form),
      })
      onCreated(await result.json())
    }}>
      <TextField label="Name" name="name" placeholder="Auto-generated" />
      <Combobox name="image" label="Image" defaultValue={initial?.image} options={(images.data ?? []).map(({ name, image }) => ({ value: name, description: image }))} />
      <FlavorField flavors={(flavors.data ?? []).filter((item) => item.supported_kinds?.includes(initial?.kind ?? "job"))} initial={initial?.flavor} />
      <label className="grid gap-2 text-sm">Command arguments (one per line)
        <textarea name="command" required defaultValue={initialCommand} className="rounded-md border border-input p-2" />
      </label>
      <BindingFields group={group} initial={initial?.bindings} datasetNames={initial?.datasets} />
    </FormDialog>}
  </>
}
