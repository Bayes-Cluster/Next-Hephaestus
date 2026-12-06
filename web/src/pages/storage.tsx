import { useRef, useState } from "react"
import { Ellipsis, Plus } from "lucide-react"
import { Link } from "react-router"
import { Choice, ConfirmDialog, FormDialog, PageToolbar, QuantityField, QueryState, Status, TextField, formText, memoryUnits, quantityText } from "@/components/dashboard"
import { DataTable, dataTableColumns } from "@/components/data-table"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { ApiError, messageOf, mutate, resource, useQuery } from "@/lib/api"
import { formatMemory, quantity } from "@/lib/format"
import type { StorageClass } from "@/lib/types"
import { PatchSecretDialog, readSecrets, SetSecretDialog, type SecretMetadata } from "./secrets"

type Volume = {
  name: string
  size: string
  actual_size: string
  resize_status: string
  storage_class: string
  access_mode: string
  phase: string
  mounted_by: { kind: string; name: string; stopped?: boolean }[]
}

type StorageDialog = { action: "create" | "set" }
  | { action: "expand"; volume: Volume }
  | { action: "delete"; volume: Volume }
  | { action: "patch-secret"; name: string; keys: string[] }
  | { action: "delete-secret"; name: string }

type DialogControls = { onClose: () => void; onCloseAutoFocus: (event: Event) => void }

const volumesPath = "/api/v1/volumes"
const accessModes = ["ReadWriteOnce", "ReadWriteOncePod", "ReadWriteMany", "ReadOnlyMany"]

