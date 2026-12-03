import { useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { Cpu, Ellipsis, ExternalLink, ListTodo, Plus, Server, UsersRound } from "lucide-react"
import { Choice, ErrorAlert, FormDialog, formText, GridTable, MetricCards, numeric, pageSize, Pagination, QueryState, Section, Status, TextField } from "@/components/dashboard"
import { UserAvatar } from "@/components/user-avatar"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { Progress } from "@/components/ui/progress"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { TableCell, TableRow } from "@/components/ui/table"
import { messageOf, mutate, request, resource, useQuery } from "@/lib/api"
import { initializeAvatar } from "@/lib/avatar"
import { date, formatCredits, number, parseCredits, quantity } from "@/lib/format"
import type { AccountStatus, AdminBilling, AdminTenantInfo, AdminTenants, AuditEntry, ClusterInfo, ClusterNode, DatasetInfo, MeResponse, Page, Role } from "@/lib/types"
import { type PageProps, QueueBars } from "./overview"

const roles = [{ value: "member", label: "Member" }, { value: "admin", label: "Admin" }]
const tenantsPath = "/api/v1/admin/tenants"
type TenantDialog = { type: "edit" | "delete"; tenant: AdminTenantInfo } | { type: "create" }

function CreateUser({ onClose, refresh }: { onClose: () => void; refresh: () => void }) {
  const [role, setRole] = useState("member")
  return <FormDialog title="Create Local User" description="Local account" submit="Create user" onClose={onClose} onSubmit={async (form) => {
    const initial = formText(form, "credit")
    const credit = initial ? parseCredits(initial) : 0
    if (credit === null || credit < 0) throw new Error("Enter a non-negative credit amount with up to six decimal places.")
    const response = await request("/api/v1/admin/users", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        username: formText(form, "username"), email: formText(form, "email"), password: String(form.get("password") ?? ""),
        role, cluster_queue: formText(form, "queue"), cohort: formText(form, "cohort"), initial_credit_micros: credit,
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
    <TextField label="Cluster queue" name="queue" />
    <TextField label="Cohort" name="cohort" />
    <TextField label="Initial credit" name="credit" inputMode="decimal" />
  </FormDialog>
}

function EditTenant({ tenant, onClose, refresh }: { tenant: AdminTenantInfo; onClose: () => void; refresh: () => void }) {
  const client = useQueryClient()
  const [role, setRole] = useState<Role>(tenant.role)
  const [savedExemption, setSavedExemption] = useState(tenant.public_approval_exempt)
  const [exempt, setExempt] = useState(savedExemption)
  const datasets = useQuery<DatasetInfo[] | null>("/api/v1/datasets")
  const assigned = tenant.allowed_datasets?.join(", ") ?? ""
  const [allowed, setAllowed] = useState(assigned)
  const [restrict, setRestrict] = useState(tenant.datasets_overridden)
  return <FormDialog title="Edit Governance" description={tenant.username} submit="Save changes" onClose={onClose} onSubmit={async (form) => {
    const patch: Record<string, unknown> = {}
    const fields = { role, cluster_queue: formText(form, "queue"), cohort: formText(form, "cohort"), isolation_profile: formText(form, "isolation") }
    for (const key of Object.keys(fields) as (keyof typeof fields)[]) {
      if (fields[key] !== (tenant[key] ?? "")) patch[key] = fields[key]
    }
    if (!restrict && tenant.datasets_overridden) {
      patch.reset_allowed_datasets = true
    } else if (restrict && (allowed !== assigned || !tenant.datasets_overridden)) {
      patch.allowed_datasets = [...new Set(allowed.split(",").map((item) => item.trim()).filter(Boolean))]
    }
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
    <TextField label="Cluster queue" name="queue" defaultValue={tenant.cluster_queue} />
    <TextField label="Cohort" name="cohort" defaultValue={tenant.cohort} />
    <TextField label="Isolation profile" name="isolation" defaultValue={tenant.isolation_profile} />
    <label className="flex items-center gap-2 text-sm"><Switch checked={exempt} onCheckedChange={setExempt} />Exempt from public artifact approval</label>
    <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={restrict} onChange={(event) => setRestrict(event.target.checked)} />Override allowed datasets</label>
    {restrict && <div className="grid gap-2">
      <TextField label="Allowed datasets (comma-separated)" value={allowed} onChange={(event) => setAllowed(event.target.value)} />
      {!!datasets.data?.length && <div className="flex flex-wrap gap-1">{datasets.data.filter((dataset) => !allowed.split(",").map((name) => name.trim()).includes(dataset.name)).map((dataset) =>
        <Button key={dataset.name} type="button" size="xs" variant="outline" onClick={() => setAllowed((value) => [value.trim(), dataset.name].filter(Boolean).join(", "))}><Plus />{dataset.name}</Button>)}</div>}
    </div>}
  </FormDialog>
}

export function Users({ me, refresh }: PageProps & { me: MeResponse }) {
  const data = useQuery<AdminTenants>(tenantsPath)
  const billing = useQuery<AdminBilling>("/api/v1/admin/billing/summary")
  const [search, setSearch] = useState("")
  const [status, setStatus] = useState("all")
  const [dialog, setDialog] = useState<TenantDialog>()
  const [error, setError] = useState("")
  const pending = useRef(new Set<string>())
  const [busy, setBusy] = useState<string[]>([])
  const url = data.data?.gitea_auth_sources_url || me.gitea_auth_sources_url
  const term = search.trim().toLowerCase()
  const tenants = (data.data?.tenants ?? []).filter((tenant) =>
    (status === "all" || tenant.status === status) && [tenant.username, tenant.email, tenant.namespace].some((value) => value?.toLowerCase().includes(term)),
  )
  const tenantBilling = new Map((billing.data?.tenants ?? []).map((tenant) => [tenant.tenant_id, tenant]))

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
    <div className="flex flex-wrap items-center gap-2">
      <Input type="search" aria-label="Search users" placeholder="Search users…" value={search} onChange={(event) => setSearch(event.target.value)} className="h-8 w-full sm:w-56" />
      <Select value={status} onValueChange={setStatus}>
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
      {data.data?.directory_enabled && <Button size="sm" onClick={() => setDialog({ type: "create" })}><Plus />Create Local User</Button>}
    </div>
    {error && <ErrorAlert>{error}</ErrorAlert>}
    <QueryState query={data}><GridTable columns={["User", "Source", "Role", "Status", "Queue", "Cohort", "Balance", "Billing", "Actions"]}
      empty={term || status !== "all" ? "No matching tenants" : "No tenants"}>
      {tenants.length ? tenants.map((tenant) => <TableRow key={tenant.id || `directory/${tenant.username}`}>
        <TableCell><div className="flex items-center gap-2"><UserAvatar account={tenant} /><div>
          <div className="font-medium">{tenant.username}</div><div className="text-xs text-muted-foreground">{tenant.email}</div>
        </div></div></TableCell>
        <TableCell><Badge variant={tenant.auth_source === "external_sso" ? "secondary" : "outline"}>{tenant.auth_source === "external_sso" ? "External SSO" : "Local"}</Badge></TableCell>
        <TableCell><Status value={tenant.role} /></TableCell><TableCell><Status value={tenant.status} />{!tenant.id && <div className="mt-1 text-xs text-muted-foreground">First sign-in required</div>}</TableCell>
        <TableCell className={numeric}>{tenant.cluster_queue || "—"}</TableCell><TableCell>{tenant.cohort || "—"}</TableCell>
        <TableCell className={numeric}>{formatCredits(tenantBilling.get(tenant.id)?.balance_micros, billing.data?.currency)}</TableCell>
        <TableCell><Status value={tenantBilling.get(tenant.id)?.billing_state} /></TableCell>
        <TableCell className="text-right"><DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button size="icon-sm" variant="ghost" aria-label={`Actions for ${tenant.username}`} title={`Actions for ${tenant.username}`}
              disabled={tenant.auth_source !== "local" && (!tenant.id || busy.includes(tenant.id))}><Ellipsis /></Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuItem disabled={!tenant.id || busy.includes(tenant.id)}
              onSelect={() => void updateStatus(tenant, tenant.status === "active" ? "suspended" : "active")}>
              {tenant.status === "active" ? "Suspend" : "Approve"}
            </DropdownMenuItem>
            <DropdownMenuItem disabled={!tenant.id || busy.includes(tenant.id)} onSelect={() => setDialog({ type: "edit", tenant })}>Edit</DropdownMenuItem>
            {tenant.auth_source === "local" && <DropdownMenuItem variant="destructive" onSelect={() => setDialog({ type: "delete", tenant })}>Delete user</DropdownMenuItem>}
          </DropdownMenuContent>
        </DropdownMenu></TableCell>
      </TableRow>) : null}
    </GridTable></QueryState>
    {dialog?.type === "create" && <CreateUser onClose={() => setDialog(undefined)} refresh={refresh} />}
    {dialog?.type === "edit" && <EditTenant tenant={dialog.tenant} onClose={() => setDialog(undefined)} refresh={refresh} />}
    {dialog?.type === "delete" && <FormDialog title="Delete user" description={dialog.tenant.username} submit="Delete user" destructive onClose={() => setDialog(undefined)}
      onSubmit={async () => { await mutate(resource("admin/users", dialog.tenant.username), "DELETE"); refresh() }} />}
  </>
}

function taintsOf(node: ClusterNode) {
  return node.taints?.map((taint) => typeof taint === "string" ? taint : `${taint.key}${taint.value ? `=${taint.value}` : ""}${taint.effect ? `:${taint.effect}` : ""}`).join(", ") || "—"
}

function GPUBar({ label, value, detail }: { label: string; value?: number; detail?: string }) {
  return <div className="grid gap-1.5">
    <div className="flex flex-wrap justify-between gap-1.5 text-xs"><span>{label}</span><span className={numeric}>{detail ?? (value == null ? "—" : `${number(value)}%`)}</span></div>
    {value != null && <Progress aria-label={label} value={Math.min(100, Math.max(0, value))} className="h-1.5" />}
  </div>
}

export function Cluster() {
  const query = useQuery<ClusterInfo>("/api/v1/admin/cluster")
  const tenants = useQuery<AdminTenants>("/api/v1/admin/tenants")
  const data = query.data
  const nodes = data?.nodes ?? []
  const queues = data?.queues ?? []
  const pending = queues.reduce((total, queue) => total + queue.pending_workloads, 0)
  const queued = queues.reduce((total, queue) => total + Math.max(queue.reserving_workloads ?? 0, queue.admitted_workloads), pending)
  const gpuSlots = nodes.reduce((total, node) => total + (node.gpu_allocatable ? quantity(node.gpu_allocatable) : 0), 0)
  return <QueryState query={query}>
    <MetricCards metrics={[
      { label: "Ready Nodes", value: `${nodes.filter((node) => node.ready).length} / ${nodes.length}`, icon: <Server /> },
      { label: "GPU / vGPU", value: number(gpuSlots), icon: <Cpu />, subtitle: data?.hami?.enabled ? `Allocatable · ${data.hami.gpus?.length ?? 0} HAMi devices` : "Allocatable" },
      { label: "Queue Workloads", value: number(queued), icon: <ListTodo />, subtitle: `${pending} pending` },
      { label: "Active Tenants", value: tenants.data ? (tenants.data.tenants ?? []).filter((tenant) => tenant.id && tenant.status === "active").length : "—", icon: <UsersRound /> },
    ]} />
    <Section title="Nodes"><GridTable columns={["Node", "Status", "Roles", "Taints", "CPU", "RAM", "GPU"]} empty="No nodes">
      {data?.nodes?.length ? data.nodes.map((node) => <TableRow key={node.name}>
        <TableCell className="font-medium">{node.name}</TableCell><TableCell><Status value={node.ready ? "Ready" : "Not ready"} /></TableCell>
        <TableCell>{node.roles?.join(", ") || "—"}</TableCell><TableCell className="max-w-64 whitespace-normal">{taintsOf(node)}</TableCell>
        <TableCell className={numeric}>{node.cpu_allocatable ?? "—"}</TableCell>
        <TableCell className={numeric}>{node.memory_allocatable ?? "—"}</TableCell>
        <TableCell className={numeric}>{node.gpu_allocatable ?? "—"}</TableCell>
      </TableRow>) : null}
    </GridTable></Section>
    <Section title="Kueue ClusterQueues"><GridTable columns={["Queue", "Cohort", "Pending", "Reserving", "Admitted"]} empty="No cluster queues">
      {data?.queues?.length ? data.queues.map((queue) => <TableRow key={queue.name}>
        <TableCell className="font-medium">{queue.name}</TableCell><TableCell>{queue.cohort || "—"}</TableCell>
        <TableCell className={numeric}>{queue.pending_workloads}</TableCell><TableCell className={numeric}>{queue.reserving_workloads ?? "—"}</TableCell><TableCell className={numeric}>{queue.admitted_workloads}</TableCell>
      </TableRow>) : null}
    </GridTable>
    {data?.queues?.filter((queue) => queue.nominal_quota && Object.keys(queue.nominal_quota).length > 0).map((queue) => <QueueBars key={queue.name} queue={queue} />)}
    </Section>
    <Section title="HAMi vGPUs"><GridTable columns={["GPU", "Node", "Allocation", "Real utilization"]} empty={data?.hami?.enabled ? "No GPU metrics" : "HAMi is disabled"}>
      {data?.hami?.enabled && data.hami.gpus?.length ? data.hami.gpus.map((gpu) => {
        const { memory_allocated_bytes: allocated, memory_total_bytes: total, memory_used_bytes: used } = gpu
        const memory = (value?: number) => value != null && total ? 100 * value / total : undefined
        const mib = (bytes: number) => number(bytes / (1024 * 1024))
        return <TableRow key={gpu.device_uuid}>
          <TableCell><div className={numeric}>{gpu.device_uuid}</div>{gpu.model && <div className="text-xs text-muted-foreground">{gpu.model}</div>}</TableCell>
          <TableCell>{gpu.node || "—"}</TableCell>
          <TableCell className="min-w-48"><GPUBar label="Memory reserved" value={memory(allocated)} detail={allocated == null ? undefined : total ? `${mib(allocated)} / ${mib(total)} MiB` : `${mib(allocated)} MiB`} />
            {gpu.core_allocated_ratio != null && <div className="mt-2"><GPUBar label="GPU cores reserved" value={100 * gpu.core_allocated_ratio} /></div>}</TableCell>
          <TableCell className="min-w-48"><GPUBar label="GPU utilization" value={gpu.core_utilization_ratio == null ? undefined : 100 * gpu.core_utilization_ratio} />
            {used != null && <div className="mt-2"><GPUBar label="Memory used" value={memory(used)} detail={total ? `${mib(used)} / ${mib(total)} MiB` : `${mib(used)} MiB`} /></div>}</TableCell>
        </TableRow>
      }) : null}
    </GridTable></Section>
  </QueryState>
}

function auditDetail(entry: AuditEntry) {
  const value = entry.detail ?? entry.detail_json
  return typeof value === "string" ? value : value == null ? "" : JSON.stringify(value)
}

export function Audit() {
  const [offset, setOffset] = useState(0)
  const [filter, setFilter] = useState("")
  const term = filter.trim()
  const query = new URLSearchParams({ limit: String(pageSize), offset: String(offset) })
  if (term) query.set("q", term)
  const logs = useQuery<Page<AuditEntry>>(`/api/v1/admin/audit?${query}`)
  const entries = logs.data?.entries ?? []
  return <>
    <Input type="search" aria-label="Search audit entries" placeholder="Search audit entries…" value={filter}
      onChange={(event) => {
        setFilter(event.target.value)
        setOffset(0)
      }} className="h-8 w-full sm:w-64" />
    <QueryState query={logs}><GridTable columns={["Date", "Actor", "Action", "Target", "Detail"]} empty={term ? "No matching entries" : "No audit entries"}>
      {entries.length ? entries.map((entry, index) => <TableRow key={entry.id ?? index}>
        <TableCell>{date(entry.created_at)}</TableCell><TableCell>{entry.actor}</TableCell>
        <TableCell className={numeric}>{entry.action}</TableCell><TableCell className={numeric}>{entry.target}</TableCell>
        <TableCell className="max-w-md whitespace-normal [overflow-wrap:anywhere]">{auditDetail(entry) || "—"}</TableCell>
      </TableRow>) : null}
    </GridTable><Pagination offset={offset} total={logs.data?.total ?? 0} onChange={setOffset} /></QueryState>
  </>
}
