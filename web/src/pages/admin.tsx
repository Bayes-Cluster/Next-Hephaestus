import { useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { Cpu, Ellipsis, ExternalLink, ListTodo, Plus, Server, UsersRound } from "lucide-react"
import { Choice, ConfirmDialog, DetailSheet, ErrorAlert, FormDialog, formText, MetricCards, numeric, PageToolbar, pageSize, QueryState, Section, Status, TextField } from "@/components/dashboard"
import { DataTable, dataTableColumns } from "@/components/data-table"
import { UserAvatar } from "@/components/user-avatar"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { Sheet, SheetTrigger } from "@/components/ui/sheet"
import { messageOf, mutate, request, resource, useQuery } from "@/lib/api"
import { initializeAvatar } from "@/lib/avatar"
import { candidateOptions, useAdminOptions } from "@/lib/options"
import { date, number } from "@/lib/format"
import type { AccountStatus, AdminTenantInfo, AdminTenants, AuditEntry, ClusterInfo, Page, QueueInfo, Role } from "@/lib/types"
import { GpuFleet, gpuFleet, gpuMetric } from "./gpu-fleet"
import { type PageProps, QueueBars } from "./overview"

export const roles = [{ value: "member", label: "Member" }, { value: "admin", label: "Admin" }]
const tenantsPath = "/api/v1/admin/tenants"
type TenantDialog = { type: "edit" | "delete"; tenant: AdminTenantInfo } | { type: "create" }

function CreateUser({ onClose, refresh }: { onClose: () => void; refresh: () => void }) {
  const [role, setRole] = useState("member")
  return <FormDialog title="Create Local User" description="Local account" submit="Create user" onClose={onClose} onSubmit={async (form) => {
    const response = await request("/api/v1/admin/users", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        username: formText(form, "username"), email: formText(form, "email"), password: String(form.get("password") ?? ""),
        role,
      }),
    })
    refresh()
    void response.json().then((tenant: AdminTenantInfo) => {
      if (tenant.id && tenant.avatar_seed) return initializeAvatar(tenant, `${resource("admin/tenants", tenant.id)}/avatar/init`).then(refresh)
    }).catch(() => {})
  }}>
    <TextField label="Username" name="username" autoComplete="off" required />
    <TextField label="Email" name="email" type="email" autoComplete="off" required />
    <TextField label="Password" name="password" type="password" autoComplete="new-password" required />
    <Choice label="Role" value={role} options={roles} onChange={setRole} />
  </FormDialog>
}

export function EditTenant({ tenant, onClose, refresh }: { tenant: AdminTenantInfo; onClose: () => void; refresh: () => void }) {
  const client = useQueryClient()
  const options = useAdminOptions()
  const [role, setRole] = useState<Role>(tenant.role)
  const [profile, setProfile] = useState(tenant.isolation_profile ?? "")
  const [savedExemption, setSavedExemption] = useState(tenant.public_approval_exempt)
  const [exempt, setExempt] = useState(savedExemption)
  const [resetVolumes, setResetVolumes] = useState(false)
  return <FormDialog title="Edit Governance" description={tenant.username} submit="Save changes" onClose={onClose} onSubmit={async (form) => {
    const patch: Record<string, unknown> = {}
    const fields = { role, isolation_profile: profile }
    for (const key of Object.keys(fields) as (keyof typeof fields)[]) {
      if (fields[key] !== (tenant[key] ?? "")) patch[key] = fields[key]
    }
    // Storage quotas: an empty max_storage restores the platform default, and the checkbox
    // clears the volume count. Both ride the tenants PATCH this dialog already sends.
    const storageText = String(form.get("max_storage") ?? "").trim()
    if (storageText !== (tenant.max_storage ?? "")) patch.max_storage = storageText
    const volumes = String(form.get("max_volumes") ?? "").trim()
    if (resetVolumes) patch.reset_max_volumes = true
    else if (volumes !== "" && String(tenant.max_volumes ?? "") !== volumes) patch.max_volumes = Number(volumes)
    const exemptionChanged = exempt !== savedExemption
    if (exemptionChanged) {
      try {
        await mutate(resource("admin/storage/settings/tenants", tenant.id), "PATCH", { public_approval_exempt: exempt })
      } catch (error) {
        setExempt(savedExemption)
        throw error
      }
      setSavedExemption(exempt)
      await client.cancelQueries({ queryKey: ["api", tenantsPath], exact: true })
      client.setQueryData<AdminTenants>(["api", tenantsPath], (data) => data && {
        ...data,
        tenants: data.tenants?.map((item) => item.id === tenant.id ? { ...item, public_approval_exempt: exempt } : item) ?? null,
      })
    }
    if (Object.keys(patch).length) {
      try {
        await mutate(resource("admin/tenants", tenant.id), "PATCH", patch)
      } catch (error) {
        if (exemptionChanged) throw new Error(`Public approval exemption saved. ${messageOf(error)}`)
        throw error
      }
      refresh()
    }
  }}>
    <Choice label="Role" value={role} options={roles} onChange={(value) => setRole(value as Role)} />
    <Choice label="Isolation profile" value={profile} onChange={setProfile}
      options={[{ value: "", label: "Any" }, ...candidateOptions(options.data?.isolation_profiles, profile, "unknown")]} />
    {options.error && <p role="alert" className="text-sm text-destructive">{options.error}</p>}
    <label className="flex items-center gap-2 text-sm"><Switch checked={exempt} onCheckedChange={setExempt} />Exempt from public artifact approval</label>
    <TextField label="Max storage (empty restores the default)" name="max_storage" defaultValue={tenant.max_storage ?? ""} />
    <TextField label="Max volumes" name="max_volumes" type="number" min={0} disabled={resetVolumes}
      defaultValue={tenant.max_volumes != null ? String(tenant.max_volumes) : ""} />
    <label className="flex items-center gap-2 text-sm"><Switch checked={resetVolumes} onCheckedChange={setResetVolumes} />Clear the volume limit</label>
  </FormDialog>
}

