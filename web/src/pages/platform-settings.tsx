import { useState } from "react"
import { MoreHorizontal, Pencil, RotateCcw } from "lucide-react"
import { ConfirmDialog, Field, FormDialog, QueryState, TextField, numeric } from "@/components/dashboard"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card } from "@/components/ui/card"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Textarea } from "@/components/ui/textarea"
import { mutate, resource, useQuery } from "@/lib/api"
import { formatBytes, formatCPU, formatDuration, formatMemory, number } from "@/lib/format"

const fields = {
  "server.devpod_idle_timeout_minutes": ["Workloads & Limits", "DevPod Idle Timeout", "minutes"],
  "server.devpod_max_idle_timeout_minutes": ["Workloads & Limits", "Maximum DevPod Idle Timeout", "minutes"],
  "server.devpod_max_runtime_minutes": ["Workloads & Limits", "DevPod Runtime", "minutes"],
  "server.devpod_max_runtime_limit_minutes": ["Workloads & Limits", "Maximum DevPod Runtime", "minutes"],
  "server.max_shm_size": ["Workloads & Limits", "Maximum Shared Memory", "quantity"],
  "server.max_scratch_size": ["Workloads & Limits", "Maximum Scratch Storage", "quantity"],
  "workload.finished_ttl_seconds": ["Workloads & Limits", "Finished Workload Retention", "seconds"],
  "git.allowed_hosts": ["Git Policy", "Allowed Git Hosts", "hosts"],
  "git.credential_hosts": ["Git Policy", "Git Credential Hosts", "hosts"],
  "server.max_patch_bytes": ["Git Policy", "Maximum Patch Size", "bytes"],
  "metrics.idle_cpu_threshold": ["Idle Detection", "Idle CPU Threshold", "millicores"],
  "metrics.idle_gpu_threshold": ["Idle Detection", "Idle GPU Threshold", "percent"],
} as const

type Key = keyof typeof fields
type Value = string | string[] | number
type Setting = { key: Key; effective: Value; default: Value; override: Value | null }
const collection = "admin/settings"

function display(key: Key, value: Value) {
  if (Array.isArray(value)) return value.join(", ") || "No hosts"
  if (value === "") return "—"
  switch (fields[key][2]) {
    case "quantity": return formatMemory(String(value))
    case "bytes": return formatBytes(Number(value))
    case "minutes": return formatDuration(Number(value) * 60_000)
    case "seconds": return formatDuration(Number(value) * 1000)
    case "millicores": return formatCPU(Number(value))
    case "percent": return `${number(Number(value))}%`
    default: return value
  }
}

function SettingDialog({ setting, reset, onClose, refresh }: { setting: Setting; reset: boolean; onClose: () => void; refresh: () => void }) {
  const [, label, unit] = fields[setting.key]
  const path = resource(collection, setting.key)
  if (reset) return <ConfirmDialog title={`Reset ${label}?`} description={`YAML default: ${display(setting.key, setting.default)}`}
    submit="Reset to YAML default" onClose={onClose} onConfirm={async () => { await mutate(path, "DELETE"); refresh() }} />

  const hosts = unit === "hosts"
  const quantity = unit === "quantity"
  return <FormDialog title={`Edit ${label}`} description={setting.key} submit="Save changes" onClose={onClose}
    onSubmit={async (form) => {
      const input = String(form.get("value")).trim()
      const value = hosts ? input.split(/\r?\n/).map((host) => host.trim()).filter(Boolean) : quantity ? input : Number(input)
      await mutate(path, "PATCH", { value })
      refresh()
    }}>
    {hosts ? <Field label="Hosts (one per line)">{(id) => <Textarea id={id} name="value" rows={5}
      className="font-mono" defaultValue={(setting.effective as string[]).join("\n")} />}</Field>
      : <TextField name="value" label={quantity ? `${label} (e.g. 1Gi)` : `${label} (${unit})`} defaultValue={String(setting.effective)}
        type={quantity ? "text" : "number"} required={!quantity} step={unit === "percent" || unit === "millicores" ? "any" : undefined} />}
  </FormDialog>
}

export function PlatformSettings({ refresh }: { refresh: () => void }) {
  const query = useQuery<Setting[]>("/api/v1/" + collection)
  const [action, setAction] = useState<{ setting: Setting; reset: boolean }>()
  const settings = new Map(query.data?.map((setting) => [setting.key, setting]))
  const groups = ["Workloads & Limits", "Git Policy", "Idle Detection"] as const
  const keys = Object.keys(fields) as Key[]
  return <QueryState query={query}>
    {!keys.some((key) => settings.has(key)) && <p className="text-sm text-muted-foreground">No platform settings</p>}
    {groups.map((group) => {
      const rows = keys.flatMap((key) => {
        const setting = settings.get(key)
        return setting && fields[key][0] === group ? [setting] : []
      })
      if (!rows.length) return null
      return <section key={group} className="space-y-2.5">
        <h2 className="text-sm font-semibold">{group}</h2>
        <Card className="divide-y gap-0 py-0">
          {rows.map((setting) => {
            const { key, effective, override } = setting
            const [, label] = fields[key]
            return <div key={key} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 px-4 py-2.5 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]">
              <div>
                <div className="flex flex-wrap items-center gap-2 text-[13px] font-medium">{label}
                  {override !== null && <Badge variant="outline" className="border-status-info/25 bg-status-info/10 text-status-info">Overridden</Badge>}
                </div>
                <code className="text-xs text-muted-foreground wrap-anywhere">{key}</code>
              </div>
              <div className={`${numeric} row-start-2 text-[13px] wrap-anywhere sm:row-start-auto sm:text-right`}>
                {display(key, effective)}
                {override !== null && <div className="text-xs text-muted-foreground">Default: {display(key, setting.default)}</div>}
              </div>
              <div className="col-start-2 row-start-1 row-span-2 flex items-center gap-1 sm:col-start-auto sm:row-start-auto sm:row-span-1">
                <Button size="sm" variant="outline" aria-label={`Edit ${label}`} disabled={query.loading}
                  onClick={() => setAction({ setting, reset: false })}><Pencil /><span className="hidden sm:inline">Edit</span></Button>
                {override !== null && <DropdownMenu>
                  <DropdownMenuTrigger asChild><Button size="icon-sm" variant="ghost" aria-label={`Actions for ${label}`} disabled={query.loading}><MoreHorizontal /></Button></DropdownMenuTrigger>
                  <DropdownMenuContent align="end"><DropdownMenuItem variant="destructive" onSelect={() => setAction({ setting, reset: true })}><RotateCcw />Reset</DropdownMenuItem></DropdownMenuContent>
                </DropdownMenu>}
              </div>
            </div>
          })}
        </Card>
      </section>
    })}
    {action && <SettingDialog {...action} onClose={() => setAction(undefined)} refresh={refresh} />}
  </QueryState>
}
