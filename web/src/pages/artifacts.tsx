import { useRef, useState } from "react"
import { Check, Plus, X } from "lucide-react"
import { ErrorAlert, FormDialog, GridTable, QueryState, Status, TextField } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { Switch } from "@/components/ui/switch"
import { TableCell, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { messageOf, mutate, resource, useGroupQuery, useQuery } from "@/lib/api"
import type { PageProps } from "./overview"

type ArtifactVersion = {
  id: string
  owner: string
  name: string
  type: "dataset" | "model"
  version: number
  status: string
}

type Artifact = {
  id: string
  owner: string
  name: string
  owned?: boolean
  versions: ArtifactVersion[]
}

type Settings = { require_public_approval: boolean }
type ArtifactDialog = { action: "create" }
  | { action: "import"; artifact: Artifact; version: number }
  | { action: "delete"; artifact: Artifact }

const kinds = ["dataset", "model"] as const

export function Artifacts({ refresh, group }: PageProps) {
  const [kind, setKind] = useState<ArtifactVersion["type"]>("dataset")
  const [dialog, setDialog] = useState<ArtifactDialog>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const createButton = useRef<HTMLButtonElement>(null)
  const dialogTrigger = useRef<HTMLButtonElement>(null)
  const items = useGroupQuery<Artifact[]>(`/api/v1/artifacts?type=${kind}`, group)

  async function save(path: string, method: "POST" | "DELETE", data?: object) {
    setError("")
    await mutate(path, method, data)
    refresh()
  }

  async function update(path: string, data?: object) {
    setBusy(true)
    try {
      await save(path, "POST", data)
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

  return <section className="grid gap-3" aria-label="Artifacts">
    <Tabs value={kind} onValueChange={(value) => setKind(value === "model" ? "model" : "dataset")}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <TabsList aria-label="Artifact type">
          <TabsTrigger value="dataset">Dataset</TabsTrigger>
          <TabsTrigger value="model">Model</TabsTrigger>
        </TabsList>
        <Button ref={createButton} size="sm" disabled={busy} onClick={(event) => openDialog({ action: "create" }, event.currentTarget)}><Plus />Create {kind}</Button>
      </div>
      {error && <ErrorAlert>{error}</ErrorAlert>}
      {kinds.map((value) => <TabsContent key={value} value={value} className="min-w-0">
        {kind === value && <QueryState query={items}>
          <GridTable columns={["Name", "Owner", "Version", "Status", "Actions"]} empty={kind === "dataset" ? "No datasets" : "No models"}>
            {items.data?.length ? items.data.flatMap((a) => a.versions.map((v, index) => <TableRow key={v.id}>
              <TableCell className="font-medium">{a.name}</TableCell><TableCell>{a.owner}</TableCell>
              <TableCell>v{v.version}</TableCell><TableCell><Status value={v.status} /></TableCell>
              <TableCell>{a.owned && <div className="flex flex-wrap justify-end gap-1">
                {v.status === "private" && <Button size="sm" variant="outline" disabled={busy}
                  onClick={(event) => openDialog({ action: "import", artifact: a, version: v.version }, event.currentTarget)}>Import</Button>}
                {(v.status === "private" || v.status === "rejected") && <Button size="sm" variant="outline" disabled={busy}
                  onClick={() => void update(resource("artifacts", a.id) + "/publish", { version: v.version })}>Publish</Button>}
                {index === a.versions.length - 1 && <>
                  <Button size="sm" variant="outline" disabled={busy}
                    onClick={() => void update(resource("artifacts", a.id) + "/versions")}>New version</Button>
                  <Button size="sm" variant="outline" disabled={busy || a.versions.some((version) => version.status === "copying")}
                    onClick={(event) => openDialog({ action: "delete", artifact: a }, event.currentTarget)}>Delete</Button>
                </>}
              </div>}</TableCell>
            </TableRow>)) : null}
          </GridTable>
        </QueryState>}
      </TabsContent>)}
    </Tabs>
    {dialog?.action === "create" && <FormDialog title={`Create ${kind}`} submit={`Create ${kind}`} {...dialogControls}
      onSubmit={(form) => save("/api/v1/artifacts", "POST", { name: form.get("name"), type: kind })}>
      <TextField label="Artifact name" name="name" required />
    </FormDialog>}
    {dialog?.action === "import" && <FormDialog title="Import artifact" description={`${dialog.artifact.name} v${dialog.version}`}
      submit="Start import" {...dialogControls}
      onSubmit={(form) => save(resource("artifacts", dialog.artifact.id) + "/import", "POST", { version: dialog.version, source: form.get("source"), group })}>
      <TextField label="Import source" name="source" placeholder="workspace:path" required />
    </FormDialog>}
    {dialog?.action === "delete" && <FormDialog title={`Delete ${dialog.artifact.name}?`} description="All versions will be deleted."
      submit="Delete" destructive {...dialogControls} onSubmit={async () => {
        await save(resource("artifacts", dialog.artifact.id), "DELETE")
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
