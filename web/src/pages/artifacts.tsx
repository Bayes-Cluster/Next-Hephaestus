import { useState } from "react"
import { Check, X } from "lucide-react"
import { ErrorAlert, QueryState, Status } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { messageOf, mutate, resource, useQuery } from "@/lib/api"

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

export function Artifacts({ revision, refresh }: { revision: number; refresh: () => void }) {
  const [kind, setKind] = useState<ArtifactVersion["type"]>("dataset")
  const [importing, setImporting] = useState<string>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const items = useQuery<Artifact[]>(`/api/v1/artifacts?type=${kind}`, revision)

  async function update(path: string, method: "POST" | "DELETE", data?: object) {
    setBusy(true)
    setError("")
    try {
      await mutate(path, method, data)
      setImporting(undefined)
      refresh()
      return true
    } catch (err) {
      setError(messageOf(err))
      return false
    } finally {
      setBusy(false)
    }
  }

  return <section className="grid gap-3" aria-label="Artifacts">
    <div className="flex gap-1" role="group" aria-label="Artifact type">
      {(["dataset", "model"] as const).map((value) => <Button key={value} size="sm" variant={kind === value ? "secondary" : "ghost"}
        aria-pressed={kind === value} onClick={() => setKind(value)}>{value === "dataset" ? "Dataset" : "Model"}</Button>)}
    </div>
    <form className="flex flex-wrap gap-2" onSubmit={(event) => {
      event.preventDefault()
      const form = event.currentTarget
      const name = new FormData(form).get("name")
      void update("/api/v1/artifacts", "POST", { name, type: kind }).then((ok) => { if (ok) form.reset() })
    }}>
      <Input name="name" aria-label="Artifact name" placeholder="Name" className="w-48" required disabled={busy} />
      <Button disabled={busy}>Create {kind}</Button>
    </form>
    {error && <ErrorAlert>{error}</ErrorAlert>}
    <QueryState query={items}>
      {items.data?.length === 0 ? <p className="text-sm text-muted-foreground">{kind === "dataset" ? "No datasets" : "No models"}</p> : <Table>
        <TableHeader><TableRow><TableHead>Name</TableHead><TableHead>Owner</TableHead><TableHead>Version</TableHead><TableHead>Status</TableHead><TableHead>Actions</TableHead></TableRow></TableHeader>
        <TableBody>{items.data?.flatMap((a) => a.versions.map((v, index) => <TableRow key={v.id}>
          <TableCell className="font-medium">{a.name}</TableCell><TableCell>{a.owner}</TableCell>
          <TableCell>v{v.version}</TableCell><TableCell><Status value={v.status} /></TableCell>
          <TableCell>{a.owned && <div className="flex flex-wrap gap-1">
            {v.status === "private" && <Button size="sm" variant="outline" disabled={busy}
              onClick={() => setImporting(importing === v.id ? undefined : v.id)}>Import</Button>}
            {(v.status === "private" || v.status === "rejected") && <Button size="sm" variant="outline" disabled={busy}
              onClick={() => void update(resource("artifacts", a.id) + "/publish", "POST", { version: v.version })}>Publish</Button>}
            {index === a.versions.length - 1 && <>
              <Button size="sm" variant="outline" disabled={busy}
                onClick={() => void update(resource("artifacts", a.id) + "/versions", "POST")}>New version</Button>
              <Button size="sm" variant="outline" disabled={busy || a.versions.some((version) => version.status === "copying")}
                onClick={() => { if (window.confirm(`Delete ${a.name}?`)) void update(resource("artifacts", a.id), "DELETE") }}>Delete</Button>
            </>}
            {importing === v.id && <form className="flex flex-wrap gap-1" onSubmit={(event) => {
              event.preventDefault()
              const source = new FormData(event.currentTarget).get("source")
              void update(resource("artifacts", a.id) + "/import", "POST", { version: v.version, source })
            }}>
              <Input name="source" aria-label="Import source" placeholder="workspace:path" required disabled={busy} />
              <Button size="sm" disabled={busy}>Start import</Button>
            </form>}
          </div>}</TableCell>
        </TableRow>))}</TableBody>
      </Table>}
    </QueryState>
  </section>
}

export function ArtifactApprovals({ revision, refresh }: { revision: number; refresh: () => void }) {
  const pending = useQuery<ArtifactVersion[]>("/api/v1/admin/artifacts/pending", revision)
  const settings = useQuery<Settings>("/api/v1/admin/storage/settings", revision)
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
        <input type="checkbox" role="switch" checked={settings.data.require_public_approval} disabled={busy || settings.loading}
          onChange={(event) => void update("/api/v1/admin/storage/settings", "PATCH", { require_public_approval: event.currentTarget.checked })} />
        Require approval for public publishing
      </label>}
    </QueryState>
    <h2 className="text-base font-semibold">Pending approval</h2>
    <QueryState query={pending}>
      {pending.data?.length === 0 ? <p className="text-sm text-muted-foreground">No pending requests</p> : <Table>
        <TableHeader><TableRow><TableHead>Artifact</TableHead><TableHead>Type</TableHead><TableHead>Version</TableHead><TableHead>Decision</TableHead></TableRow></TableHeader>
        <TableBody>{pending.data?.map((v) => <TableRow key={v.id}>
          <TableCell className="font-medium">{v.owner}/{v.name}</TableCell><TableCell className="capitalize">{v.type}</TableCell><TableCell>v{v.version}</TableCell>
          <TableCell><div className="flex gap-1">
            <Button size="icon-sm" variant="outline" title="Approve" aria-label={`Approve ${v.name} v${v.version}`} disabled={busy || pending.loading}
              onClick={() => void update(resource("admin/artifacts", v.id) + "/approve", "POST")}><Check /></Button>
            <Button size="icon-sm" variant="outline" title="Reject" aria-label={`Reject ${v.name} v${v.version}`} disabled={busy || pending.loading}
              onClick={() => void update(resource("admin/artifacts", v.id) + "/reject", "POST")}><X /></Button>
          </div></TableCell>
        </TableRow>)}</TableBody>
      </Table>}
    </QueryState>
  </section>
}
