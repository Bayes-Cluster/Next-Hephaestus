import { useRef, useState } from "react"
import { Link, useSearchParams } from "react-router"
import { Check, Ellipsis, Plus } from "lucide-react"
import { toast } from "sonner"
import { ConfirmDialog, DetailSheet, ErrorAlert, FormDialog, Pagination, pageSize, QueryState, Status, TextField } from "@/components/dashboard"
import { DataTable } from "@/components/data-table"
import { Button } from "@/components/ui/button"
import { FileBrowser } from "@/components/file-browser"
import { Badge } from "@/components/ui/badge"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Progress } from "@/components/ui/progress"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Sheet } from "@/components/ui/sheet"
import { Switch } from "@/components/ui/switch"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { ApiError, get, messageOf, mutate, resource, useGroupQuery, useQuery, withGroup } from "@/lib/api"
import type { PageProps } from "./overview"
import { formatBytes } from "@/lib/format"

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
type ArtifactRow = Artifact & { open: (trigger: HTMLButtonElement) => void }
function visibility(item: Artifact) {
  if (item.owner.startsWith("group/")) return "Group"
  return item.versions.some((version) => version.status === "approved") ? "Public" : "Private"
}

function latest(item: Artifact) {
  return item.versions.reduce<ArtifactVersion | undefined>((current, version) =>
    !current || current.version < version.version ? version : current, undefined)
}

function Tags({ tags }: { tags?: string[] }) {
  return tags?.length ? <div className="flex flex-wrap gap-1">{tags.map((tag) =>
    <Badge key={tag} variant="secondary">{tag}</Badge>)}</div> : <span className="text-muted-foreground">—</span>
}

const artifactColumns: React.ComponentProps<typeof DataTable<ArtifactRow>>["columns"] = [
  { accessorKey: "name", header: "Name", cell: ({ row }) => <div>
    <Button variant="link" className="h-auto p-0" onClick={(event) => row.original.open(event.currentTarget)}>{row.original.name}</Button>
    <div className="font-mono text-xs text-muted-foreground">{row.original.owner}</div>
  </div> },
  { id: "visibility", header: "Visibility", cell: ({ row }) => <Badge variant="outline">{visibility(row.original)}</Badge> },
  { id: "latest", header: "Latest Version", cell: ({ row }) => {
    const version = latest(row.original)
    return <span className="font-mono tabular-nums">{version ? `v${version.version}` : "—"}</span>
  } },
  { id: "size", header: "Size", cell: ({ row }) =>
    <span className="text-muted-foreground">{formatBytes()}</span> },
  { id: "tags", header: "Tags", cell: ({ row }) => <Tags tags={row.original.tags} /> },
]
type VersionRow = ArtifactVersion & { actions: React.ReactNode }
const versionColumns: React.ComponentProps<typeof DataTable<VersionRow>>["columns"] = [
  { accessorKey: "version", header: "Version", cell: ({ row }) => <span className="font-mono tabular-nums">v{row.original.version}</span> },
  { id: "status", header: "Status", cell: ({ row: { original: v } }) => <>
    <Status value={v.import?.status === "recovery_paused" ? "Recovery paused" : v.status === "private" && v.import ? v.import.status : v.status} />
    {v.import?.error && <p className="mt-1 max-w-xs whitespace-normal wrap-anywhere text-xs text-destructive">{v.import.error}</p>}
  </> },
  { id: "actions", header: "Actions", cell: ({ row }) => row.original.actions },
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
      <Input type="file" accept=".tar.gz,.zip" disabled={!!session.current} onChange={(event) => setFile(event.currentTarget.files?.[0])} />
    </label>
    {progress !== undefined && <Progress value={progress * 100} aria-label="Archive upload progress" />}
  </FormDialog>
}

