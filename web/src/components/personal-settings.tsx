import { useState, type FormEvent } from "react"
import { Copy, Plus, Trash2 } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { messageOf, mutate, resource, useQuery } from "@/lib/api"
import { copyText } from "@/lib/clipboard"

type Token = { id: string; name: string; scope: string[]; expires_at: string }
const path = "/api/v1/tokens"
const scopes = ["read:rest", "rest", "mcp"]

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

  return <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
    <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-xl">
      <DialogTitle>Personal settings</DialogTitle>
      <DialogDescription>API tokens</DialogDescription>
      {secret ? <section aria-label="New token" className="space-y-2">
        <p>Copy your token now. It will only be shown once.</p>
        <code className="block break-all rounded-md bg-muted p-2">{secret}</code>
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
          <label className="block space-y-1">Name<Input name="name" required maxLength={80} /></label>
          <label className="block space-y-1">Lifetime (minutes)<Input name="minutes" type="number" required min={1} max={525600} defaultValue={1440} /></label>
          <fieldset className="flex flex-wrap gap-3">
            <legend>Scopes</legend>
            {scopes.map((value) => <label key={value} className="flex items-center gap-1">
              <input type="checkbox" checked={scope.includes(value)} onChange={(event) => {
                setScope(event.target.checked ? [...scope, value] : scope.filter((item) => item !== value))
              }} />{value}
            </label>)}
          </fieldset>
          <Button type="submit" disabled={!scope.length}><Plus />Create token</Button>
        </fieldset>
      </form>}
      {(error || tokens.error) && <p role="alert" className="text-sm text-destructive">{error || tokens.error}</p>}
      {tokens.loading && !tokens.data && <p role="status">Loading tokens…</p>}
      {!tokens.loading && tokens.data?.length === 0 && <p className="text-sm text-muted-foreground">No active tokens</p>}
      <ul className="divide-y">
        {tokens.data?.map((token) => <li key={token.id} className="flex items-center justify-between gap-3 py-2">
          <div className="min-w-0">
            <p className="break-words font-medium">{token.name}</p>
            <p className="text-sm text-muted-foreground">{token.scope.join(", ")} · Expires {new Date(token.expires_at).toLocaleString()}</p>
          </div>
          <Button variant="outline" size="icon" disabled={pending || Boolean(revoke) || Boolean(secret)}
            title="Revoke token" aria-label={`Revoke ${token.name}`} onClick={() => { setRevoke(token); setError("") }}><Trash2 /></Button>
        </li>)}
      </ul>
      {revoke && <div className="space-y-2">
        <p className="break-words">Revoke {revoke.name}?</p>
        <div className="flex gap-2">
          <Button variant="outline" disabled={pending} onClick={() => { setRevoke(undefined); setError("") }}>Cancel</Button>
          <Button variant="destructive" disabled={pending} onClick={() => void update(async () => {
            await mutate(resource("tokens", revoke.id), "DELETE")
            setRevoke(undefined)
          })}>Revoke token</Button>
        </div>
      </div>}
    </DialogContent>
  </Dialog>
}
