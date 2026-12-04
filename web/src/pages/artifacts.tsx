import { useRef, useState } from "react"
import { Link, useSearchParams } from "react-router"
import { Check, Plus, RotateCw, Upload, X } from "lucide-react"
import { toast } from "sonner"
import { ErrorAlert, FormDialog, GridTable, Pagination, pageSize, QueryState, Status, TextField } from "@/components/dashboard"
import { DataTable } from "@/components/data-table"
import { Button } from "@/components/ui/button"
import { FileBrowser } from "@/components/file-browser"
import { Switch } from "@/components/ui/switch"
import { TableCell, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { ApiError, get, messageOf, mutate, resource, useGroupQuery, useQuery, withGroup } from "@/lib/api"
import type { PageProps } from "./overview"

type ArtifactVersion = {
  id: string
  owner: string
  name: string
  type: "dataset" | "model"
  version: number
  status: string
  import?: { status: string; error?: string; can_retry_archive?: boolean }
}

type Artifact = {
  id: string
  owner: string
  name: string
  owned?: boolean
  description?: string
  tags?: string[]
  versions: ArtifactVersion[]
}

type Settings = { require_public_approval: boolean }
type ArtifactDialog = { action: "create"; group?: string }
  | { action: "import"; artifact: Artifact; version: number; group?: string }
  | { action: "upload"; artifact: Artifact; version: number; group?: string }
  | { action: "delete"; artifact: Artifact }

const kinds = ["dataset", "model"] as const
const filters = ["All", "Private", "Group", "Public"] as const
type ArtifactRow = Artifact & { open: () => void }
const artifactColumns: React.ComponentProps<typeof DataTable<ArtifactRow>>["columns"] = [
  { accessorKey: "name", header: "Name", cell: ({ row }) => <div>
    <Button variant="link" className="h-auto p-0" onClick={row.original.open}>{row.original.name}</Button>
    <div className="text-xs text-muted-foreground">{row.original.owner}</div>
  </div> },
  { id: "versions", header: "Versions", accessorFn: (item) => item.versions.length },
]

type UploadTransfer = { id: string; url: string; headers: Record<string, string[]>; expires_at: string }

function putArchive(transfer: UploadTransfer, file: File, progress: (value: number) => void) {
  return new Promise<void>((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open("PUT", transfer.url)
    for (const [name, values] of Object.entries(transfer.headers)) {
      // The browser supplies Content-Length for a File body.
      if (name.toLowerCase() !== "content-length") xhr.setRequestHeader(name, values.join(", "))
    }
    xhr.upload.onprogress = (event) => progress(Math.min(1, event.loaded / file.size))
    xhr.onerror = () => reject(new Error("Archive upload failed."))
    xhr.onabort = xhr.onerror
    xhr.onload = () => {
      if ((xhr.status >= 200 && xhr.status < 300) || xhr.status === 412) resolve()
      else reject(new Error(`Archive upload failed (${xhr.status}).`))
    }
    xhr.send(file)
  })
}

function ArchiveUploadDialog({ target, onClose, onCloseAutoFocus, refresh }: {
  target: Extract<ArtifactDialog, { action: "upload" }>
  onClose: () => void
  onCloseAutoFocus: (event: Event) => void
  refresh: () => Promise<void>
}) {
  const [progress, setProgress] = useState<number>()
  const [file, setFile] = useState<File>()
  const submitting = useRef(false)
  const session = useRef<{ transfer: UploadTransfer; uploaded: boolean }>(undefined)
  const path = resource("artifacts", target.artifact.id) + "/uploads"

  async function upload() {
    if (submitting.current) return false as const
    submitting.current = true
    try {
      await uploadAndConfirm()
      await refresh()
    } finally {
      submitting.current = false
    }
  }

  async function uploadAndConfirm() {
    if (!file || file.size === 0 || !/\.(tar\.gz|zip)$/i.test(file.name)) {
      throw new Error("Select a non-empty .tar.gz or .zip file.")
    }
    if (!session.current || (!session.current.uploaded && Date.parse(session.current.transfer.expires_at) <= Date.now())) {
      const response = await mutate(path, "POST", { version: target.version, group: target.group, size: file.size })
      session.current = { transfer: await response.json(), uploaded: false }
    }
    const current = session.current
    if (!current.uploaded) {
      setProgress(0)
      await putArchive(current.transfer, file, setProgress)
      current.uploaded = true
      setProgress(1)
    }
    try {
      await mutate(path + "/" + encodeURIComponent(current.transfer.id), "POST")
    } catch (error) {
      if (error instanceof ApiError && error.status === 410) {
        session.current = undefined
        setProgress(undefined)
      }
      throw error
    }
  }

  return <FormDialog title="Upload archive" description={`${target.artifact.name} v${target.version}`}
    submit={session.current?.uploaded ? "Confirm import" : session.current ? "Retry upload" : "Upload and import"}
    submitDisabled={!file} onSubmit={upload}
    onClose={onClose} onCloseAutoFocus={onCloseAutoFocus}>
    <label className="grid gap-1 text-sm">
      Archive
      <input type="file" accept=".tar.gz,.zip" disabled={!!session.current} onChange={(event) => setFile(event.currentTarget.files?.[0])} />
    </label>
    {progress !== undefined && <progress className="w-full" value={progress} max={1} aria-label="Archive upload progress" />}
  </FormDialog>
}

export function Artifacts({ refresh, group, scope }: PageProps) {
  const [params, setParams] = useSearchParams()
  const selected = params.get("artifact")
  const detail = useGroupQuery<Artifact>(resource("artifacts", selected ?? ""), group, get, {
    enabled: Boolean(selected),
    refetchInterval: (query) => query.state.data?.versions.some((v) => v.import?.status === "importing") ? 3000 : false,
  })
  function select(id?: string) {
    const next = new URLSearchParams(params)
    if (id) next.set("artifact", id)
    else next.delete("artifact")
    setParams(next)
  }
  const [search, setSearch] = useState("")
  const [tag, setTag] = useState("")
  const [kind, setKind] = useState<ArtifactVersion["type"]>("dataset")
  const [filter, setFilter] = useState<typeof filters[number]>("All")
  const [page, setPage] = useState({ group, offset: 0 })
  const offset = page.group === group ? page.offset : 0
  if (page.group !== group) setPage({ group, offset: 0 })
  function setOffset(offset: number) {
    setPage({ group, offset })
  }
  const [dialog, setDialog] = useState<ArtifactDialog>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const createButton = useRef<HTMLButtonElement>(null)
  const dialogTrigger = useRef<HTMLButtonElement>(null)
  const query = new URLSearchParams({ type: kind, limit: String(pageSize), offset: String(offset) })
  if (filter !== "All") query.set("visibility", filter.toLowerCase())
  if (search.trim()) query.set("q", search.trim())
  if (tag.trim()) query.set("tag", tag.trim())
  const items = useGroupQuery<{ artifacts: Artifact[]; total: number }>(`/api/v1/artifacts?${query}`, group, undefined, {
    refetchInterval: (query) => query.state.data?.artifacts.some((a) => a.versions.some((v) => v.import?.status === "importing")) ? 3000 : false,
  })

  async function save(path: string, method: "POST" | "DELETE", message: string, data?: object) {
    setError("")
    await mutate(path, method, data)
    toast.success(message)
    refresh()
  }

  async function update(path: string, message: string, data?: object) {
    setBusy(true)
    try {
      await save(path, "POST", message, data)
    } catch (err) {
      setError(messageOf(err))
    } finally {
      setBusy(false)
    }
  }

  function openDialog(next: ArtifactDialog, trigger: HTMLButtonElement) {
    dialogTrigger.current = trigger
    setDialog(next)
  }

  const dialogControls = {
    onClose: () => setDialog(undefined),
    onCloseAutoFocus: (event: Event) => {
      event.preventDefault()
      const trigger = dialogTrigger.current
      if (trigger?.isConnected) trigger.focus()
      else createButton.current?.focus()
    },
  }

  const a = detail.data
  const groupOwned = a?.owner.startsWith("group/")

  return <section className="grid gap-3" aria-label="Artifacts">
    <Tabs value={kind} onValueChange={(value) => { setKind(value === "model" ? "model" : "dataset"); setOffset(0) }}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <TabsList aria-label="Artifact type">
          <TabsTrigger value="dataset">Dataset</TabsTrigger>
          <TabsTrigger value="model">Model</TabsTrigger>
        </TabsList>
        {items.data?.total !== 0 && <Button ref={createButton} size="sm" disabled={busy} onClick={(event) => openDialog({ action: "create", group }, event.currentTarget)}><Plus />Create {kind}</Button>}
      </div>
      <div className="flex flex-wrap gap-2">
        <input aria-label="Search artifacts" placeholder="Search artifacts" className="rounded-md border bg-background px-2 py-1"
          value={search} onChange={(event) => { setSearch(event.target.value); setOffset(0) }} />
        <input aria-label="Filter by tag" placeholder="Filter by tag" className="rounded-md border bg-background px-2 py-1"
          value={tag} onChange={(event) => { setTag(event.target.value); setOffset(0) }} />
      </div>
      <div role="group" aria-label="Artifact visibility" className="mt-2 flex flex-wrap gap-1">
        {filters.map((value) => <Button key={value} size="sm" variant={filter === value ? "secondary" : "ghost"}
          aria-pressed={filter === value} onClick={() => { setFilter(value); setOffset(0) }}>{value}</Button>)}
      </div>
      {error && <ErrorAlert>{error}</ErrorAlert>}
      {kinds.map((value) => <TabsContent key={value} value={value} className="min-w-0 space-y-3">
        {kind === value && <QueryState query={items}>
          <DataTable columns={artifactColumns} rowId={(item) => item.id}
            data={items.data?.artifacts.map((item) => ({ ...item, open: () => select(item.id) }))}
            empty={kind === "dataset" ? "No datasets" : "No models"}
            emptyAction={<Button ref={createButton} size="sm" disabled={busy} onClick={(event) => openDialog({ action: "create", group }, event.currentTarget)}><Plus />Create {kind}</Button>}
            enableSorting={false} />
          <Pagination offset={offset} total={items.data?.total ?? 0} onChange={setOffset} />
        </QueryState>}
      </TabsContent>)}
    </Tabs>
    {selected && <section aria-label="Artifact details" className="grid gap-3 border-t pt-3">
      <Button className="justify-self-end" variant="ghost" onClick={() => select()}>Close details</Button>
      <QueryState query={detail}>
        {a && <>
          <h2 className="font-semibold">{a.name}</h2>
          <p>{a.owner}</p>
          {a.description && <p className="whitespace-pre-wrap break-words">{a.description}</p>}
          {!!a.tags?.length && <p>{a.tags.join(", ")}</p>}
          {a.owned && <div className="flex flex-wrap gap-2">
            <Button size="sm" variant="outline" disabled={busy}
              onClick={() => void update(resource("artifacts", a.id) + "/versions", "Version created")}>New version</Button>
            <Button size="sm" variant="outline" disabled={busy || a.versions.some((version) => version.status === "copying")}
              onClick={(event) => openDialog({ action: "delete", artifact: a }, event.currentTarget)}>Delete</Button>
          </div>}
          <GridTable columns={["Version", "Status", "Actions"]} empty="No versions">
            {a.versions.length ? a.versions.map((v) => <TableRow key={v.id}>
              <TableCell>v{v.version}</TableCell><TableCell>
                <Status value={v.import?.status === "recovery_paused" ? "Recovery paused" : v.status === "private" && v.import ? v.import.status : v.status} />
                {v.import?.error && <p className="mt-1 max-w-xs break-words text-xs text-destructive">{v.import.error}</p>}
              </TableCell>
              <TableCell><div className="flex flex-wrap justify-end gap-1">
                {(!v.import || v.import.status === "imported") && <FileBrowser key={JSON.stringify([v.id, group])}
                  endpoint={`${resource("artifact-versions", v.id)}/files`} group={group}
                  label="Browse files" title={`${a.name} v${v.version} files`} />}
                {(v.status === "approved" || (a.owned && !groupOwned && v.status === "private" && (!v.import || v.import.status === "imported"))) && ["devpods", "jobs"].map((kind) => {
                  const source = `${v.status === "private" ? "me" : a.owner}/${a.name}@v${v.version}`
                  return <Button key={kind} size="sm" variant="outline" asChild>
                    <Link to={withGroup(`/workloads/${kind}?binding=${encodeURIComponent(source)}`, group)}>
                      {kind === "devpods" ? "Create DevPod" : "Create Job"}
                    </Link>
                  </Button>
                })}
                {a.owned && v.status === "private" && (!v.import || v.import.can_retry_archive) && <Button size="sm" variant="outline" disabled={busy}
                  onClick={(event) => openDialog({ action: "upload", artifact: a, version: v.version, group }, event.currentTarget)}><Upload /> {v.import ? "Retry archive import" : "Upload archive"}</Button>}
                {a.owned && v.import?.status === "recovery_paused" && <Button size="sm" variant="outline" disabled={busy}
                  onClick={() => void update(resource("artifacts", a.id) + "/retry-recovery", "Recovery restarted", { version: v.version, group })}><RotateCw /> Retry recovery</Button>}
                {a.owned && v.status === "private" && !v.import && <Button size="sm" variant="outline" disabled={busy}
                  onClick={(event) => openDialog({ action: "import", artifact: a, version: v.version, group }, event.currentTarget)}>Import</Button>}
                {a.owned && (v.status === "private" || v.status === "rejected") && <Button size="sm" variant="outline" disabled={busy || (!!v.import && v.import.status !== "imported")}
                  onClick={() => void update(resource("artifacts", a.id) + "/publish", "Publication requested", { version: v.version })}>{groupOwned ? "Publish to group" : "Publish"}</Button>}
              </div></TableCell>
            </TableRow>) : null}
          </GridTable>
        </>}
      </QueryState>
    </section>}
    {dialog?.action === "create" && <FormDialog title={`Create ${kind}`} submit={`Create ${kind}`} {...dialogControls}
      onSubmit={(form) => save("/api/v1/artifacts", "POST", kind === "dataset" ? "Dataset created" : "Model created", {
        name: form.get("name"), type: kind, group_id: form.get("scope") === "group" ? dialog.group : undefined,
      })}>
      <TextField label="Artifact name" name="name" required />
      {dialog.group && <label className="grid gap-1 text-sm">
        Owner
        <select name="scope" defaultValue={filter === "Group" ? "group" : "private"} className="rounded-md border bg-background p-2">
          <option value="private">Private</option>
          <option value="group">Group ({scope.name(dialog.group)})</option>
        </select>
      </label>}
    </FormDialog>}
    {dialog?.action === "import" && <FormDialog title="Import artifact" description={`${dialog.artifact.name} v${dialog.version}`}
      submit="Start import" {...dialogControls}
      onSubmit={(form) => save(resource("artifacts", dialog.artifact.id) + "/import", "POST", "Import started", { version: dialog.version, source: form.get("source"), group: dialog.group })}>
      <TextField label="Import source" name="source" placeholder="workspace:path" required />
    </FormDialog>}
    {dialog?.action === "upload" && <ArchiveUploadDialog target={dialog} {...dialogControls} refresh={async () => {
      await detail.refetch()
      refresh()
    }} />}
    {dialog?.action === "delete" && <FormDialog title={`Delete ${dialog.artifact.name}?`} description="All versions will be deleted."
      submit="Delete" destructive {...dialogControls} onSubmit={async () => {
        await save(resource("artifacts", dialog.artifact.id), "DELETE", "Artifact deleted")
        select()
        dialogTrigger.current = null
      }} />}
  </section>
}

export function ArtifactApprovals({ refresh }: { refresh: () => void }) {
  const pending = useQuery<ArtifactVersion[]>("/api/v1/admin/artifacts/pending")
  const settings = useQuery<Settings>("/api/v1/admin/storage/settings")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")

  async function update(path: string, method: "POST" | "PATCH", data?: object) {
    setBusy(true)
    setError("")
    try {
      await mutate(path, method, data)
      refresh()
    } catch (err) {
      setError(messageOf(err))
    } finally {
      setBusy(false)
    }
  }

  return <section className="grid gap-4" aria-label="Public artifact approval">
    {error && <ErrorAlert>{error}</ErrorAlert>}
    <QueryState query={settings}>
      {settings.data && <label className="flex items-center gap-2 border-b pb-4 text-sm font-medium">
        <Switch checked={settings.data.require_public_approval} disabled={busy || settings.loading}
          onCheckedChange={(checked) => void update("/api/v1/admin/storage/settings", "PATCH", { require_public_approval: checked })} />
        Require approval for public publishing
      </label>}
    </QueryState>
    <h2 className="text-base font-semibold">Pending approval</h2>
    <QueryState query={pending}>
      <GridTable columns={["Artifact", "Type", "Version", "Actions"]} empty="No pending requests">
        {pending.data?.length ? pending.data.map((v) => <TableRow key={v.id}>
          <TableCell className="font-medium">{v.owner}/{v.name}</TableCell><TableCell className="capitalize">{v.type}</TableCell><TableCell>v{v.version}</TableCell>
          <TableCell><div className="flex justify-end gap-1">
            <Button size="icon-sm" variant="outline" title="Approve" aria-label={`Approve ${v.name} v${v.version}`} disabled={busy || pending.loading}
              onClick={() => void update(resource("admin/artifacts", v.id) + "/approve", "POST")}><Check /></Button>
            <Button size="icon-sm" variant="outline" title="Reject" aria-label={`Reject ${v.name} v${v.version}`} disabled={busy || pending.loading}
              onClick={() => void update(resource("admin/artifacts", v.id) + "/reject", "POST")}><X /></Button>
          </div></TableCell>
        </TableRow>) : null}
      </GridTable>
    </QueryState>
  </section>
}
