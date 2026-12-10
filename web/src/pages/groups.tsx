import { useEffect, useRef, useState } from "react"
import { Ellipsis, Plus } from "lucide-react"
import { useNavigate, useSearchParams } from "react-router"
import { Choice, Combobox, ConfirmDialog, DetailSheet, ErrorAlert, FormDialog, formText, QueryState, Status, TextField, numeric } from "@/components/dashboard"
import { DataTable, dataTableColumns } from "@/components/data-table"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Sheet } from "@/components/ui/sheet"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { get, messageOf, mutate, resource, useQuery } from "@/lib/api"
import { isLegacyGroupId, type GroupScope } from "@/lib/groups"
import { formatCredits, humanize, number } from "@/lib/format"
import { useAdminOptions } from "@/lib/options"
import type { AdminBilling, AdminTenants, DatasetInfo, Group, GroupMemberCandidate, GroupMembership } from "@/lib/types"
import { roles } from "./admin"
import type { PageProps } from "./overview"

const groupsPath = "/api/v1/admin/groups"
type GroupsDialog = { type: "create" } | { type: "edit" | "archive" | "delete"; group: Group }
type Member = NonNullable<Group["members"]>[number]

const memberColumn = dataTableColumns<Member>()
const memberColumns = memberColumn.columns([
  memberColumn.accessor("username", { header: "User", meta: { className: "font-medium wrap-anywhere whitespace-normal" } }),
  memberColumn.accessor("role", { header: "Role", cell: ({ getValue }) => <Badge variant="secondary">{humanize(getValue())}</Badge> }),
])
const groupColumn = dataTableColumns<Group>()

const sameMembers = (a: string[], b: string[]) => a.length === b.length && a.every((name) => b.includes(name))