export function Artifacts({ refresh, group, scope }: PageProps) {
  const [params, setParams] = useSearchParams()
  const selected = params.get("selected")
  const detail = useGroupQuery<Artifact>(resource("artifacts", selected ?? ""), group, get, {
    enabled: Boolean(selected),
    refetchInterval: (query) => query.state.data?.versions.some((v) => v.import?.status === "importing") ? 3000 : false,
  })
  function select(id?: string) {
    const next = new URLSearchParams(params)
    if (id) next.set("selected", id)
    else next.delete("selected")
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

  function openDialog(next: ArtifactDialog, trigger: HTMLButtonElement | null) {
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
  const detailTrigger = useRef<HTMLElement | null>(null)
  const menuTrigger = useRef<HTMLButtonElement | null>(null)
  const filtered = Boolean(search.trim() || tag.trim() || filter !== "All")

  return <section className="grid gap-3" aria-label="Artifacts">
    <Tabs value={kind} onValueChange={(value) => { setKind(value === "model" ? "model" : "dataset"); setOffset(0) }}>
      <div className="flex items-center justify-between gap-2">
        <TabsList aria-label="Artifact type">
          <TabsTrigger value="dataset">Dataset</TabsTrigger>
          <TabsTrigger value="model">Model</TabsTrigger>
        </TabsList>
        <Button ref={createButton} size="sm" disabled={busy} onClick={(event) => openDialog({ action: "create", group }, event.currentTarget)}><Plus />Create {kind}</Button>
      </div>
      <div className="grid grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)] items-center gap-2 sm:flex">
        <Input aria-label="Search artifacts" placeholder="Search artifacts" className="h-8 min-w-0 sm:w-60"
          value={search} onChange={(event) => { setSearch(event.target.value); setOffset(0) }} />
        <Select value={filter} onValueChange={(value: typeof filter) => { setFilter(value); setOffset(0) }}>
          <SelectTrigger size="sm" aria-label="Artifact visibility"><SelectValue /></SelectTrigger>
          <SelectContent position="popper">{filters.map((value) => <SelectItem key={value} value={value}>{value}</SelectItem>)}</SelectContent>
        </Select>
        <Input aria-label="Filter by tag" placeholder="Filter by tag" className="h-8 min-w-0 sm:w-40"
          value={tag} onChange={(event) => { setTag(event.target.value); setOffset(0) }} />
      </div>
      {kinds.map((value) => <TabsContent key={value} value={value} className="min-w-0 space-y-3">
        {kind === value && <QueryState query={items}>
          <DataTable columns={artifactColumns} rowId={(item) => item.id}
            data={items.data?.artifacts.map((item): ArtifactRow => ({ ...item, open: (trigger) => {
              detailTrigger.current = trigger
              select(item.id)
            } }))}
            empty={filtered ? "No matching artifacts" : kind === "dataset" ? "No datasets" : "No models"}
            emptyAction={filtered && <Button size="sm" variant="outline" onClick={() => {
              setSearch(""); setTag(""); setFilter("All"); setOffset(0)
            }}>Clear filters</Button>}
            enableSorting={false} />
          <Pagination offset={offset} total={items.data?.total ?? 0} onChange={setOffset} />
        </QueryState>}
      </TabsContent>)}
    </Tabs>
    <Sheet open={Boolean(selected)} onOpenChange={(open) => { if (!open) select() }}>
      <DetailSheet title={a?.name ?? "Artifact details"} description={a?.owner}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          if (detailTrigger.current?.isConnected) detailTrigger.current.focus()
          else createButton.current?.focus()
        }}>
      <QueryState query={detail}>
        {a && <div className="grid gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <Badge variant="outline">{visibility(a)}</Badge>
            {!!a.tags?.length && <Tags tags={a.tags} />}
          </div>
          {a.description && <p className="whitespace-pre-wrap wrap-anywhere text-sm">{a.description}</p>}
          {error && <ErrorAlert>{error}</ErrorAlert>}
          {a.owned && <div className="flex flex-wrap gap-2">
            <Button size="sm" variant="outline" disabled={busy}
              onClick={() => void update(resource("artifacts", a.id) + "/versions", "Version created")}>New version</Button>
            <Button size="sm" variant="outline" className="text-destructive" disabled={busy || a.versions.some((version) => version.status === "copying")}
              onClick={(event) => openDialog({ action: "delete", artifact: a }, event.currentTarget)}>Delete</Button>
          </div>}
          <DataTable columns={versionColumns} rowId={(v) => v.id} enableSorting={false} empty="No versions"
            data={a.versions.map((v) => {
              const ready = !v.import || v.import.status === "imported"
              const workload = v.status === "approved" || (a.owned && !groupOwned && v.status === "private" && ready)
              const upload = a.owned && v.status === "private" && (!v.import || v.import.can_retry_archive)
              const recover = a.owned && v.import?.status === "recovery_paused"
              const importable = a.owned && v.status === "private" && !v.import
              const publish = a.owned && (v.status === "private" || v.status === "rejected")
              const actions = <div className="flex justify-end gap-1">
                {ready && <FileBrowser key={JSON.stringify([v.id, group])}
                  endpoint={`${resource("artifact-versions", v.id)}/files`} group={group}
                  label="Browse" title={`${a.name} v${v.version} files`} />}
                {(workload || upload || recover || importable || publish) && <DropdownMenu>
                  <DropdownMenuTrigger asChild>
                    <Button size="icon-sm" variant="ghost" aria-label={`Version v${v.version} actions`} title="Version actions"
                      onFocus={(event) => { menuTrigger.current = event.currentTarget }}
                      onPointerDown={(event) => { menuTrigger.current = event.currentTarget }}><Ellipsis /></Button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end" onCloseAutoFocus={(event) => { if (dialog) event.preventDefault() }}>
                {workload && ["devpods", "jobs"].map((kind) => {
                  const source = `${v.status === "private" ? "me" : a.owner}/${a.name}@v${v.version}`
                  return <DropdownMenuItem key={kind} asChild>
                    <Link to={withGroup(`/workloads/${kind}?binding=${encodeURIComponent(source)}`, group)}>
                      {kind === "devpods" ? "Create DevPod" : "Create Job"}
                    </Link>
                  </DropdownMenuItem>
                })}
                {upload && <DropdownMenuItem disabled={busy}
                  onSelect={() => openDialog({ action: "upload", artifact: a, version: v.version, group }, menuTrigger.current)}>{v.import ? "Retry archive import" : "Upload archive"}</DropdownMenuItem>}
                {recover && <DropdownMenuItem disabled={busy}
                  onSelect={() => void update(resource("artifacts", a.id) + "/retry-recovery", "Recovery restarted", { version: v.version, group })}>Retry recovery</DropdownMenuItem>}
                {importable && <DropdownMenuItem disabled={busy}
                  onSelect={() => openDialog({ action: "import", artifact: a, version: v.version, group }, menuTrigger.current)}>Import</DropdownMenuItem>}
                {publish && <DropdownMenuItem disabled={busy || !ready}
                  onSelect={() => void update(resource("artifacts", a.id) + "/publish", "Publication requested", { version: v.version })}>{groupOwned ? "Publish to group" : "Publish"}</DropdownMenuItem>}
                  </DropdownMenuContent>
                </DropdownMenu>}
              </div>
              return { ...v, actions }
            })} />
        </div>}
      </QueryState>
      </DetailSheet>
    </Sheet>
    {dialog?.action === "create" && <FormDialog title={`Create ${kind}`} submit={`Create ${kind}`} {...dialogControls}
      onSubmit={(form) => save("/api/v1/artifacts", "POST", kind === "dataset" ? "Dataset created" : "Model created", {
        name: form.get("name"), type: kind, group_id: form.get("scope") === "group" ? dialog.group : undefined,
      })}>
      <TextField label="Artifact name" name="name" required />
      {dialog.group && <div className="grid gap-1 text-sm">
        <label htmlFor="artifact-owner">Owner</label>
        <Select name="scope" defaultValue={filter === "Group" ? "group" : "private"}>
          <SelectTrigger id="artifact-owner" className="w-full"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="private">Private</SelectItem>
            <SelectItem value="group">Group ({scope.name(dialog.group)})</SelectItem>
          </SelectContent>
        </Select>
      </div>}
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
    {dialog?.action === "delete" && <ConfirmDialog title={`Delete ${dialog.artifact.name}?`} description="All versions will be deleted."
      submit="Delete" {...dialogControls} onConfirm={async () => {
        await save(resource("artifacts", dialog.artifact.id), "DELETE", "Artifact deleted")
        select()
        dialogTrigger.current = null
      }} />}
  </section>
}

const approvalColumns: React.ComponentProps<typeof DataTable<ArtifactVersion>>["columns"] = [
  { id: "artifact", header: "Artifact", accessorFn: (row) => `${row.owner}/${row.name}`, cell: ({ row }) => <>
    <div className="font-medium">{row.original.name}</div>
    <div className="font-mono text-xs text-muted-foreground">{row.original.owner}</div>
  </> },
  { accessorKey: "type", header: "Type", cell: ({ row }) => <span className="capitalize">{row.original.type}</span> },
  { accessorKey: "version", header: "Version", cell: ({ row }) => <span className="font-mono tabular-nums">v{row.original.version}</span> },
]

export function ArtifactApprovals({ refresh }: { refresh: () => void }) {
  const pending = useQuery<ArtifactVersion[]>("/api/v1/admin/artifacts/pending")
  const settings = useQuery<Settings>("/api/v1/admin/storage/settings")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const [reject, setReject] = useState<ArtifactVersion>()
  const rejectTrigger = useRef<HTMLButtonElement>(null)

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
      <DataTable columns={approvalColumns} data={pending.data} rowId={(v) => v.id}
        pageSize={pageSize} empty="No pending requests" actions={{ render: (v) =>
          <div className="flex justify-end gap-1">
            <Button size="icon-sm" variant="outline" title="Approve" aria-label={`Approve ${v.name} v${v.version}`} disabled={busy || pending.loading}
              onClick={() => void update(resource("admin/artifacts", v.id) + "/approve", "POST")}><Check /></Button>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button size="icon-sm" variant="ghost" title="Approval actions" aria-label={`Actions for ${v.name} v${v.version}`}
                  disabled={busy || pending.loading} onFocus={(event) => { rejectTrigger.current = event.currentTarget }}><Ellipsis /></Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem variant="destructive" onSelect={() => setReject(v)}>Reject</DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>,
        }} />
    </QueryState>
    {reject && <ConfirmDialog title={`Reject ${reject.name} v${reject.version}?`} submit="Reject"
      onClose={() => setReject(undefined)}
      onCloseAutoFocus={(event) => {
        if (rejectTrigger.current?.isConnected) {
          event.preventDefault()
          rejectTrigger.current.focus()
        }
      }}
      onConfirm={async () => {
        await mutate(resource("admin/artifacts", reject.id) + "/reject", "POST")
        refresh()
      }} />}
  </section>
}