const tenantColumn = dataTableColumns<AdminTenantInfo>()
const tenantColumns = tenantColumn.columns([
  // The search covers the name, email and namespace together.
  tenantColumn.accessor((tenant) => [tenant.username, tenant.email, tenant.namespace].join(" "), {
    id: "user", header: "User",
    cell: ({ row }) => <div className="flex items-center gap-2"><UserAvatar account={row.original} /><div>
      <div className="font-medium">{row.original.username}</div>
      {row.original.email && <div className="text-xs text-muted-foreground">{row.original.email}</div>}
    </div></div>,
  }),
  tenantColumn.accessor((tenant) => tenant.auth_source === "external_sso" ? "External SSO" : "Local", {
    id: "source", header: "Source", enableGlobalFilter: false,
    cell: ({ getValue }) => <Badge variant={getValue() === "External SSO" ? "secondary" : "outline"}>{getValue()}</Badge>,
  }),
  tenantColumn.accessor("role", { header: "Role", enableGlobalFilter: false, cell: ({ getValue }) => <Badge variant="secondary" className="capitalize">{getValue()}</Badge> }),
  tenantColumn.accessor("status", {
    header: "Status", enableGlobalFilter: false,
    cell: ({ row }) => <><Status value={row.original.status} />{!row.original.id && <div className="mt-1 text-xs text-muted-foreground">First sign-in required</div>}</>,
  }),
])

function TenantMenu({ tenant, busy, updateStatus, edit }: {
  tenant: AdminTenantInfo; busy: string[]; updateStatus: (tenant: AdminTenantInfo, status: AccountStatus) => void; edit: (dialog: TenantDialog) => void
}) {
  return <DropdownMenu>
    <DropdownMenuTrigger asChild>
      <Button size="icon-sm" variant="ghost" aria-label={`Actions for ${tenant.username}`} title={`Actions for ${tenant.username}`}
        disabled={tenant.auth_source !== "local" && (!tenant.id || busy.includes(tenant.id))}><Ellipsis /></Button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="end">
      <DropdownMenuItem disabled={!tenant.id || busy.includes(tenant.id)}
        onSelect={() => void updateStatus(tenant, tenant.status === "active" ? "suspended" : "active")}>
        {tenant.status === "active" ? "Suspend" : "Approve"}
      </DropdownMenuItem>
      <DropdownMenuItem disabled={!tenant.id || busy.includes(tenant.id)} onSelect={() => edit({ type: "edit", tenant })}>Edit</DropdownMenuItem>
      {tenant.auth_source === "local" && <DropdownMenuItem variant="destructive" onSelect={() => edit({ type: "delete", tenant })}>Delete user</DropdownMenuItem>}
    </DropdownMenuContent>
  </DropdownMenu>
}

