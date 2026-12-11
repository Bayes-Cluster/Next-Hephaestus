import { useRef, useState, type ChangeEvent, type ReactNode } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { ArrowUpRight, Copy, Ellipsis, Pencil, Play, Plus, RefreshCw, Scaling, Square, Trash2 } from "lucide-react"
import { Navigate } from "react-router"
import { DetailField, Combobox, copyWithToast, ErrorAlert, Field, FormDialog, QueryState, Status, TextField, formText } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { invalidateWorkloadCounts, mutate, get, useQuery } from "@/lib/api"
import { useMinuteClock } from "@/lib/clock"
import { workloadPollMs } from "@/lib/intervals"
import { devPodsPath, updateDevPodInventory } from "@/lib/devpod-inventory"
import { defaultPolicy, describePolicy, idleCountdown, minutes, policyOf, runtimeCountdown, runtimeLimitValue, type DevPodPolicy } from "@/lib/devpod-policy"
import { isDevPodSettled, isDevPodStopped } from "@/lib/status"
import { formatCPU, formatDate, formatMemory, number } from "@/lib/format"
import type { DevPodInfo, FlavorInfo, ImageInfo, WorkloadMetrics } from "@/lib/types"
import { WorkloadDetail } from "./workload-details"
import { BindingFields, FlavorField, StorageFields, initialBinding, readBindings, readStorageForm, validateCatalogBinding } from "./workload-create"


export function CreateDevPod({ group, onCreated, initial, binding, onBindingClose }: {
  group?: string; onCreated: (pod: DevPodInfo) => void; initial?: DevPodInfo
  binding?: string; onBindingClose?: () => void
}) {
  const [open, setOpen] = useState(false)
  const button = useRef<HTMLButtonElement>(null)
  const created = useRef(false)
  return <>
    <Button ref={button} size="sm" variant={initial ? "outline" : "default"} onClick={() => {
      created.current = false
      setOpen(true)
    }}>{initial ? "Clone" : <><Plus />Create DevPod</>}</Button>
    {(open || binding) && <CreateDevPodDialog key={binding ? `${group}:${binding}` : undefined} group={group} initial={initial} binding={binding} onCreated={(pod) => {
      created.current = true
      onCreated(pod)
    }} onClose={() => {
      setOpen(false)
      if (binding && !created.current) onBindingClose?.()
    }} onCloseAutoFocus={(event) => {
      event.preventDefault()
      if (!created.current) button.current?.focus()
    }} />}
  </>
}

// parsePorts reads the comma-separated ports field shared by create and edit: unique
// integers between 1024 and 65535, an empty input clearing every port.
function parsePorts(input: string): number[] {
  const ports = input ? input.split(",").map((part) => Number(part.trim())) : []
  if (ports.some((port) => !Number.isInteger(port) || port < 1024 || port > 65535) || new Set(ports).size !== ports.length) {
    throw new Error("Ports must be unique integers between 1024 and 65535.")
  }
  return ports
}

function samePorts(a: number[], b: number[]): boolean {
  return a.length === b.length && a.every((port, i) => port === b[i])
}

// portsEdited reports whether the field's parsed list differs from the pod's. A
// formatting-only edit parses to the same list and counts as unchanged; an unparsable
// one counts as changed so submit surfaces the validation error.
function portsEdited(input: string, current: number[]): boolean {
  try {
    return !samePorts(parsePorts(input), current)
  } catch {
    return true
  }
}