// A dialog or member sheet describes a group by the ID that addresses it; internal legacy- IDs
// from the billing upgrade stay out of the interface.
const groupDescription = (id: string) => isLegacyGroupId(id) ? undefined : id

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
  return <FormDialog title="Edit group" description={groupDescription(group.id)} submit="Save changes" onClose={onClose} onSubmit={async (form) => {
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
    <Combobox label="Cohort" value={cohort} onChange={setCohort} options={cohortOptions} />
    {options.error && <p role="alert" className="text-sm text-destructive">{options.error}</p>}
    <label className="flex items-center gap-2 text-sm"><Checkbox checked={override} onCheckedChange={(checked) => setOverride(checked === true)} />Override allowed datasets</label>
    {override && <div role="group" aria-label="Allowed datasets" className="grid gap-2 rounded-md border p-3">
      {datasets.data?.length ? datasets.data.map((dataset) => <label key={dataset.name} className="flex items-center gap-2 text-sm">
        <Checkbox name="datasets" value={dataset.name} defaultChecked={group.allowed_datasets?.includes(dataset.name)} />{dataset.name}
      </label>) : <p className="text-sm text-muted-foreground">{datasets.loading ? "Loading…" : "No datasets configured"}</p>}
    </div>}
  </FormDialog>
}

function Members({ group, open, onClose, refresh, opener, platform }: { group: Group; open: boolean; onClose: () => void; refresh: () => void; opener: HTMLButtonElement | null; platform: boolean }) {
  const users = useQuery<AdminTenants>("/api/v1/admin/tenants", undefined, { enabled: platform && open })
  const members = group.members ?? []
  const [user, setUser] = useState("")
  const [role, setRole] = useState("member")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const [remove, setRemove] = useState<Member>()
  // The sheet stays mounted while it slides out, so state survives the close; every
  // opening must start from the initial form state, never from the last session's.
  // query feeds search through a debounce, so both are reset together.
  useEffect(() => {
    if (open) {
      setUser("")
      setQuery("")
      setSearch("")
      setRole("member")
      setBusy(false)
      setError("")
      setRemove(undefined)
    }
  }, [open])
  // A group administrator has no tenant list: typing searches the group's member lookup,
  // which answers active tenants only, and picking a suggestion adds by its tenant ID.
  const [query, setQuery] = useState("")
  const [search, setSearch] = useState("")
  useEffect(() => {
    const timer = setTimeout(() => setSearch(query.trim()), 200)
    return () => clearTimeout(timer)
  }, [query])
  const lookup = useQuery<GroupMemberCandidate[]>(`${resource("groups", group.id)}/member-lookup?q=${encodeURIComponent(search)}`,
    undefined, { enabled: !platform && search.length > 0 })
  // Only an account that has signed in once has a tenant to add.
  const candidates = (users.data?.tenants ?? []).filter((tenant) => tenant.id && !members.some((member) => member.tenant_id === tenant.id))
  const suggestions = (lookup.data ?? []).filter((candidate) => !members.some((member) => member.tenant_id === candidate.id))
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

  // Submitting a typed username resolves it through the lookup the suggestions come from; an
  // exact match adds, an ambiguous or unknown one reports why.
  async function resolveTyped() {
    const name = query.trim()
    const found = await get<GroupMemberCandidate[]>(resource("groups", group.id) + `/member-lookup?q=${encodeURIComponent(name)}`)
    const match = found.filter((candidate) => candidate.username === name)
    if (match.length !== 1) throw new Error(match.length ? "That username matches several tenants." : `No active user named “${name}”.`)
    return match[0].id
  }

  return <Sheet modal={false} open={open} onOpenChange={(open) => { if (!open && !busy && !remove) onClose() }}>
    <DetailSheet title={`Members of ${group.display_name}`} description={groupDescription(group.id)} onCloseAutoFocus={(event) => {
      if (!opener?.isConnected) return
      event.preventDefault()
      opener.focus()
    }}>
      <div className="grid gap-4">
      {error && <ErrorAlert>{error}</ErrorAlert>}
      <DataTable columns={memberColumns} data={members} rowId={(member) => member.tenant_id} empty="No members"
        actions={{ render: (member) => <div className="flex justify-end gap-1">
            <Button size="sm" variant="outline" disabled={busy} onClick={() => void change(() =>
              mutate(memberPath(member.tenant_id), "PUT", { role: member.role === "admin" ? "member" : "admin" }))}>
              {member.role === "admin" ? "Make member" : "Make admin"}</Button>
            <DropdownMenu>
              <DropdownMenuTrigger asChild><Button size="icon-sm" variant="ghost" disabled={busy} aria-label={`Actions for ${member.username}`}><Ellipsis /></Button></DropdownMenuTrigger>
              <DropdownMenuContent align="end"><DropdownMenuItem variant="destructive" onSelect={() => setRemove(member)}>Remove</DropdownMenuItem></DropdownMenuContent>
            </DropdownMenu>
          </div> }} />
      {platform ? <form className="grid gap-4 sm:grid-cols-[minmax(0,1fr)_9rem_auto] sm:items-end" onSubmit={(event) => {
        event.preventDefault()
        if (!busy && candidates.some((tenant) => tenant.id === user)) void change(async () => {
          await mutate(memberPath(user), "PUT", { role })
          setUser("")
        })
      }}>
        <Choice label="Add member" value={user} options={candidates.map((tenant) => ({ value: tenant.id, label: tenant.username }))} onChange={setUser} />
        <Choice label="Role" value={role} options={roles} onChange={setRole} />
        <Button type="submit" size="sm" disabled={!candidates.some((tenant) => tenant.id === user) || busy}>Add</Button>
      </form> : <form className="grid gap-2" onSubmit={(event) => {
        event.preventDefault()
        if (!busy && (user || query.trim())) void change(async () => {
          await mutate(memberPath(user || await resolveTyped()), "PUT", { role })
          setUser("")
          setQuery("")
        })
      }}>
        <div className="grid gap-4 sm:grid-cols-[minmax(0,1fr)_9rem_auto] sm:items-end">
          <TextField label="Add member by username" name="username" autoComplete="off" required value={query}
            onChange={(event) => { setQuery(event.currentTarget.value); setUser("") }} />
          <Choice label="Role" value={role} options={roles} onChange={setRole} />
          <Button type="submit" size="sm" disabled={(!user && !query.trim()) || busy}>Add</Button>
        </div>
        {suggestions.length > 0 && <div role="listbox" aria-label="Matching users" className="flex flex-wrap gap-1">
          {suggestions.map((candidate) => <Button key={candidate.id} type="button" size="sm" variant={user === candidate.id ? "default" : "outline"}
            aria-selected={user === candidate.id} disabled={busy} onClick={() => setUser(candidate.id)}>{candidate.username}</Button>)}
        </div>}
      </form>}
      </div>
      {remove && <ConfirmDialog title="Remove member" description={`${remove.username} · ${group.display_name}`} submit="Remove member"
        onClose={() => setRemove(undefined)} onConfirm={async () => {
          await mutate(memberPath(remove.tenant_id), "DELETE")
          refresh()
        }} />}
    </DetailSheet>
  </Sheet>
}

// The groups a non-platform administrator manages: one row per membership they administer,
// with the shared Members sheet. Only the members and roles are theirs to change.
function AdministeredGroups({ scope, refresh }: { scope: GroupScope; refresh: () => void }) {
  const administered = scope.memberships.filter((membership) => membership.role === "admin")
  const opener = useRef<HTMLButtonElement>(null)
  const [id, setId] = useState("")
  const roster = useQuery<Group>(id ? resource("groups", id) : "/api/v1/groups", undefined, { enabled: Boolean(id) })
  // The last opened roster keeps the closing sheet's content mounted until Radix removes it,
  // so closing slides the members out instead of vanishing. While the URL names another group
  // whose roster is still loading, the held one stays closed and the query shows its spinner.
  const heldRoster = useRef<{ id: string; group: Group } | undefined>(undefined)
  if (id && roster.data?.id === id) heldRoster.current = { id, group: roster.data }
  const openGroup = id && roster.data?.id === id ? roster.data : undefined
  const shownGroup = openGroup ?? heldRoster.current?.group
  const membershipColumn = dataTableColumns<GroupMembership>()
  const columns = membershipColumn.columns([
    membershipColumn.accessor("display_name", { header: "Group", meta: { className: "font-medium" } }),
    membershipColumn.accessor("status", { header: "Status", cell: ({ getValue }) => <Status value={getValue()} /> }),
  ])
  if (!administered.length) return <p className="text-sm text-muted-foreground">You do not administer any group.</p>
  return <>
    <DataTable columns={columns} data={administered} rowId={(membership) => membership.id} empty="No groups" enableSorting={false}
      actions={{ render: (membership) => <div className="flex justify-end gap-1">
        <Button size="sm" variant="outline" aria-label={`Members of ${membership.display_name}`} onClick={(event) => {
          opener.current = event.currentTarget
          setId(membership.id)
        }}>Members</Button>
      </div> }} />
    {shownGroup && <QueryState query={roster}>{shownGroup &&
      <Members key={shownGroup.id} group={shownGroup} open={Boolean(openGroup)} platform={false} onClose={() => setId("")} refresh={refresh} opener={opener.current} />}
    </QueryState>}
  </>
}

export function Groups({ refresh, me, scope }: PageProps) {
  const platform = me.role === "admin"
  const navigate = useNavigate()
  const query = useQuery<Group[]>(groupsPath, undefined, { enabled: platform })
  const billing = useQuery<AdminBilling>("/api/v1/admin/billing/summary", undefined, { enabled: platform })
  const [dialog, setDialog] = useState<GroupsDialog>()
  const membersOpener = useRef<HTMLButtonElement>(null)
  const [params, setParams] = useSearchParams()
  const members = query.data?.find((group) => group.id === params.get("selected"))
  // The last selected group keeps the closing sheet's content mounted until Radix removes it,
  // so closing slides the members out instead of vanishing.
  const heldMembers = useRef<Group | undefined>(undefined)
  if (members) heldMembers.current = members
  const shownMembers = members ?? heldMembers.current
  function select(id?: string) {
    const next = new URLSearchParams(params)
    if (id) next.set("selected", id)
    else next.delete("selected")
    setParams(next)
  }
  const create = <Button size="sm" onClick={() => setDialog({ type: "create" })}><Plus />Create group</Button>
  const columns = groupColumn.columns([
    groupColumn.accessor((group) => [group.display_name, group.id, group.description].join(" "), {
      id: "group", header: "Group", cell: ({ row: { original: group } }) => <>
        <span className="block max-w-64 truncate font-medium" title={group.display_name}>{group.display_name}</span>
        {group.description && <span className="line-clamp-2 max-w-64 text-xs text-muted-foreground" title={group.description}>{group.description}</span>}
      </>,
    }),
    groupColumn.accessor("cluster_queue", { header: "Cluster queue", cell: ({ getValue }) => getValue() || "default" }),
    groupColumn.accessor("cohort", { header: "Cohort", cell: ({ getValue }) => getValue() || "—" }),
    groupColumn.display({ id: "datasets", header: "Datasets", meta: { className: "max-w-64 whitespace-normal wrap-anywhere" },
      cell: ({ row: { original: group } }) => group.datasets_overridden ? group.allowed_datasets?.join(", ") || "None" : "Configured" }),
    groupColumn.accessor((group) => group.members?.length ?? 0, {
      id: "members", header: "Members", meta: { align: "right", className: numeric }, cell: ({ getValue }) => number(getValue()),
    }),
    groupColumn.accessor("balance_micros", { header: "Balance", meta: { align: "right", className: numeric },
      cell: ({ getValue }) => formatCredits(getValue(), billing.data?.currency) }),
    groupColumn.accessor("billing_state", { header: "Billing", cell: ({ getValue }) => <Status value={getValue()} /> }),
    groupColumn.accessor("status", { header: "Status", cell: ({ getValue }) => <Status value={getValue()} /> }),
  ])
  if (!platform) return <AdministeredGroups scope={scope} refresh={refresh} />
  return <>
    <QueryState query={query}>
      <DataTable columns={columns} data={query.data} rowId={(group) => group.id} empty="No groups" emptyAction={create}
        search={{ label: "Search groups" }} toolbar={() => <><div className="flex-1" />{create}</>}
        actions={{ render: (group) => <div className="flex justify-end gap-1">
          <Button size="sm" variant="outline" aria-label={`Members of ${group.display_name}`} onClick={(event) => {
            membersOpener.current = event.currentTarget
            select(group.id)
          }}>Members</Button>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button size="icon-sm" variant="ghost" aria-label={`Actions for ${group.display_name}`} title={`Actions for ${group.display_name}`}><Ellipsis /></Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem onSelect={() => setDialog({ type: "edit", group })}>Edit</DropdownMenuItem>
              <DropdownMenuItem onSelect={() => navigate(`/billing?group=${encodeURIComponent(group.id)}`)}>Billing</DropdownMenuItem>
              <DropdownMenuItem onSelect={() => setDialog({ type: "archive", group })}>
                {group.status === "archived" ? "Unarchive" : "Archive"}</DropdownMenuItem>
              <DropdownMenuItem variant="destructive" onSelect={() => setDialog({ type: "delete", group })}>Delete group</DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </div> }} />
    </QueryState>
    {dialog?.type === "create" && <CreateGroup onClose={() => setDialog(undefined)} refresh={refresh} />}
    {dialog?.type === "edit" && <EditGroup group={dialog.group} onClose={() => setDialog(undefined)} refresh={refresh} />}
    {dialog?.type === "archive" && <ConfirmDialog
      title={dialog.group.status === "archived" ? "Unarchive group" : "Archive group"} description={dialog.group.display_name}
      submit={dialog.group.status === "archived" ? "Unarchive group" : "Archive group"}
      onClose={() => setDialog(undefined)} onConfirm={async () => {
        await mutate(resource("admin/groups", dialog.group.id), "PATCH",
          { status: dialog.group.status === "archived" ? "active" : "archived" })
        refresh()
      }} />}
    {dialog?.type === "delete" && <ConfirmDialog title="Delete group" description={dialog.group.display_name} submit="Delete group"
      onClose={() => setDialog(undefined)} onConfirm={async () => {
        await mutate(resource("admin/groups", dialog.group.id), "DELETE")
        if (members?.id === dialog.group.id) select()
        refresh()
      }} />}
    {shownMembers && <Members key={shownMembers.id} group={shownMembers} open={Boolean(members)} platform onClose={() => select()} refresh={refresh} opener={membersOpener.current} />}
  </>
}
