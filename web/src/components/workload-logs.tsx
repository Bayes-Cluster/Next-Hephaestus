import ansiRegex from "ansi-regex"
import { useState } from "react"
import { Copy, FileText, RefreshCw } from "lucide-react"
import { ErrorAlert, QueryState } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { request, useQuery } from "@/lib/api"
import { copyText } from "@/lib/clipboard"

const tailOptions = ["100", "500", "1000"]
const logLimitKiB = 256
const logLimitBytes = logLimitKiB * 1024
const ansi = ansiRegex()

const partialEscape = String.raw`\x1b[ -/]*`
const partialCsi = String.raw`(?:\x1b\[|\x9b)[0-?]*[ -/]*`
const partialOsc = String.raw`(?:\x1b\]|\x9d)[^\x07\x18\x1a\x1b\x80-\x9f]*\x1b?`
// Match complete sequences first, then allow an unfinished sequence at the byte limit.
const truncatedAnsi = new RegExp(`${ansi.source}|(?:${partialCsi}|${partialOsc}|${partialEscape})$`, "g")

type LogOutput = { text: string; truncated: boolean; snapshotTruncated: boolean }
// `missing` is shown instead of the tail when the endpoint answers 404.
type LogProps = { endpoint: string; missing?: string }

export function WorkloadLogs({ endpoint, defaultOpen = false, missing }: LogProps & { defaultOpen?: boolean }) {
  const [showLogs, setShowLogs] = useState(defaultOpen)
  return <section className="space-y-2">
    <Button size="sm" variant="outline" aria-expanded={showLogs} onClick={() => setShowLogs((show) => !show)}>
      <FileText />{showLogs ? "Hide logs" : "Load logs"}
    </Button>
    {showLogs && <LogTail endpoint={endpoint} missing={missing} />}
  </section>
}

function LogTail({ endpoint, missing }: LogProps) {
  const [tailLines, setTailLines] = useState(tailOptions[0])
  const [copyResult, setCopyResult] = useState<{ output: LogOutput; copied: boolean }>()
  const url = new URL(endpoint, window.location.origin)
  url.searchParams.set("tail_lines", tailLines)
  const query = useQuery(url.pathname + url.search, readLogTail)
  // A 404 means there is nothing to read, such as a job with neither a live Pod nor an archived log.
  const absent = missing !== undefined && query.status === 404
  const output = query.data
  const copied = copyResult?.output === output ? copyResult?.copied : undefined

  async function copyLogs(container: HTMLElement | undefined) {
    if (!output?.text) return
    try {
      await copyText(output.text, container)
      setCopyResult({ output, copied: true })
    } catch {
      setCopyResult({ output, copied: false })
    }
  }

  return <>
    <div className="flex flex-wrap items-center gap-2">
      <Select value={tailLines} onValueChange={(lines) => { setTailLines(lines); setCopyResult(undefined) }}>
        <SelectTrigger aria-label="Tail lines" size="sm"><SelectValue /></SelectTrigger>
        <SelectContent>
          {tailOptions.map((lines) => <SelectItem key={lines} value={lines}>{lines} lines</SelectItem>)}
        </SelectContent>
      </Select>
      <Button size="sm" variant="outline" aria-label="Refresh logs" disabled={query.loading} onClick={() => {
        setCopyResult(undefined)
        void query.refetch()
      }}>
        <RefreshCw className={query.loading ? "animate-spin" : undefined} />Refresh
      </Button>
      <Button size="sm" variant="outline" aria-label="Copy logs" disabled={query.loading || !output?.text}
        onClick={(event) => void copyLogs(event.currentTarget.parentElement ?? undefined)}>
        <Copy />Copy
      </Button>
      {copied && <span role="status" className="text-sm text-muted-foreground">Logs copied</span>}
    </div>
    {copied === false && <ErrorAlert>Clipboard access failed.</ErrorAlert>}
    <QueryState query={absent ? { ...query, error: undefined } : query}>
      {absent ? <p className="text-sm text-muted-foreground">{missing}</p> : <>
        {output?.snapshotTruncated && <p role="status" className="text-sm text-muted-foreground">Archived log snapshot truncated at 256 KiB per container.</p>}
        {output?.truncated && <p role="status" className="text-sm text-muted-foreground">Log output truncated at {logLimitKiB} KiB.</p>}
        <pre aria-label="Log tail" aria-busy={query.loading} tabIndex={0} className="max-h-80 overflow-auto rounded-md border bg-muted p-3 text-xs">
          {output?.text || "No log output"}
        </pre>
      </>}
    </QueryState>
  </>
}

async function readLogTail(url: string, signal: AbortSignal): Promise<LogOutput> {
  const response = await request(url, { signal, cache: "no-store" })
  const snapshotTruncated = response.headers.get("X-Heph-Log-Snapshot-Truncated") === "true"
  const reader = response.body?.getReader()
  if (!reader) return { text: "", truncated: false, snapshotTruncated }

  const decoder = new TextDecoder()
  let text = ""
  let remaining = logLimitBytes
  try {
    while (true) {
      const { done, value } = await reader.read()
      if (done) return { text: (text + decoder.decode()).replace(ansi, ""), truncated: false, snapshotTruncated }
      if (value.byteLength > remaining) {
        // Keep decoder carry unflushed when the limit splits a UTF-8 character.
        text += decoder.decode(value.subarray(0, remaining), { stream: true })
        void reader.cancel().catch(() => {})
        return { text: text.replace(truncatedAnsi, ""), truncated: true, snapshotTruncated }
      }
      text += decoder.decode(value, { stream: true })
      remaining -= value.byteLength
    }
  } finally {
    reader.releaseLock()
  }
}