function CreateDevPodDialog({ group, initial, binding, onCreated, onClose, onCloseAutoFocus }: { group?: string; initial?: DevPodInfo; binding?: string; onCreated: (pod: DevPodInfo) => void; onClose: () => void; onCloseAutoFocus: (event: Event) => void }) {
  const client = useQueryClient()
  const images = useQuery<ImageInfo[] | null>("/api/v1/images")
  const flavors = useDevPodFlavors()
  const [policy, setPolicy] = useState(() => initial ? policyOf(initial) : defaultPolicy)
  return <FormDialog title="Create DevPod" submit="Create DevPod" onClose={onClose} onCloseAutoFocus={onCloseAutoFocus}
    onSubmit={async (form) => {
      const name = formText(form, "name")
      const image = formText(form, "image")
      const flavor = formText(form, "flavor")
      if (!image || !flavor) throw new Error("Select an image and flavor.")
      const ports = parsePorts(formText(form, "ports"))
      const idleTimeout = policy.onIdle === "off" ? undefined : minutes(policy.idleTimeout, "Idle timeout")
      const maxRuntime = runtimeLimitValue(policy.maxRuntime, "Max runtime")
      const bindings = readBindings(form)
      await validateCatalogBinding(bindings, binding, group)
      const storage = readStorageForm(form)
      const response = await mutate(devPodsPath, "POST", {
        ...(group && { group }), ...(name && { name }), image, flavor, ...(bindings.length > 0 && { bindings }), ...(ports.length > 0 && { ports }),
        ...(policy.onIdle !== "stop" && { on_idle: policy.onIdle }), ...(idleTimeout && { idle_timeout_minutes: idleTimeout }),
        ...(maxRuntime !== undefined && { max_runtime_minutes: maxRuntime }), ...storage,
      })
      const pod: DevPodInfo = await response.json()
      await updateDevPodInventory(client, pod, false)
      onCreated(pod)
    }}>
    <TextField label="Name" name="name" placeholder="Auto-generated" />
    <QueryState query={images}>
      <Combobox name="image" label="Image" defaultValue={initial?.clone_config?.image ?? images.data?.find((item) => item.name === initial?.image || item.image === initial?.image)?.name} options={(images.data ?? []).map((image) => ({ value: image.name, description: image.image, keywords: [image.image] }))} />
    </QueryState>
    <QueryState query={flavors}>
      <FlavorField flavors={flavors.data ?? []} initial={initial?.flavor} />
    </QueryState>
    <TextField label="Ports" name="ports" defaultValue={initial?.ports?.join(", ")} placeholder="Image defaults, or e.g. 8888, 8080" />
    <BindingFields group={group} initial={initial?.clone_config?.bindings ?? initialBinding(binding)} datasetNames={initial?.clone_config?.datasets} />
    <StorageFields />
    <PolicyFields policy={policy} onChange={setPolicy} />
  </FormDialog>
}

function PolicyFields({ policy, onChange }: { policy: DevPodPolicy; onChange: (policy: DevPodPolicy) => void }) {
  const set = (field: keyof DevPodPolicy) => (event: ChangeEvent<HTMLInputElement>) =>
    onChange({ ...policy, [field]: event.target.value })
  const runtimeMode = policy.maxRuntime === "off" ? "off" : policy.maxRuntime ? "limit" : "default"
  return <>
    <Field label="Idle policy">{(id) => <Select value={policy.onIdle} onValueChange={(onIdle) => onChange({ ...policy, onIdle })}>
      <SelectTrigger id={id} className="w-full"><SelectValue /></SelectTrigger>
      <SelectContent>
        <SelectItem value="stop">Stop</SelectItem>
        <SelectItem value="delete">Delete</SelectItem>
        <SelectItem value="off">Off</SelectItem>
      </SelectContent>
    </Select>}</Field>
    {policy.onIdle !== "off" && <TextField label="Idle timeout (minutes)" type="number" min={1} step={1}
      placeholder="Platform default" value={policy.idleTimeout} onChange={set("idleTimeout")} />}
    <Field label="Max runtime">{(id) => <Select value={runtimeMode}
      onValueChange={(mode) => onChange({ ...policy, maxRuntime: mode === "off" ? "off" : "" })}>
      <SelectTrigger id={id} className="w-full"><SelectValue /></SelectTrigger>
      <SelectContent>
        <SelectItem value="default">Platform default</SelectItem>
        <SelectItem value="limit">Limit</SelectItem>
        <SelectItem value="off">Off</SelectItem>
      </SelectContent>
    </Select>}</Field>
    {runtimeMode !== "off" && <TextField label="Max runtime (minutes)" type="number" min={1} step={1}
      placeholder="Platform default" value={policy.maxRuntime} onChange={set("maxRuntime")} />}
  </>
}

function useDevPodFlavors() {
  const query = useQuery<FlavorInfo[] | null>("/api/v1/flavors")
  return { ...query, data: query.data?.filter((flavor) => flavor.supported_kinds?.includes("devpod")) }
}

const flavorOption = (flavor: FlavorInfo) => ({
  value: flavor.name, description: [flavor.cpu && `${flavor.cpu} CPU`, flavor.memory, flavor.gpu && `${flavor.gpu} GPU`].filter(Boolean).join(" / "),
})

