import { useRef, useState } from "react"
import { Ellipsis, Plus, RefreshCw } from "lucide-react"
import { Link } from "react-router"
import { Choice, ConfirmDialog, ErrorAlert, FormDialog, PageToolbar, QuantityField, QueryState, Status, TextField, formText, memoryUnits, quantityText } from "@/components/dashboard"
import { DataTable, dataTableColumns } from "@/components/data-table"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { ApiError, messageOf, mutate, resource, useQuery } from "@/lib/api"
import { formatBytes, formatMemory, quantity } from "@/lib/format"
import { convergencePollMs } from "@/lib/intervals"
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
  | { action: "delete-data"; path: string; recursive: boolean }
  | { action: "delete-source"; name: string }
  | { action: "bind-credential" }
  | { action: "unbind-credential"; host: string }
  | { action: "create-source" | "create-export" }

type DataObject = { path: string; size: number }
type DataListing = { objects: DataObject[]; prefixes: string[] }
type StorageSource = { name: string; endpoint: string; bucket: string; region?: string; prefix?: string; secret_name: string }
type DataExport = { id: string; source_type: string; source_name: string; source_path: string; destination: string; status: string; attempts: number; error_message?: string; created_at: string; updated_at: string }
type GitCredential = { host: string; secret_name: string }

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

// BindGitCredential ties an external Git host to a vault secret holding its username and token;
// clones of that host read the secret, never a plaintext token in a request.
function BindGitCredential({ secrets, controls, onCreated }: {
  secrets: SecretMetadata[]; controls: DialogControls; onCreated: () => void
}) {
  const [secret, setSecret] = useState("")
  return <FormDialog title="Bind Git host" submit="Bind host" {...controls} onSubmit={async (form) => {
    if (!secret) throw new Error("Pick a credential secret.")
    await mutate("/api/v1/git-credentials", "POST", { host: formText(form, "host"), secret_name: secret })
    onCreated()
  }}>
    <TextField name="host" label="Git host" placeholder="github.com" required autoComplete="off" />
    <Choice label="Credential secret" value={secret} options={secrets.map(({ name }) => ({ value: name, label: name }))} onChange={setSecret} />
  </FormDialog>
}

const volumeColumn = dataTableColumns<Volume>()
const workloadCollections: Record<string, string> = {
  devpod: "devpods", job: "jobs", workflow: "workflows",
}

// CreateSource registers an external S3 source; its credentials live in a tenant secret.
function CreateSource({ secrets, controls, onCreated }: {
  secrets: SecretMetadata[]; controls: DialogControls; onCreated: () => void
}) {
  const [secret, setSecret] = useState("")
  return <FormDialog title="Add storage source" submit="Add source" {...controls} onSubmit={async (form) => {
    if (!secret) throw new Error("Pick an access secret.")
    const region = formText(form, "region")
    await mutate("/api/v1/storage-sources", "POST", {
      name: formText(form, "name"), bucket: formText(form, "bucket"), endpoint: formText(form, "endpoint"),
      prefix: formText(form, "prefix"), ...(region && { region }), secret_name: secret,
    })
    onCreated()
  }}>
    <TextField name="name" label="Name" required />
    <TextField name="bucket" label="Bucket" required />
    <TextField name="endpoint" label="S3 endpoint" placeholder="https://s3.example.com" required />
    <TextField name="region" label="Region" placeholder="us-east-1" />
    <TextField name="prefix" label="Prefix" />
    <Choice label="Access secret" value={secret} options={secrets.map(({ name }) => ({ value: name, label: name }))} onChange={setSecret} />
  </FormDialog>
}