// CreateVolume asks for a size as a number and a unit. The StorageClass and the access mode are
// picked from the classes the server allows. Leaving them at the default sends neither, so the
// server applies the default class and its first access mode.
function CreateVolume({ classes, error, controls, onCreated }: {
  classes: StorageClass[]; error?: string; controls: DialogControls; onCreated: () => void
}) {
  const [storageClass, setStorageClass] = useState("")
  const [accessMode, setAccessMode] = useState("")
  const defaultClass = classes.find((item) => item.default)
  const selected = classes.find((item) => item.name === storageClass || storageClass === "" && item.default)
  const modes = selected?.access_modes ?? accessModes
  return <FormDialog title="Create volume" submit="Create volume" {...controls} onSubmit={async (form) => {
    const storageClass = formText(form, "storage_class")
    const accessMode = formText(form, "access_mode")
    await mutate(volumesPath, "POST", {
      name: formText(form, "name"), size: quantityText(form, "size"),
      ...(storageClass && { storage_class: storageClass }),
      ...(accessMode && { access_mode: accessMode }),
    })
    onCreated()
  }}>
    <TextField name="name" label="Name" required />
    <QuantityField name="size" label="Size" units={memoryUnits} required />
    <Choice label="Storage class" name="storage_class" value={storageClass} options={[
      { value: "", label: defaultClass ? `Default (${defaultClass.name})` : "Default" },
      ...classes.filter((item) => !item.default).map((item) => ({ value: item.name, label: item.description ? `${item.name} — ${item.description}` : item.name })),
    ]} onChange={(value) => { setStorageClass(value); setAccessMode("") }} />
    <Choice label="Access mode" name="access_mode" value={accessMode} options={[
      { value: "", label: `Default${modes[0] ? ` (${modes[0]})` : ""}` },
      ...modes.map((mode) => ({ value: mode, label: mode })),
    ]} onChange={setAccessMode} />
    {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
  </FormDialog>
}

const volumeColumn = dataTableColumns<Volume>()
const workloadCollections: Record<string, string> = {
  devpod: "devpods", job: "jobs", jobset: "jobs", workflow: "workflows",
}
const volumeColumns = volumeColumn.columns([
  volumeColumn.accessor("name", { header: "Name", meta: { className: "font-medium" } }),
  volumeColumn.accessor((volume) => quantity(volume.size), {
    id: "capacity", header: "Requested size", cell: ({ row }) => formatMemory(row.original.size),
  }),
  volumeColumn.accessor((volume) => quantity(volume.actual_size), {
    id: "actual", header: "Actual size", cell: ({ row }) => formatMemory(row.original.actual_size),
  }),
  volumeColumn.accessor("storage_class", { header: "Storage class" }),
  volumeColumn.accessor("access_mode", { header: "Access mode" }),
  volumeColumn.accessor("phase", { header: "Status", cell: ({ row }) => <>
    <Status value={row.original.phase} />
    {row.original.resize_status !== "none" && <Badge variant="outline" className="ml-1">{row.original.resize_status === "resizing" ? "resizing" : "resize pending"}</Badge>}
  </> }),
  volumeColumn.display({ id: "mounted_by", header: "Mounted by", cell: ({ row }) => {
    const mounts = row.original.mounted_by
    return mounts.length ? <ul aria-label="Workloads using this volume">
      {mounts.map(({ kind, name, stopped }) => {
        const collection = workloadCollections[kind]
        return <li key={`${kind}/${name}`}>
          {collection ? <Link className="text-primary underline underline-offset-4"
            to={`/workloads/${collection}/${encodeURIComponent(name)}`}>{kind}/{name}</Link> : `${kind}/${name}`}
          {stopped && <span className="text-muted-foreground"> (stopped)</span>}
        </li>
      })}
    </ul> : <span className="text-muted-foreground">—</span>
  } }),
])

const secretColumn = dataTableColumns<SecretMetadata>()
const secretColumns = secretColumn.columns([
  secretColumn.accessor("name", { header: "Name", meta: { className: "font-medium" } }),
  secretColumn.display({ id: "keys", header: "Keys", meta: { className: "w-full whitespace-normal" }, cell: ({ row }) => {
    const { name, keys } = row.original
    return keys.length ? <ul aria-label={`Keys for ${name}`} className="flex flex-wrap gap-1">
      {keys.map((key) => <li key={key} className="min-w-0 max-w-full">
        <Badge variant="secondary" className="h-auto max-w-full whitespace-normal wrap-anywhere font-mono">{key}</Badge>
      </li>)}
    </ul> : <span className="text-muted-foreground">—</span>
  } }),
])

export function Storage() {
  const [tab, setTab] = useState("volumes")
  const showVolumes = tab === "volumes"
  const volumes = useQuery<Volume[]>(volumesPath, undefined, { enabled: showVolumes })
  const secrets = useQuery("/api/v1/secrets", readSecrets, { enabled: !showVolumes })
  const classes = useQuery<StorageClass[]>("/api/v1/storage-classes", undefined, { enabled: showVolumes })
  const query = showVolumes ? volumes : secrets
  const [dialog, setDialog] = useState<StorageDialog>()
  const primary = useRef<HTMLButtonElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)

  function openDialog(next: StorageDialog, button: HTMLButtonElement | null) {
    trigger.current = button
    setDialog(next)
  }

  const dialogControls = {
    onClose: () => setDialog(undefined),
    onCloseAutoFocus: (event: Event) => {
      event.preventDefault()
      const button = trigger.current
      if (button?.isConnected && !button.disabled) button.focus()
      else primary.current?.focus()
    },
  }

  const deletion = dialog?.action === "delete" || dialog?.action === "delete-secret" ? dialog : undefined
  const deleteVolume = deletion?.action === "delete"
  const deleteName = deletion?.action === "delete" ? deletion.volume.name : deletion?.name

  return <Tabs value={tab} onValueChange={setTab}>
    <PageToolbar primary={<TabsList aria-label="Storage & Secrets">
      <TabsTrigger value="volumes">Volumes</TabsTrigger>
      <TabsTrigger value="secrets">Secrets</TabsTrigger>
    </TabsList>} actions={<Button ref={primary} size="sm" disabled={query.loading && !query.data}
      onClick={(event) => openDialog({ action: showVolumes ? "create" : "set" }, event.currentTarget)}>
      <Plus />{showVolumes ? "Create volume" : "Set secret"}
    </Button>} />
    <span role="status" className="sr-only">{query.data && query.refreshing && "Refreshing…"}</span>
    <TabsContent value="volumes" className="min-w-0">
      <QueryState query={volumes}>
        <DataTable columns={volumeColumns} data={volumes.data} rowId={(volume) => volume.name} empty="No volumes"
          actions={{ render: (volume) => {
            const disabled = volumes.loading || volume.phase === "Terminating"
            // A StorageClass without expansion cannot grow; every reference being a stopped
            // DevPod leaves the volume deletable, since the deletion clears those mounts.
            const expandable = classes.data?.find((item) => item.name === volume.storage_class)?.allow_expansion ?? true
            const blocked = volume.mounted_by.some((use) => !use.stopped)
            return <div className="flex justify-end gap-1">
              <Button size="sm" variant="outline" aria-label={`Expand ${volume.name}`} disabled={disabled || !expandable}
                onClick={(event) => openDialog({ action: "expand", volume }, event.currentTarget)}>Expand</Button>
              <DeleteMenu name={volume.name} disabled={disabled || blocked}
                onDelete={(button) => openDialog({ action: "delete", volume }, button)} />
            </div>
          } }} />
      </QueryState>
    </TabsContent>
    <TabsContent value="secrets" className="min-w-0">
      <QueryState query={secrets}>
        <DataTable columns={secretColumns} data={secrets.data} rowId={(secret) => secret.name} empty="No secrets"
          actions={{ render: (secret) => <div className="flex justify-end gap-1">
            <Button size="sm" variant="outline" aria-label={`Patch ${secret.name}`} disabled={secrets.loading}
              onClick={(event) => openDialog({ action: "patch-secret", name: secret.name, keys: secret.keys }, event.currentTarget)}>Patch</Button>
            <DeleteMenu name={secret.name} disabled={secrets.loading}
              onDelete={(button) => openDialog({ action: "delete-secret", name: secret.name }, button)} />
          </div> }} />
      </QueryState>
    </TabsContent>
    {dialog?.action === "create" && <CreateVolume classes={classes.data ?? []} error={classes.error} controls={dialogControls}
      onCreated={() => void volumes.refetch()} />}
    {dialog?.action === "expand" && <FormDialog title={`Expand ${dialog.volume.name}`} submit="Expand volume"
      description={`Current requested size is ${formatMemory(dialog.volume.size)}.`} {...dialogControls}
      onSubmit={async (form) => {
        await mutate(resource("volumes", dialog.volume.name), "PATCH", { size: quantityText(form, "size") })
        void volumes.refetch()
      }}>
      <QuantityField name="size" label="New size" units={memoryUnits} defaultValue={dialog.volume.size} required />
    </FormDialog>}
    {dialog?.action === "set" && <SetSecretDialog {...dialogControls} onSaved={() => void secrets.refetch()} />}
    {dialog?.action === "patch-secret" && <PatchSecretDialog name={dialog.name} keys={dialog.keys} {...dialogControls}
      onSaved={() => void secrets.refetch()} />}
    {deleteName && <ConfirmDialog title={`Delete ${deleteName}?`} submit={deleteVolume ? "Delete volume" : "Delete secret"}
      description={deleteVolume ? "Deleting the volume can permanently remove its data." : undefined} {...dialogControls}
      onConfirm={async () => {
        try {
          await mutate(resource(deleteVolume ? "volumes" : "secrets", deleteName), "DELETE")
        } catch (error) {
          // The referenced-secret refusal names its reason, and that message is safe to show;
          // any other failure may echo values, so it keeps the generic text.
          if (deleteVolume) throw error
          if (error instanceof ApiError && error.status === 409) throw new Error(messageOf(error))
          throw new Error("Could not delete secret.")
        }
        trigger.current = null
        void (deleteVolume ? volumes : secrets).refetch()
      }} />}
  </Tabs>
}

function DeleteMenu({ name, disabled, onDelete }: {
  name: string; disabled: boolean; onDelete: (button: HTMLButtonElement | null) => void
}) {
  const button = useRef<HTMLButtonElement>(null)
  const openingDialog = useRef(false)
  return <DropdownMenu>
    <DropdownMenuTrigger asChild>
      <Button ref={button} size="icon-sm" variant="ghost" aria-label={`Actions for ${name}`}><Ellipsis /></Button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="end" onCloseAutoFocus={(event) => {
      if (openingDialog.current) event.preventDefault()
      openingDialog.current = false
    }}>
      <DropdownMenuItem variant="destructive" disabled={disabled} onSelect={() => {
        openingDialog.current = true
        onDelete(button.current)
      }}>Delete</DropdownMenuItem>
    </DropdownMenuContent>
  </DropdownMenu>
}