export function DevPodDetail({ path, group, onCreated }: { path: string; group?: string; onCreated: (pod: DevPodInfo) => void }) {
  const [deleted, setDeleted] = useState(false)
  // Start, stop and resize converge on their own; the drawer polls until the pod settles, and
  // otherwise leaves the refreshes to the event stream.
  const query = useQuery<DevPodInfo>(path, get, {
    refetchInterval: ({ state }) => state.data && !isDevPodSettled(state.data) ? workloadPollMs : false,
  })
  const now = useMinuteClock()
  if (deleted) return <Navigate replace to="/workloads/devpods" />

  return <WorkloadDetail<DevPodInfo> path={path} query={query}
    statusDetail={query.data?.stop_reason ? <Status value={query.data.stop_reason} /> : undefined}>{(pod) => <>
    <div className="flex flex-wrap items-center gap-2" role="group" aria-label="DevPod actions">
      <CreateDevPod group={group} initial={pod} onCreated={onCreated} />
      <DevPodActions key={pod.uid} pod={pod} path={path} onDeleted={() => setDeleted(true)} />
    </div>
    <dl className="grid gap-3 sm:grid-cols-2">
      <DetailField label="Image">{pod.image}</DetailField>
      <DetailField label="Flavor">{pod.flavor}</DetailField>
      <DetailField label="Ports">{pod.ports?.length ? <ul className="flex flex-wrap gap-x-3 gap-y-1">
        {pod.ports.map((port) => <li key={port}>{(pod.status === "Running" || pod.stop_reason === "idle") ? <a
          href={`/auth/app-redirect?${new URLSearchParams({ devpod: pod.name, port: String(port) })}`}
          target="_blank" rel="noopener noreferrer" aria-label={`Open port ${port}`}
          className="inline-flex items-center gap-1 hover:underline underline-offset-4">
          {port}<ArrowUpRight className="size-3" aria-hidden="true" />
        </a> : port}</li>)}
      </ul> : "None"}</DetailField>
      <DetailField label="Idle policy">{describePolicy(pod)}</DetailField>
      <DetailField label="Idle in">{idleCountdown(pod, now)}</DetailField>
      <DetailField label="Runtime left">{runtimeCountdown(pod, now)}</DetailField>
    </dl>
    <DevPodCommands name={pod.name} />
    <DevPodMetrics path={`${path}/metrics`} />
  </>}</WorkloadDetail>
}

function DevPodCommands({ name }: { name: string }) {
  const command = `heph dev exec --sync ${name} --`
  const [failed, setFailed] = useState(false)
  return <div role="group" aria-label="DevPod commands" className="space-y-2">
    <div className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-3 rounded-lg border px-3 py-2">
      <code className="select-all whitespace-pre-wrap text-xs [overflow-wrap:anywhere] sm:text-sm">{command}</code>
      <Button size="icon-sm" variant="ghost" aria-label="Copy sync command" onClick={() => void copyWithToast(command).then((copied) => setFailed(!copied))}>
        <Copy />
      </Button>
    </div>
    {failed && <ErrorAlert>Clipboard access failed. Select the text to copy it manually.</ErrorAlert>}
  </div>
}

type Action = "Start" | "Stop" | "Resize" | "Edit" | "Delete"

function refreshDevPod(client: ReturnType<typeof useQueryClient>, path: string) {
  invalidateWorkloadCounts(client)
  return Promise.all([
    client.invalidateQueries({ queryKey: ["api", devPodsPath] }),
    client.invalidateQueries({ queryKey: ["api", path] }),
    client.invalidateQueries({ queryKey: ["api", `${path}/metrics`] }),
  ])
}

function DevPodActions({ pod, path, onDeleted }: { pod: DevPodInfo; path: string; onDeleted: () => void }) {
  const client = useQueryClient()
  const [action, setAction] = useState<Action>()
  const trigger = useRef<HTMLButtonElement>(null)
  const menu = useRef<HTMLButtonElement>(null)
  const stopped = isDevPodStopped(pod)
  // The server refuses to start a billing-held DevPod, so it gets no Start button at all.
  const startable = pod.stop_reason !== "billing_hold"
  // The action row itself lives in DevPodDetail, which adds the Clone button to it.
  return <>
    {(!stopped || startable) && <Button size="sm" onClick={(event) => {
      trigger.current = event.currentTarget
      setAction(stopped ? "Start" : "Stop")
    }}>{stopped ? <><Play />Start</> : <><Square />Stop</>}</Button>}
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger asChild><Button ref={menu} size="icon-sm" variant="outline" aria-label="More DevPod actions"><Ellipsis /></Button></DropdownMenuTrigger>
      <DropdownMenuContent align="start">
        <DropdownMenuItem onSelect={() => { trigger.current = menu.current; setAction("Resize") }}><Scaling />Resize</DropdownMenuItem>
        <DropdownMenuItem onSelect={() => { trigger.current = menu.current; setAction("Edit") }}><Pencil />Edit</DropdownMenuItem>
        <DropdownMenuItem variant="destructive" disabled={!pod.uid}
          onSelect={() => { trigger.current = menu.current; setAction("Delete") }}><Trash2 />Delete</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
    <Button size="icon-sm" variant="ghost" aria-label="Refresh DevPod" title="Refresh DevPod"
      onClick={() => void refreshDevPod(client, path)}><RefreshCw /></Button>
    {action && <DevPodActionDialog action={action} pod={pod} path={path} onDeleted={onDeleted}
      onClose={() => setAction(undefined)} onCloseAutoFocus={(event) => {
        event.preventDefault()
        if (trigger.current?.isConnected) trigger.current.focus()
      }} />}
  </>
}

