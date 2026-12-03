import { useRef, useState } from "react"
import { Plus, Trash2, X } from "lucide-react"
import { FormDialog, GridTable, QueryState, TextField, formText } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { TableCell, TableRow } from "@/components/ui/table"
import { ApiError, get, mutate, resource, useQuery } from "@/lib/api"

type SecretMetadata = { name: string; keys: string[] }
type SecretDialog = { action: "set" } | { action: "delete"; name: string }

async function readSecrets(path: string, signal: AbortSignal): Promise<SecretMetadata[]> {
  try {
    const secrets = await get<SecretMetadata[]>(path, signal)
    return secrets.map(({ name, keys }) => ({ name, keys }))
  } catch (error) {
    if (error instanceof ApiError) throw new ApiError(error.status, "Could not load secrets.")
    throw new Error("Could not load secrets.")
  }
}

export function Secrets() {
  const query = useQuery("/api/v1/secrets", readSecrets)
  const [dialog, setDialog] = useState<SecretDialog>()
  const setButton = useRef<HTMLButtonElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)

  function openDialog(next: SecretDialog, button: HTMLButtonElement) {
    trigger.current = button
    setDialog(next)
  }

  const dialogControls = {
    onClose: () => setDialog(undefined),
    onCloseAutoFocus: (event: Event) => {
      event.preventDefault()
      const button = trigger.current
      if (button?.isConnected && !button.disabled) button.focus()
      else setButton.current?.focus()
    },
  }

  return <div className="space-y-2">
    <div className="flex items-center justify-end gap-3">
      <span role="status" className="text-sm text-muted-foreground">{query.data && query.loading && "Refreshing…"}</span>
      <Button ref={setButton} size="sm" disabled={query.loading && !query.data}
        onClick={(event) => openDialog({ action: "set" }, event.currentTarget)}><Plus />Set secret</Button>
    </div>
    <QueryState query={query}>
      <GridTable columns={["Name", "Keys", "Actions"]} empty="No secrets">
        {query.data?.length ? query.data.map(({ name, keys }) => <TableRow key={name}>
          <TableCell className="font-medium">{name}</TableCell>
          <TableCell className="whitespace-normal">
            {keys.length ? <ul aria-label={`Keys for ${name}`} className="flex flex-wrap gap-x-3 gap-y-1 font-mono text-xs">
              {keys.map((key) => <li key={key} className="[overflow-wrap:anywhere]">{key}</li>)}
            </ul> : <span className="text-muted-foreground">—</span>}
          </TableCell>
          <TableCell className="text-right">
            <Button size="sm" variant="outline" aria-label={`Delete ${name}`} disabled={query.loading}
              onClick={(event) => openDialog({ action: "delete", name }, event.currentTarget)}>Delete</Button>
          </TableCell>
        </TableRow>) : null}
      </GridTable>
    </QueryState>
    {dialog?.action === "set" && <SetSecretDialog {...dialogControls} onSaved={() => void query.refetch()} />}
    {dialog?.action === "delete" && <FormDialog title={`Delete ${dialog.name}?`} submit="Delete secret" destructive {...dialogControls}
      onSubmit={async () => {
        try {
          await mutate(resource("secrets", dialog.name), "DELETE")
        } catch {
          throw new Error("Could not delete secret.")
        }
        trigger.current = null
        void query.refetch()
      }} />}
  </div>
}

function SetSecretDialog({ onSaved, ...dialogControls }: {
  onSaved: () => void
  onClose: () => void
  onCloseAutoFocus: (event: Event) => void
}) {
  const [rows, setRows] = useState([{ id: 0, value: "" }])
  const nextRow = useRef(1)

  function setValue(id: number, value: string) {
    setRows((current) => current.map((row) => row.id === id ? { id, value } : row))
  }

  return <FormDialog title="Set secret" submit="Set secret" description="Setting an existing secret replaces all its keys and values."
    {...dialogControls} onSubmit={async (form) => {
      const name = formText(form, "name")
      const entries = rows.map(({ id, value }) => [formText(form, `key-${id}`), value] as const)
      if (!name || entries.some(([key]) => !key)) throw new Error("A name and key names are required.")
      const values = Object.fromEntries(entries)
      if (Object.keys(values).length !== entries.length) throw new Error("Secret keys must be unique.")
      try {
        await mutate(resource("secrets", name), "PUT", values)
      } catch {
        throw new Error("Could not set secret.")
      }
      onSaved()
    }}>
    <TextField name="name" label="Name" required maxLength={63} autoComplete="off" />
    {rows.map(({ id, value }, index) => {
      const valueName = `value-${id}`
      const multiline = /[\r\n]/.test(value)
      return <div key={id} className="flex items-end gap-2">
        <div className="grid min-w-0 flex-1 grid-cols-2 gap-2">
          <TextField name={`key-${id}`} label={`Key ${index + 1}`} required autoComplete="off" />
          <div className="relative min-w-0">
            <TextField name={valueName} label={`Value ${index + 1}`} type="password" autoComplete="new-password"
              value={multiline ? "********" : value} readOnly={multiline} className={multiline ? "pr-9" : undefined}
              onChange={(event) => setValue(id, event.currentTarget.value)}
              onPaste={(event) => {
                const pasted = event.clipboardData.getData("text/plain")
                if (multiline || !/[\r\n]/.test(pasted)) return
                event.preventDefault()
                // Password inputs strip line breaks. Keep the exact clipboard text in the draft.
                const input = event.currentTarget
                setValue(id, input.value.slice(0, input.selectionStart ?? 0) + pasted + input.value.slice(input.selectionEnd ?? input.value.length))
              }} />
            {multiline && <Button type="button" size="icon-sm" variant="ghost" className="absolute right-1 bottom-1"
              aria-label={`Clear value ${index + 1}`} title={`Clear value ${index + 1}`} onClick={(event) => {
                const field = event.currentTarget.form?.elements.namedItem(valueName)
                if (field instanceof HTMLInputElement) field.focus()
                setValue(id, "")
              }}><X /></Button>}
          </div>
        </div>
        {rows.length > 1 && <Button type="button" size="icon" variant="outline" aria-label={`Remove key ${index + 1}`}
          title={`Remove key ${index + 1}`} onClick={() => setRows(rows.filter((row) => row.id !== id))}><Trash2 /></Button>}
      </div>
    })}
    <Button type="button" size="sm" variant="outline" className="justify-self-start"
      onClick={() => setRows([...rows, { id: nextRow.current++, value: "" }])}><Plus />Add key</Button>
  </FormDialog>
}
