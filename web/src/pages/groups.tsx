import { useState } from "react"
import { Ellipsis, Plus } from "lucide-react"
import { Choice, Combobox, ErrorAlert, FormDialog, formText, GridTable, GroupName, QueryState, Status, TextField, numeric } from "@/components/dashboard"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { TableCell, TableRow } from "@/components/ui/table"
import { messageOf, mutate, resource, useQuery } from "@/lib/api"
import { formatCredits, humanize } from "@/lib/format"
import { useAdminOptions } from "@/lib/options"
import type { AdminBilling, AdminTenants, DatasetInfo, Group } from "@/lib/types"
import { roles } from "./admin"
import type { PageProps } from "./overview"

const groupsPath = "/api/v1/admin/groups"
type GroupsDialog = { type: "create" } | { type: "edit"; group: Group } | { type: "members"; id: string }

const sameMembers = (a: string[], b: string[]) => a.length === b.length && a.every((name) => b.includes(name))

// The server derives the ID of a new group from its name.
function CreateGroup({ onClose, refresh }: { onClose: () => void; refresh: () => void }) {
  return <FormDialog title="Create group" submit="Create group" onClose={onClose} onSubmit={async (form) => {
    await mutate(groupsPath, "POST", { display_name: formText(form, "name"), description: formText(form, "description") })
    refresh()
  }}>
    <TextField label="Name" name="name" autoComplete="off" required maxLength={80} />
    <TextField label="Description" name="description" maxLength={500} />
  </FormDialog>
}

// EditGroup renames a group and binds it to a ClusterQueue and a cohort and sets the datasets
// it may mount. The queue is picked from the ClusterQueues of the cluster and an empty queue is
// the configured default. A cohort confines the group to its queue only while that queue stays
// in the cohort.
function EditGroup({ group, onClose, refresh }: { group: Group; onClose: () => void; refresh: () => void }) {
  const datasets = useQuery<DatasetInfo[]>("/api/v1/admin/datasets")
  const options = useAdminOptions()
  const [override, setOverride] = useState(group.datasets_overridden)
  const [queue, setQueue] = useState(group.cluster_queue)
  const [cohort, setCohort] = useState(group.cohort)
  const known = (name: string) => options.data?.cluster_queues.find((item) => item.name === name)
  const defaultLabel = `Default${options.data ? ` (${options.data.default_cluster_queue})` : ""}`
  // A queue carries its cohort. Picking another queue keeps a cohort that was set, with the
  // cohort of that queue, and otherwise leaves the cohort empty.
  const pick = (next: string) => {
    setQueue(next)
    setCohort(cohort ? known(next)?.cohort ?? "" : "")
  }
  const target = queue || options.data?.default_cluster_queue || ""
  const targetCohort = known(target)?.cohort ?? ""
  // A saved queue or cohort is always selectable, so that the form shows the binding as saved
  // while the list loads and after it failed. Once the list arrived without it, it is marked.
  const listed = (name: string) => options.data?.cluster_queues.some((item) => item.name === name) ?? false
  const queueOptions = [
    { value: "", label: defaultLabel },
    ...(options.data?.cluster_queues ?? []).map((item) => ({ value: item.name, label: item.cohort ? `${item.name} (${item.cohort})` : item.name })),
    ...(group.cluster_queue && !listed(group.cluster_queue) ? [{ value: group.cluster_queue, label: options.data ? `${group.cluster_queue} (not in cluster)` : group.cluster_queue }] : []),
  ]
  const cohortOptions = [
    { value: "", label: "None" },
    ...(targetCohort ? [{ value: targetCohort, label: targetCohort }] : []),
    ...(cohort && cohort !== targetCohort ? [{ value: cohort, label: options.data ? `${cohort} (not the cohort of ${target})` : cohort }] : []),
  ]
  return <FormDialog title="Edit group" description={group.id} submit="Save changes" onClose={onClose} onSubmit={async (form) => {
    const patch: Record<string, unknown> = {}
    const name = formText(form, "name")
    const description = formText(form, "description")
    if (name !== group.display_name) patch.display_name = name
    if (description !== group.description) patch.description = description
    if (queue !== group.cluster_queue) patch.cluster_queue = queue
    if (cohort !== group.cohort) patch.cohort = cohort
    const allowed = form.getAll("datasets").map(String)
    if (!override && group.datasets_overridden) {
      patch.reset_allowed_datasets = true
    } else if (override && !sameMembers(allowed, group.allowed_datasets ?? [])) {
      patch.allowed_datasets = allowed
    }
    if (Object.keys(patch).length === 0) return
    await mutate(resource("admin/groups", group.id), "PATCH", patch)
    refresh()
  }}>
    <TextField label="Name" name="name" autoComplete="off" required maxLength={80} defaultValue={group.display_name} />
    <TextField label="Description" name="description" maxLength={500} defaultValue={group.description} />
    <Combobox label="Cluster queue" value={queue} onChange={pick} options={queueOptions} />
    <Choice label="Cohort" value={cohort} onChange={setCohort} options={cohortOptions} />
    {options.error && <p role="alert" className="text-sm text-destructive">{options.error}</p>}
    <label className="flex items-center gap-2 text-sm"><input type="checkbox" className="size-4 accent-primary" checked={override} onChange={(event) => setOverride(event.target.checked)} />Override allowed datasets</label>
    {override && <div role="group" aria-label="Allowed datasets" className="grid gap-2 rounded-md border p-3">
      {datasets.data?.length ? datasets.data.map((dataset) => <label key={dataset.name} className="flex items-center gap-2 text-sm">
        <input type="checkbox" className="size-4 accent-primary" name="datasets" value={dataset.name} defaultChecked={group.allowed_datasets?.includes(dataset.name)} />{dataset.name}
      </label>) : <p className="text-sm text-muted-foreground">{datasets.loading ? "Loading…" : "No datasets configured"}</p>}
    </div>}
  </FormDialog>
}

