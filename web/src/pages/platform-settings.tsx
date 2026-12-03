import { useState } from "react"
import { Pencil, RotateCcw } from "lucide-react"
import { Field, FormDialog, GridTable, QueryState, TextField } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { TableCell, TableRow } from "@/components/ui/table"
import { mutate, resource, useQuery } from "@/lib/api"

const fields = {
  "git.allowed_hosts": { kind: "hosts", label: "Hosts (one per line)" },
  "git.credential_hosts": { kind: "hosts", label: "Hosts (one per line)" },
  "server.max_shm_size": { kind: "quantity", label: "Shared memory limit (e.g. 1Gi)" },
  "server.max_scratch_size": { kind: "quantity", label: "Scratch storage limit (e.g. 10Gi)" },
  "server.max_patch_bytes": { kind: "integer", label: "Patch limit (bytes)" },
  "server.devpod_idle_timeout_minutes": { kind: "integer", label: "Idle timeout (minutes)" },
  "server.devpod_max_idle_timeout_minutes": { kind: "integer", label: "Maximum idle timeout (minutes)" },
  "server.devpod_max_runtime_minutes": { kind: "integer", label: "Maximum runtime (minutes)" },
  "server.devpod_max_runtime_limit_minutes": { kind: "integer", label: "Maximum runtime limit (minutes)" },
  "workload.finished_ttl_seconds": { kind: "integer", label: "Finished workload retention (seconds)" },
  "metrics.idle_cpu_threshold": { kind: "decimal", label: "Idle CPU threshold (millicores)" },
  "metrics.idle_gpu_threshold": { kind: "decimal", label: "Idle GPU threshold (percent)" },
} as const

type Value = string | string[] | number
type Setting = { key: keyof typeof fields; effective: Value; default: Value; override: Value | null }
type Action = { setting: Setting; reset: boolean }
const collection = "admin/settings"

function display(value: Value) {
  if (Array.isArray(value)) return value.length ? value.map((host, index) => <div key={`${index}:${host}`}>{host}</div>) : "No hosts"
  return value === "" ? "(empty)" : value
}

function SettingDialog({ action, onClose, refresh }: { action: Action; onClose: () => void; refresh: () => void }) {
  const { setting, reset } = action
  const { kind, label } = fields[setting.key]
  const numeric = kind === "integer" || kind === "decimal"
  return <FormDialog title={reset ? "Reset platform setting" : "Edit platform setting"} description={setting.key}
    submit={reset ? "Reset to YAML default" : "Save changes"} onClose={onClose} onSubmit={async (form) => {
      const path = resource(collection, setting.key)
      if (reset) {
        await mutate(path, "DELETE")
      } else {
        const input = String(form.get("value")).trim()
        const value = kind === "hosts" ? input.split(/\r?\n/).map((host) => host.trim()).filter(Boolean)
          : numeric ? Number(input) : input
        await mutate(path, "PATCH", { value })
      }
      refresh()
    }}>
    {reset ? <div className="break-all text-sm">YAML default <div className="font-mono">{display(setting.default)}</div></div>
      : kind === "hosts" ? <Field label={label}>{(id) => <textarea id={id} name="value" rows={5}
        className="w-full rounded-md border border-input bg-transparent p-2 font-mono text-sm"
        defaultValue={(setting.effective as string[]).join("\n")} />}</Field>
      : <TextField name="value" label={label} defaultValue={String(setting.effective)}
        type={numeric ? "number" : "text"} required={numeric} step={kind === "decimal" ? "any" : undefined} />}
  </FormDialog>
}

export function PlatformSettings({ refresh }: { refresh: () => void }) {
  const query = useQuery<Setting[]>("/api/v1/" + collection)
  const [action, setAction] = useState<Action>()
  const settings = query.data?.filter(({ key }) => Object.hasOwn(fields, key))
  return <QueryState query={query}>
    <GridTable columns={["Setting", "Effective value", "YAML default", "DB override", "Actions"]} empty="No platform settings">
      {settings?.length ? settings.map((setting) => <TableRow key={setting.key}>
        <TableCell className="font-mono text-xs">{setting.key}</TableCell>
        <TableCell className="max-w-56 whitespace-normal break-all font-mono text-xs">{display(setting.effective)}</TableCell>
        <TableCell className="max-w-56 whitespace-normal break-all font-mono text-xs">{display(setting.default)}</TableCell>
        <TableCell>{setting.override === null ? "No" : "Yes"}</TableCell>
        <TableCell className="space-x-1 text-right">
          <Button size="sm" variant="ghost" aria-label={`Edit ${setting.key}`} disabled={query.loading}
            onClick={() => setAction({ setting, reset: false })}><Pencil />Edit</Button>
          <Button size="sm" variant="ghost" aria-label={`Reset ${setting.key}`} disabled={query.loading || setting.override === null}
            onClick={() => setAction({ setting, reset: true })}><RotateCcw />Reset</Button>
        </TableCell>
      </TableRow>) : undefined}
    </GridTable>
    {action && <SettingDialog action={action} onClose={() => setAction(undefined)} refresh={refresh} />}
  </QueryState>
}
