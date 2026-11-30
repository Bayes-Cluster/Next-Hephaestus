import { useState } from "react"
import { Check, X } from "lucide-react"
import { ErrorAlert, QueryState, Status } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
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
  versions: ArtifactVersion[]
}

type Settings = { require_public_approval: boolean }

export function Artifacts({ revision }: { revision: number }) {
  const [kind, setKind] = useState<ArtifactVersion["type"]>("dataset")
  const items = useQuery<Artifact[]>(`/api/v1/artifacts?type=${kind}`, revision)
  return <section className="grid gap-3" aria-label="Artifacts">
    <div className="flex gap-1" role="group" aria-label="Artifact type">
      {(["dataset", "model"] as const).map((value) => <Button key={value} size="sm" variant={kind === value ? "secondary" : "ghost"}
        aria-pressed={kind === value} onClick={() => setKind(value)}>{value === "dataset" ? "Dataset" : "Model"}</Button>)}
    </div>
    <QueryState query={items}>
      {items.data?.length === 0 ? <p className="text-sm text-muted-foreground">{kind === "dataset" ? "No datasets" : "No models"}</p> : <Table>
        <TableHeader><TableRow><TableHead>Name</TableHead><TableHead>Owner</TableHead><TableHead>Version</TableHead><TableHead>Status</TableHead></TableRow></TableHeader>
        <TableBody>{items.data?.flatMap((a) => a.versions.map((v) => <TableRow key={v.id}>
          <TableCell className="font-medium">{a.name}</TableCell><TableCell>{a.owner}</TableCell>
          <TableCell>v{v.version}</TableCell><TableCell><Status value={v.status} /></TableCell>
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
