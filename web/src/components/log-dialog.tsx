import { useEffect, useRef, useState } from "react"
import { ErrorAlert, Field } from "@/components/dashboard"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Switch } from "@/components/ui/switch"
import { messageOf, request } from "@/lib/api"

const maxLogLength = 500_000

export function LogDialog({ name, path, live, onClose }: { name: string; path: string; live?: boolean; onClose: () => void }) {
  const [follow, setFollow] = useState(false)
  const [lines, setLines] = useState("")
  const [error, setError] = useState("")
  const [state, setState] = useState("Loading…")
  const output = useRef<HTMLPreElement>(null)

  useEffect(() => {
    const url = new URL(path, location.origin)
    url.searchParams.set("tail_lines", "200")
    setLines("")
    setError("")
    if (follow) {
      url.searchParams.set("follow", "true")
      const events = new EventSource(url, { withCredentials: true })
      setState("Connecting…")
      events.onopen = () => setState("Live")
      const append = (event: MessageEvent) => {
        try {
          const { pod, line } = JSON.parse(event.data) as { pod?: string; line?: string }
          if (typeof line !== "string") return
          setLines((previous) => (previous + (pod ? `[${pod}] ` : "") + line + "\n").slice(-maxLogLength))
        } catch {
          setError("Invalid log event.")
        }
      }
      events.onmessage = append
      events.onerror = (event) => {
        if (event instanceof MessageEvent) {
          append(event)
          return
        }
        setState(events.readyState === EventSource.CLOSED ? "Stream unavailable" : "Stream ended")
        events.close()
      }
      return () => events.close()
    }
    const controller = new AbortController()
    setState("Loading…")
    request(url.pathname + url.search, { signal: controller.signal }).then((response) => response.text()).then(
      (text) => {
        if (controller.signal.aborted) return
        setLines(text.slice(-maxLogLength))
        setState(text ? "" : "No log output")
      },
      (err: unknown) => {
        if (controller.signal.aborted) return
        setError(messageOf(err))
        setState("")
      },
    )
    return () => controller.abort()
  }, [path, follow])

  useEffect(() => {
    if (follow && output.current) output.current.scrollTop = output.current.scrollHeight
  }, [follow, lines])

  return <Dialog open onOpenChange={(open) => { if (!open) onClose() }}>
    <DialogContent className="sm:max-w-4xl">
      <DialogHeader><DialogTitle className="break-all">Logs · {name}</DialogTitle><DialogDescription>Last 200 lines</DialogDescription></DialogHeader>
      {live && <Field label="Follow live">{(id) => <Switch id={id} checked={follow} onCheckedChange={setFollow} />}</Field>}
      {error && <ErrorAlert>{error}</ErrorAlert>}
      {state && <p role="status" className="text-xs text-muted-foreground">{state}</p>}
      <pre ref={output} tabIndex={0} aria-label="Log output" className="h-[min(50dvh,28rem)] overflow-auto whitespace-pre-wrap break-all rounded-md bg-zinc-950 p-3 text-xs text-zinc-100">{lines}</pre>
    </DialogContent>
  </Dialog>
}
