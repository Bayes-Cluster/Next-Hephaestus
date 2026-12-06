import { useState, type FormEvent } from "react"
import { Copy, Plus, Trash2 } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Checkbox } from "@/components/ui/checkbox"
import { Badge } from "@/components/ui/badge"
import { ConfirmDialog, ErrorAlert, TextField, numeric } from "@/components/dashboard"
import { DataTable, dataTableColumns } from "@/components/data-table"
import { formatDate } from "@/lib/format"
import { messageOf, mutate, resource, useQuery } from "@/lib/api"
import { copyText } from "@/lib/clipboard"

type Token = { id: string; name: string; scope: string[]; expires_at: string }
const path = "/api/v1/tokens"
const scopes = ["read:rest", "rest", "mcp"]
const column = dataTableColumns<Token>()
const columns = column.columns([
  column.accessor("name", { header: "Name", cell: ({ getValue }) => <span className="font-medium wrap-anywhere">{getValue()}</span>, meta: { className: "min-w-24 whitespace-normal" } }),
  column.accessor("scope", { header: "Scopes", cell: ({ getValue }) => <div className="flex flex-wrap gap-1">{getValue().map((scope) => <Badge key={scope} variant="secondary">{scope}</Badge>)}</div> }),
  column.accessor("expires_at", { header: "Expires", cell: ({ getValue }) => <span className={numeric}>{formatDate(getValue())}</span> }),
])

export function PersonalSettings({ onClose }: { onClose: () => void }) {
  const tokens = useQuery<Token[]>(path)
  const [scope, setScope] = useState<string[]>(["read:rest"])
  const [secret, setSecret] = useState("")
  const [copied, setCopied] = useState(false)
  const [pending, setPending] = useState(false)
  const [revoke, setRevoke] = useState<Token>()
  const [error, setError] = useState("")

  async function update(action: () => Promise<void>) {
    setPending(true)
    setError("")
    try {
      await action()
      await tokens.refetch()
    } catch (err) {
      setError(messageOf(err))
    } finally {
      setPending(false)
    }
  }

  function create(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    const data = new FormData(form)
    void update(async () => {
      const response = await mutate(path, "POST", {
        name: String(data.get("name")).trim(),
        scope,
        expires_in: Number(data.get("minutes")) * 60,
      })
      const created: { token: string } = await response.json()
      setSecret(created.token)
      setCopied(false)
      form.reset()
    })
  }

  // While the one-time secret is on screen, closing it accidentally (an outside click or Esc)
  // must not discard it: only the Done button does.
  const keepSecret = (open: boolean) => { if (!open && !secret) onClose() }
  return <Dialog open onOpenChange={keepSecret}>
    <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-xl"
      onInteractOutside={(event) => { if (secret) event.preventDefault() }}
      onEscapeKeyDown={(event) => { if (secret) event.preventDefault() }}>
      <DialogHeader>
        <DialogTitle>Personal settings</DialogTitle>
        <DialogDescription>API tokens</DialogDescription>
      </DialogHeader>
      {secret ? <section aria-label="New token" className="space-y-2">
        <p>Copy your token now. It will only be shown once.</p>
        <code className="block wrap-anywhere rounded-md bg-muted p-2">{secret}</code>
        <div className="flex gap-2">
          <Button variant="outline" onClick={async (event) => {
            setError("")
            try {
              await copyText(secret, event.currentTarget.closest<HTMLElement>('[role="dialog"]') ?? document.body)
              setCopied(true)
            } catch {
              setError("Could not copy the token.")
            }
          }}><Copy />{copied ? "Copied" : "Copy token"}</Button>
          <Button onClick={() => { setSecret(""); setError("") }}>Done</Button>
        </div>
      </section> : <form className="space-y-3" onSubmit={create}>
        <fieldset className="space-y-3" disabled={pending || Boolean(revoke)}>
          <TextField label="Name" name="name" required maxLength={80} />
          <TextField label="Lifetime (minutes)" name="minutes" type="number" required min={1} max={525600} defaultValue={1440} />
          <fieldset className="flex flex-wrap gap-3">
            <legend>Scopes</legend>
            {scopes.map((value) => <label key={value} className="flex items-center gap-1">
              <Checkbox disabled={pending || Boolean(revoke)} checked={scope.includes(value)} onCheckedChange={(checked) => {
                setScope((current) => checked ? [...current, value] : current.filter((item) => item !== value))
              }} />{value}
            </label>)}
          </fieldset>
          <Button type="submit" disabled={!scope.length}><Plus />Create token</Button>
        </fieldset>
      </form>}
      {error && <ErrorAlert>{error}</ErrorAlert>}
      {tokens.error && <ErrorAlert onRetry={tokens.refetch}>{tokens.error}</ErrorAlert>}
      {tokens.loading && !tokens.data && <p role="status">Loading tokens…</p>}
      {tokens.data && <DataTable columns={columns} data={tokens.data} rowId={(token) => token.id} empty="No active tokens"
        actions={{ render: (token) => <Button variant="ghost" size="icon-sm" className="text-destructive" disabled={pending || Boolean(secret)}
          title="Revoke token" aria-label={`Revoke ${token.name}`} onClick={() => { setRevoke(token); setError("") }}><Trash2 /></Button> }} />}
      {revoke && <ConfirmDialog title={`Revoke ${revoke.name}?`} description="Requests using this token will lose access."
        submit="Revoke token" onClose={() => setRevoke(undefined)} onConfirm={async () => {
          await mutate(resource("tokens", revoke.id), "DELETE")
          await tokens.refetch()
        }} />}
    </DialogContent>
  </Dialog>
}