function DevPodActionDialog({ action, pod, path, onClose, onCloseAutoFocus, onDeleted }: {
  action: Action; pod: DevPodInfo; path: string; onClose: () => void; onCloseAutoFocus: (event: Event) => void; onDeleted: () => void
}) {
  const client = useQueryClient()
  const current = policyOf(pod)
  const [policy, setPolicy] = useState(current)
  const currentPorts = pod.ports ?? []
  const [ports, setPorts] = useState(currentPorts.join(", "))
  // The ports comparison is on the parsed list: a formatting-only edit must not enable
  // the button and send a PATCH the server would refuse as empty.
  const unchanged = policy.onIdle === current.onIdle && policy.idleTimeout === current.idleTimeout &&
    policy.maxRuntime === current.maxRuntime && !portsEdited(ports, currentPorts)
  return <FormDialog title={`${action} ${pod.name}${action === "Delete" ? "?" : ""}`} submit={action} destructive={action === "Delete"}
    submitDisabled={action === "Edit" && unchanged}
    onClose={onClose} onCloseAutoFocus={onCloseAutoFocus} onSubmit={async (form) => {
      if (action === "Resize") {
        const flavor = formText(form, "flavor")
        if (!flavor || flavor === pod.flavor) throw new Error("Select a different flavor.")
        await mutate(path, "PATCH", { flavor })
      } else if (action === "Edit") {
        // A cleared limit sends zero, which restores the platform default; "off" sends -1.
        // Ports ride the same PATCH and take effect without a restart; a formatting-only
        // edit parses to the same list and sends nothing.
        const nextPorts = parsePorts(ports)
        await mutate(path, "PATCH", {
          ...(policy.onIdle !== current.onIdle && { on_idle: policy.onIdle }),
          ...(policy.onIdle !== "off" && policy.idleTimeout !== current.idleTimeout &&
            { idle_timeout_minutes: minutes(policy.idleTimeout, "Idle timeout") ?? 0 }),
          ...(policy.maxRuntime !== current.maxRuntime && { max_runtime_minutes: runtimeLimitValue(policy.maxRuntime, "Max runtime") ?? 0 }),
          ...(!samePorts(nextPorts, currentPorts) && { ports: nextPorts }),
        })
      } else if (action === "Delete") {
        await mutate(`${path}?${new URLSearchParams({ uid: pod.uid })}`, "DELETE")
        await updateDevPodInventory(client, pod, true)
        invalidateWorkloadCounts(client)
        await Promise.all([path, `${path}/metrics`].map((endpoint) =>
          client.invalidateQueries({ queryKey: ["api", endpoint], refetchType: "none" }),
        ))
        onDeleted()
        return
      } else {
        await mutate(`${path}/${action.toLowerCase()}`, "POST")
      }
      await refreshDevPod(client, path)
    }}>
    {action === "Resize" && <ResizeFlavor current={pod.flavor} />}
    {action === "Edit" && <>
      <PolicyFields policy={policy} onChange={setPolicy} />
      <TextField label="Ports" name="ports" value={ports} onChange={(event) => setPorts(event.target.value)}
        placeholder="e.g. 8888, 8080; empty clears every port" />
    </>}
  </FormDialog>
}

function ResizeFlavor({ current }: { current: string }) {
  const flavors = useDevPodFlavors()
  return <QueryState query={flavors}>
    <Combobox name="flavor" label="Flavor" options={flavors.data?.filter((flavor) => flavor.name !== current).map(flavorOption) ?? []} />
    <p className="text-xs text-muted-foreground">Changing the flavor restarts the DevPod.</p>
  </QueryState>
}

function DevPodMetrics({ path }: { path: string }) {
  const query = useQuery<WorkloadMetrics>(path)
  const pod = query.data?.pods?.[0]
  const sample = pod?.sample
  return <section className="space-y-2 border-t pt-3">
    <h3 className="text-heading font-semibold">Metrics</h3>
    <QueryState query={query}>
      {sample ? <>
        <dl className="grid grid-cols-3 gap-3">
          <DetailField label="CPU">{formatCPU(sample.cpu_millicores)}</DetailField>
          <DetailField label="Memory">{formatMemory(sample.memory_bytes)}</DetailField>
          <DetailField label="GPU utilization">{sample.gpu_utilization_percent == null ? "Not sampled" : `${number(sample.gpu_utilization_percent)}%`}</DetailField>
        </dl>
        <time className="block text-xs text-muted-foreground" dateTime={sample.sampled_at}>{formatDate(sample.sampled_at, { seconds: true })}</time>
      </> : <p role="status" className="text-sm text-muted-foreground">{pod?.status === "disabled" ? "Metrics collection disabled" : "No metrics sample yet"}</p>}
    </QueryState>
  </section>
}