// CreateExport ships a workspace or volume path to object storage asynchronously: platform
// object storage takes an s3:// tenant-relative prefix, an external source an ext-s3:// one.
function CreateExport({ controls, onCreated }: { controls: DialogControls; onCreated: () => void }) {
  const [kind, setKind] = useState("workspace")
  const [volume, setVolume] = useState("")
  const volumes = useQuery<Volume[]>(volumesPath, undefined, { enabled: kind === "volume" })
  return <FormDialog title="New export" submit="Export" {...controls} onSubmit={async (form) => {
    if (kind === "volume" && !volume) throw new Error("Pick a volume.")
    const path = formText(form, "path").replace(/^\//, "")
    const from = kind === "workspace" ? `workspace:/${path}` : `vol:${volume}:/${path}`
    await mutate("/api/v1/exports", "POST", { from, to: formText(form, "to") })
    onCreated()
  }}>
    <Choice label="Source" value={kind} options={[{ value: "workspace", label: "Workspace" }, { value: "volume", label: "Volume" }]} onChange={setKind} />
    {kind === "volume" && <Choice label="Volume" value={volume} options={(volumes.data ?? []).filter(({ phase }) => phase === "Bound")
      .map(({ name }) => ({ value: name, label: name }))} onChange={setVolume} />}
    <TextField name="path" label="Path" required placeholder="/results" />
    <TextField name="to" label="Destination" required placeholder="s3://bucket/prefix" />
  </FormDialog>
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

const dataColumn = dataTableColumns<DataObject & { prefix: boolean }>()
const dataColumns = dataColumn.columns([
  dataColumn.accessor("path", { header: "Path", meta: { className: "font-medium w-full whitespace-normal" } }),
  dataColumn.accessor("size", { header: "Size", cell: ({ row }) => formatBytes(row.original.size) }),
])

const sourceColumn = dataTableColumns<StorageSource>()
const sourceColumns = sourceColumn.columns([
  sourceColumn.accessor("name", { header: "Name", meta: { className: "font-medium" } }),
  sourceColumn.accessor("endpoint", { header: "Endpoint", meta: { className: "w-full whitespace-normal" } }),
  sourceColumn.accessor((source) => [source.bucket, source.prefix].filter(Boolean).join("/"), {
    id: "bucket", header: "Bucket", meta: { className: "whitespace-normal" } }),
  sourceColumn.accessor("secret_name", { header: "Secret" }),
])

const gitCredentialColumn = dataTableColumns<GitCredential>()
const gitCredentialColumns = gitCredentialColumn.columns([
  gitCredentialColumn.accessor("host", { header: "Git host", meta: { className: "font-medium" } }),
  gitCredentialColumn.accessor("secret_name", { header: "Secret" }),
])

const exportColumn = dataTableColumns<DataExport>()
const exportColumns = exportColumn.columns([
  exportColumn.accessor((row) => `${row.source_type}:${row.source_name}${row.source_path}`, {
    id: "source", header: "Source", meta: { className: "w-full whitespace-normal" } }),
  exportColumn.accessor("destination", { header: "Destination", meta: { className: "whitespace-normal" } }),
  exportColumn.accessor("status", { header: "Status", cell: ({ getValue }) => <Status value={getValue()} /> }),
  exportColumn.display({ id: "attempts", header: "Attempts", cell: ({ row }) => {
    const { attempts, error_message: failure } = row.original
    return <div className="min-w-0">
      <span className="text-muted-foreground">{attempts > 0 ? attempts : "—"}</span>
      {failure && <p className="line-clamp-2 max-w-64 text-xs text-muted-foreground wrap-anywhere">{failure}</p>}
    </div>
  } }),
])

export function Storage() {
  const [tab, setTab] = useState("volumes")
  const showVolumes = tab === "volumes"
  // A resizing or pending volume changes on the cluster's own schedule, so the tab polls
  // until every volume is settled.
  const volumes = useQuery<Volume[]>(volumesPath, undefined, { enabled: showVolumes, refetchInterval: (query) =>
    query.state.data?.some((volume) => volume.phase === "Pending" || volume.resize_status !== "none") ? convergencePollMs : false })
  const secrets = useQuery("/api/v1/secrets", readSecrets, { enabled: tab === "secrets" || tab === "sources" || tab === "git" })
  const classes = useQuery<StorageClass[]>("/api/v1/storage-classes", undefined, { enabled: showVolumes })
  // One recursive listing is the page the tenant objects live behind; prefixes flatten into it.
  const data = useQuery<DataListing>("/api/v1/data?recursive=true", undefined, { enabled: tab === "data" })
  const sources = useQuery<StorageSource[]>("/api/v1/storage-sources", undefined, { enabled: tab === "sources" })
  const exports = useQuery<DataExport[]>("/api/v1/exports", undefined, { enabled: tab === "exports" })
  const gitCredentials = useQuery<GitCredential[]>("/api/v1/git-credentials", undefined, { enabled: tab === "git" })
  const query = showVolumes ? volumes : tab === "secrets" ? secrets : tab === "data" ? data : tab === "sources" ? sources : tab === "git" ? gitCredentials : exports
  const [dialog, setDialog] = useState<StorageDialog>()
  const [actionError, setActionError] = useState("")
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
      <TabsTrigger value="data">Data</TabsTrigger>
      <TabsTrigger value="sources">Sources</TabsTrigger>
      <TabsTrigger value="git">Git</TabsTrigger>
      <TabsTrigger value="exports">Exports</TabsTrigger>
    </TabsList>} actions={<Button ref={primary} size="sm" disabled={query.loading && !query.data}
      onClick={(event) => {
        // The primary action belongs to the tab it creates in; the data tab refreshes instead.
        if (tab === "data") { query.refetch().then(() => {}); return }
        openDialog({ action: showVolumes ? "create" : tab === "secrets" ? "set" : tab === "sources" ? "create-source"
          : tab === "git" ? "bind-credential" : "create-export" }, event.currentTarget)
      }}>
      {tab === "data" ? <RefreshCw /> : <Plus />}{showVolumes ? "Create volume" : tab === "secrets" ? "Set secret"
        : tab === "sources" ? "Add source" : tab === "git" ? "Bind host" : "New export"}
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
    <TabsContent value="data" className="min-w-0">
      <QueryState query={data}>
        <DataTable columns={dataColumns} rowId={(object) => `${object.prefix ? "*" : ""}${object.path}`} empty="No objects"
          data={[...(data.data?.objects ?? []).map((object) => ({ ...object, prefix: false })),
            // A prefix is not an object: it has no size of its own.
            ...(data.data?.prefixes ?? []).map((prefix) => ({ path: prefix, size: null as unknown as number, prefix: true }))]}
          actions={{ render: ({ path, prefix }) => <DeleteMenu name={prefix ? `${path}*` : path} disabled={data.loading}
            onDelete={(button) => openDialog({ action: "delete-data", path, recursive: prefix }, button)} /> }} />
      </QueryState>
    </TabsContent>
    <TabsContent value="sources" className="min-w-0">
      <QueryState query={sources}>
        <DataTable columns={sourceColumns} data={sources.data} rowId={(source) => source.name} empty="No storage sources"
          actions={{ render: ({ name }) => <DeleteMenu name={name} disabled={sources.loading}
            onDelete={(button) => openDialog({ action: "delete-source", name }, button)} /> }} />
      </QueryState>
    </TabsContent>
    <TabsContent value="git" className="min-w-0">
      <QueryState query={gitCredentials}>
        <DataTable columns={gitCredentialColumns} data={gitCredentials.data} rowId={(binding) => binding.host} empty="No bound Git hosts"
          actions={{ render: ({ host }) => <DeleteMenu name={host} disabled={gitCredentials.loading}
            onDelete={(button) => openDialog({ action: "unbind-credential", host }, button)} /> }} />
      </QueryState>
    </TabsContent>
    <TabsContent value="exports" className="min-w-0">
      <QueryState query={exports}>
        <DataTable columns={exportColumns} data={exports.data} rowId={(row) => row.id} empty="No exports yet"
          actions={{ render: (row) => <div className="flex justify-end gap-1">
            <Button size="sm" variant="outline" aria-label={`Retry export ${row.destination}`}
              disabled={exports.loading || row.status !== "failed"}
              onClick={() => {
                setActionError("")
                mutate(resource("exports", row.id) + "/retry", "POST").then(() => exports.refetch()).catch((err) => setActionError(messageOf(err)))
              }}>Retry</Button>
            {(row.status === "pending" || row.status === "running") && <Button size="sm" variant="outline" aria-label={`Cancel export ${row.destination}`}
              disabled={exports.loading}
              onClick={() => {
                setActionError("")
                mutate(resource("exports", row.id) + "/cancel", "POST").then(() => exports.refetch()).catch((err) => setActionError(messageOf(err)))
              }}>Cancel</Button>}
          </div> }} />
        {actionError && <ErrorAlert>{actionError}</ErrorAlert>}
      </QueryState>
    </TabsContent>
    {dialog?.action === "create" && <CreateVolume classes={classes.data ?? []} error={classes.error} controls={dialogControls}
      onCreated={() => void volumes.refetch()} />}
    {dialog?.action === "create-source" && <CreateSource secrets={secrets.data ?? []} controls={dialogControls}
      onCreated={() => void sources.refetch()} />}
    {dialog?.action === "bind-credential" && <BindGitCredential secrets={secrets.data ?? []} controls={dialogControls}
      onCreated={() => void gitCredentials.refetch()} />}
    {dialog?.action === "create-export" && <CreateExport controls={dialogControls}
      onCreated={() => void exports.refetch()} />}
    {dialog?.action === "expand" && <FormDialog title={`Expand ${dialog.volume.name}`} submit="Expand volume"
      description={`Current requested size is ${formatMemory(dialog.volume.size)}.`} {...dialogControls}
      onSubmit={async (form) => {
        await mutate(resource("volumes", dialog.volume.name), "PATCH", { size: quantityText(form, "size") })
        void volumes.refetch()
      }}>
      <QuantityField name="size" label="New size" units={memoryUnits} defaultValue={dialog.volume.size} required />
    </FormDialog>}
    {dialog?.action === "set" && <SetSecretDialog {...dialogControls} onSaved={() => void secrets.refetch()} />}
    {dialog?.action === "delete-data" && <ConfirmDialog title={`Delete ${dialog.path}${dialog.recursive ? " and everything under it" : ""}?`} submit="Delete data"
      description="Deleting data can permanently remove it." {...dialogControls}
      onConfirm={async () => {
        await mutate(`/api/v1/data?path=${encodeURIComponent(dialog.path)}${dialog.recursive ? "&recursive=true" : ""}`, "DELETE")
        void data.refetch()
      }} />}
    {dialog?.action === "delete-source" && <ConfirmDialog title={`Delete ${dialog.name}?`} submit="Delete source"
      description="Workloads that import through this source stop being able to read it." {...dialogControls}
      onConfirm={async () => {
        await mutate(resource("storage-sources", dialog.name), "DELETE")
        void sources.refetch()
      }} />}
    {dialog?.action === "unbind-credential" && <ConfirmDialog title={`Unbind ${dialog.host}?`} submit="Unbind host"
      description="New clones of this host run without a credential until it is bound again." {...dialogControls}
      onConfirm={async () => {
        await mutate(resource("git-credentials", dialog.host), "DELETE")
        void gitCredentials.refetch()
      }} />}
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
