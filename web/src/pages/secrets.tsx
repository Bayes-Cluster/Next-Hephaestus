import { useRef, useState } from "react"
import { Plus, Trash2, X } from "lucide-react"
import { FormDialog, TextField, formText } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { ApiError, get, mutate, resource } from "@/lib/api"

export type SecretMetadata = { name: string; keys: string[] }

export async function readSecrets(path: string, signal: AbortSignal): Promise<SecretMetadata[]> {
  try {
    const secrets = await get<SecretMetadata[]>(path, signal)
    return secrets.map(({ name, keys }) => ({ name, keys }))
  } catch (error) {
    if (error instanceof ApiError) throw new ApiError(error.status, "Could not load secrets.")
    throw new Error("Could not load secrets.")
  }
}

export function SetSecretDialog({ onSaved, ...dialogControls }: {
  onSaved: () => void
  onClose: () => void
  onCloseAutoFocus: (event: Event) => void
}) {
  const [rows, setRows] = useState([{ id: 0, value: "" }])
  const nextRow = useRef(1)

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
    <SecretKeyFields rows={rows} setRows={setRows} nextRow={nextRow} />
  </FormDialog>
}

// SecretKeyFields is the shared key-row editor of the set and patch dialogs.
function SecretKeyFields({ rows, setRows, nextRow }: {
  rows: { id: number; value: string }[]
  setRows: (rows: { id: number; value: string }[]) => void
  nextRow: { current: number }
}) {
  function setValue(id: number, value: string) {
    setRows(rows.map((row) => row.id === id ? { id, value } : row))
  }
  return <>
    {rows.map(({ id, value }, index) => {
      const valueName = `value-${id}`
      const multiline = /[\r\n]/.test(value)
      return <div key={id} className="flex items-end gap-2">
        <div className="grid min-w-0 flex-1 grid-cols-2 gap-2">
          {/* The key is demanded only while its row carries a value, so a patch that only
              removes keys submits without naming one. */}
          <TextField name={`key-${id}`} label={`Key ${index + 1}`} required={value !== ""} autoComplete="off" />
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
  </>
}

// PatchSecretDialog changes single keys of an existing secret: the keys it names are set, the
// keys listed for removal are dropped, and every other key stays as it is.
export function PatchSecretDialog({ name, keys, onSaved, ...dialogControls }: {
  name: string
  keys: string[]
  onSaved: () => void
  onClose: () => void
  onCloseAutoFocus: (event: Event) => void
}) {
  const [rows, setRows] = useState([{ id: 0, value: "" }])
  const nextRow = useRef(1)
  const [remove, setRemove] = useState<string[]>([])
  return <FormDialog title={`Patch ${name}`} submit="Patch secret"
    description="Sets the keys named here and removes the ticked ones; every other key stays."
    {...dialogControls} onSubmit={async (form) => {
      const entries = rows.map(({ id, value }) => [formText(form, `key-${id}`), value] as const)
      if (entries.some(([key, value]) => key && !value)) throw new Error("Every named key needs a value.")
      if (entries.some(([key, value]) => !key && value)) throw new Error("Every filled value needs a key.")
      const set = Object.fromEntries(entries.filter(([key, value]) => key && value))
      if (Object.keys(set).length + remove.length === 0) throw new Error("Set a key or tick one to remove.")
      try {
        await mutate(resource("secrets", name), "PATCH", { set, remove })
      } catch (error) {
        throw new Error(error instanceof ApiError && error.status === 404 ? "The secret no longer exists." : "Could not patch secret.")
      }
      onSaved()
    }}>
    <SecretKeyFields rows={rows} setRows={setRows} nextRow={nextRow} />
    {keys.length > 0 && <div role="group" aria-label="Remove existing keys" className="grid gap-1 rounded-md border p-3">
      {keys.map((key) => <label key={key} className="flex items-center gap-2 text-sm">
        <Checkbox checked={remove.includes(key)} onCheckedChange={(checked) =>
          setRemove(checked === true ? [...remove, key] : remove.filter((k) => k !== key))} />
        <span className="font-mono wrap-anywhere">{key}</span>
      </label>)}
    </div>}
  </FormDialog>
}