export function Users({ me, refresh }: PageProps) {
  const data = useQuery<AdminTenants>(tenantsPath)
  const [dialog, setDialog] = useState<TenantDialog>()
  const [error, setError] = useState("")
  const pending = useRef(new Set<string>())
  const [busy, setBusy] = useState<string[]>([])
  const url = data.data?.gitea_auth_sources_url || me.gitea_auth_sources_url
  const create = data.data?.directory_enabled && <Button size="sm" onClick={() => setDialog({ type: "create" })}><Plus />Create Local User</Button>

  async function updateStatus(tenant: AdminTenantInfo, status: AccountStatus) {
    if (pending.current.has(tenant.id)) return
    pending.current.add(tenant.id)
    setBusy([...pending.current])
    setError("")
    try {
      await mutate(resource("admin/tenants", tenant.id), "PATCH", { status })
      refresh()
    } catch (err) {
      setError(messageOf(err))
    } finally {
      pending.current.delete(tenant.id)
      setBusy([...pending.current])
    }
  }

  return <>
    {error && <ErrorAlert>{error}</ErrorAlert>}
    <QueryState query={data}>
      <DataTable columns={tenantColumns} actions={{ render: (tenant) => <TenantMenu tenant={tenant} busy={busy} updateStatus={updateStatus} edit={setDialog} /> }}
        data={data.data?.tenants} rowId={(tenant) => tenant.id || `directory/${tenant.username}`}
        search={{ label: "Search users" }} pageSize={pageSize} empty="No tenants" emptyAction={create}
        toolbar={(table) => <>
          <Select value={String(table.getColumn("status")?.getFilterValue() ?? "all")}
            onValueChange={(value) => table.getColumn("status")?.setFilterValue(value === "all" ? "" : value)}>
            <SelectTrigger aria-label="Account status" size="sm" className="min-w-28"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="all">All</SelectItem>
              <SelectItem value="active">Active</SelectItem>
              <SelectItem value="pending_approval">Pending</SelectItem>
              <SelectItem value="suspended">Suspended</SelectItem>
            </SelectContent>
          </Select>
          <div className="flex-1" />
          {url && /^https?:\/\//i.test(url) && <Button asChild size="sm" variant="outline"><a href={url} target="_blank" rel="noopener noreferrer"><ExternalLink />Gitea Auth Sources</a></Button>}
          {create}
        </>} />
    </QueryState>
    {dialog?.type === "create" && <CreateUser onClose={() => setDialog(undefined)} refresh={refresh} />}
    {dialog?.type === "edit" && <EditTenant tenant={dialog.tenant} onClose={() => setDialog(undefined)} refresh={refresh} />}
    {dialog?.type === "delete" && <ConfirmDialog title="Delete user" description={dialog.tenant.username} submit="Delete user" onClose={() => setDialog(undefined)}
      onConfirm={async () => { await mutate(resource("admin/users", dialog.tenant.username), "DELETE"); refresh() }} />}
  </>
}

const queueColumn = dataTableColumns<QueueInfo>()
const queueColumns = queueColumn.columns([
  queueColumn.accessor("name", { header: "Queue", meta: { className: "font-medium" }, cell: ({ row: { original: queue } }) =>
    Object.values(queue.nominal_quota ?? {}).some((resources) => Object.keys(resources).length > 0)
      ? <Sheet>
        <SheetTrigger asChild><Button variant="link" className="h-auto whitespace-normal p-0 text-left wrap-anywhere">{queue.name}</Button></SheetTrigger>
        <DetailSheet title={queue.name}><QueueBars queue={queue} /></DetailSheet>
      </Sheet>
      : queue.name }),
  queueColumn.accessor("cohort", { header: "Cohort", cell: ({ getValue }) => getValue() || "—" }),
  queueColumn.accessor("pending_workloads", { header: "Pending", meta: { align: "right", className: numeric }, cell: ({ getValue }) => number(getValue()) }),
  queueColumn.accessor("reserving_workloads", { header: "Reserving", meta: { align: "right", className: numeric }, cell: ({ getValue }) => {
    const reserving = getValue()
    return reserving == null ? "—" : number(reserving)
  } }),
  queueColumn.accessor("admitted_workloads", { header: "Admitted", meta: { align: "right", className: numeric }, cell: ({ getValue }) => number(getValue()) }),
])

export function Cluster() {
  const query = useQuery<ClusterInfo>("/api/v1/admin/cluster")
  const tenants = useQuery<AdminTenants>("/api/v1/admin/tenants")
  const fleet = query.data && gpuFleet(query.data)
  const nodes = query.data?.nodes ?? []
  const queues = query.data?.queues ?? []
  const pending = queues.reduce((total, queue) => total + queue.pending_workloads, 0)
  const queued = queues.reduce((total, queue) => total + Math.max(queue.reserving_workloads ?? 0, queue.admitted_workloads), pending)
  return <QueryState query={query}>{fleet && <>
    <MetricCards metrics={[
      { label: "Ready Nodes", value: `${nodes.filter((node) => node.ready).length} / ${nodes.length}`, icon: <Server /> },
      { ...gpuMetric(fleet), icon: <Cpu /> },
      { label: "Queue Workloads", value: number(queued), icon: <ListTodo />, subtitle: `${pending} pending` },
      { label: "Active Tenants", value: tenants.data ? (tenants.data.tenants ?? []).filter((tenant) => tenant.id && tenant.status === "active").length : "—", icon: <UsersRound /> },
    ]} />
    <Section title="GPU Fleet"><GpuFleet fleet={fleet} /></Section>
    <Section title="Kueue ClusterQueues">
      <DataTable columns={queueColumns} data={queues} rowId={(queue) => queue.name} empty="No cluster queues" />
    </Section>
  </>}</QueryState>
}

function auditDetail(entry: AuditEntry): string {
  let value: unknown = entry.detail ?? entry.detail_json
  if (typeof value === "string") {
    const raw = value
    try { value = JSON.parse(raw) } catch { return raw }
  }
  return typeof value === "string" ? value : value == null ? "" : JSON.stringify(value, null, 2)
}

const auditColumn = dataTableColumns<AuditEntry>()
const auditColumns = auditColumn.columns([
  auditColumn.accessor("created_at", { header: "Date", meta: { className: numeric }, cell: ({ getValue }) => date(getValue(), { seconds: true }) }),
  auditColumn.accessor("actor", { header: "Actor" }),
  auditColumn.accessor("action", { header: "Action", meta: { className: numeric } }),
  auditColumn.accessor("target", { header: "Target", meta: { className: numeric } }),
  auditColumn.display({ id: "detail", header: "Detail", cell: ({ row: { original: entry } }) => {
    const detail = auditDetail(entry)
    return detail ? <Sheet>
      <SheetTrigger asChild><Button size="sm" variant="outline">View details</Button></SheetTrigger>
      <DetailSheet title="Audit details" description={`${entry.actor} · ${entry.action} · ${entry.target}`}>
        <pre className="rounded-md border bg-muted/50 p-3 font-mono text-xs leading-5 whitespace-pre-wrap wrap-anywhere">{detail}</pre>
      </DetailSheet>
    </Sheet> : "—"
  } }),
])

export function Audit() {
  const [offset, setOffset] = useState(0)
  const [filter, setFilter] = useState("")
  const term = filter.trim()
  const query = new URLSearchParams({ limit: String(pageSize), offset: String(offset) })
  if (term) query.set("q", term)
  const logs = useQuery<Page<AuditEntry>>(`/api/v1/admin/audit?${query}`)
  return <>
    <PageToolbar filters={<Input type="search" aria-label="Search audit entries" placeholder="Search audit entries…" value={filter}
      onChange={(event) => {
        setFilter(event.target.value)
        setOffset(0)
      }} className="h-8 w-full sm:w-60" />} />
    <QueryState query={logs}>
      <DataTable columns={auditColumns} data={logs.data?.entries} rowId={(entry, index) => String(entry.id ?? index)}
        empty={term ? "No matching entries" : "No audit entries"}
        pageSize={pageSize} page={{ index: offset / pageSize, total: logs.data?.total ?? 0, onChange: (index) => setOffset(index * pageSize) }} />
    </QueryState>
  </>
}