function Members({ group, onClose, refresh }: { group: Group; onClose: () => void; refresh: () => void }) {
  const users = useQuery<AdminTenants>("/api/v1/admin/tenants")
  const members = group.members ?? []
  const [user, setUser] = useState("")
  const [role, setRole] = useState("member")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  // Only an account that has signed in once has a tenant to add.
  const candidates = (users.data?.tenants ?? []).filter((tenant) => tenant.id && !members.some((member) => member.tenant_id === tenant.id))
  const memberPath = (id: string) => `${resource("groups", group.id)}/members/${encodeURIComponent(id)}`

  async function change(action: () => Promise<unknown>) {
    setBusy(true)
    setError("")
    try {
      await action()
      refresh()
    } catch (err) {
      setError(messageOf(err))
    } finally {
      setBusy(false)
    }
  }

  return <Dialog open onOpenChange={(open) => { if (!open && !busy) onClose() }}>
    <DialogContent className="max-h-[90dvh] overflow-y-auto" aria-describedby={undefined}>
      <DialogHeader><DialogTitle>Members of {group.display_name}</DialogTitle></DialogHeader>
      {error && <ErrorAlert>{error}</ErrorAlert>}
      <GridTable columns={["User", "Role", "Actions"]} empty="No members">
        {members.map((member) => <TableRow key={member.tenant_id}>
          <TableCell className="font-medium">{member.username}</TableCell>
          <TableCell><Badge variant="secondary">{humanize(member.role)}</Badge></TableCell>
          <TableCell className="text-right"><div className="flex justify-end gap-1">
            <Button size="sm" variant="outline" disabled={busy} onClick={() => void change(() =>
              mutate(memberPath(member.tenant_id), "PUT", { role: member.role === "admin" ? "member" : "admin" }))}>
              {member.role === "admin" ? "Make member" : "Make admin"}</Button>
            <Button size="sm" variant="outline" disabled={busy} onClick={() => void change(() => mutate(memberPath(member.tenant_id), "DELETE"))}>Remove</Button>
          </div></TableCell>
        </TableRow>)}
      </GridTable>
      <form className="grid gap-4 sm:grid-cols-[minmax(0,1fr)_9rem_auto] sm:items-end" onSubmit={(event) => {
        event.preventDefault()
        if (user) void change(() => mutate(memberPath(user), "PUT", { role }))
      }}>
        <Choice label="Add member" value={user} options={candidates.map((tenant) => ({ value: tenant.id, label: tenant.username }))} onChange={setUser} />
        <Choice label="Role" value={role} options={roles} onChange={setRole} />
        <Button type="submit" variant="outline" disabled={!user || busy}>Add</Button>
      </form>
    </DialogContent>
  </Dialog>
}

export function Groups({ refresh }: PageProps) {
  const query = useQuery<Group[]>(groupsPath)
  const billing = useQuery<AdminBilling>("/api/v1/admin/billing/summary")
  const [dialog, setDialog] = useState<GroupsDialog>()
  const groups = query.data ?? []
  const members = dialog?.type === "members" ? groups.find((group) => group.id === dialog.id) : undefined
  return <>
    <div className="flex justify-end"><Button size="sm" onClick={() => setDialog({ type: "create" })}><Plus />Create group</Button></div>
    <QueryState query={query}>
      <GridTable columns={["Group", "Cluster queue", "Cohort", "Datasets", "Members", "Balance", "Billing", "Actions"]} empty="No groups">
        {groups.map((group) => <TableRow key={group.id}>
          <TableCell className="font-medium">
            <GroupName name={group.display_name} id={group.id} />
            {group.description && <span className="mt-1 line-clamp-2 max-w-64 text-sm font-normal text-muted-foreground" title={group.description}>{group.description}</span>}
          </TableCell>
          <TableCell className={numeric}>{group.cluster_queue || "default"}</TableCell>
          <TableCell>{group.cohort || "—"}</TableCell>
          <TableCell className="max-w-64 whitespace-normal">{group.datasets_overridden ? group.allowed_datasets?.join(", ") || "None" : "Configured"}</TableCell>
          <TableCell>{group.members?.length ? <div className="flex max-w-64 flex-wrap gap-x-2 gap-y-1">
            {group.members.map((member) => <span key={member.tenant_id} className="inline-flex items-center gap-1">
              {member.username}{member.role === "admin" && <Badge variant="secondary">Admin</Badge>}
            </span>)}
          </div> : "—"}</TableCell>
          <TableCell className={numeric}>{formatCredits(group.balance_micros, billing.data?.currency)}</TableCell>
          <TableCell><Status value={group.billing_state} /></TableCell>
          <TableCell className="text-right"><DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button size="icon-sm" variant="ghost" aria-label={`Actions for ${group.display_name}`} title={`Actions for ${group.display_name}`}><Ellipsis /></Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem onSelect={() => setDialog({ type: "edit", group })}>Edit</DropdownMenuItem>
              <DropdownMenuItem onSelect={() => setDialog({ type: "members", id: group.id })}>Members</DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu></TableCell>
        </TableRow>)}
      </GridTable>
    </QueryState>
    {dialog?.type === "create" && <CreateGroup onClose={() => setDialog(undefined)} refresh={refresh} />}
    {dialog?.type === "edit" && <EditGroup group={dialog.group} onClose={() => setDialog(undefined)} refresh={refresh} />}
    {dialog?.type === "members" && members && <Members group={members} onClose={() => setDialog(undefined)} refresh={refresh} />}
  </>
}
