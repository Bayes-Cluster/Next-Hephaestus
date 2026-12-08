import ansiRegex from "ansi-regex"
import { useEffect, useRef, useState } from "react"
import { Copy, FileText, Pause, Play, RefreshCw, WrapText } from "lucide-react"
import { copyWithToast, ErrorAlert, QueryState } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { messageOf, request, useQuery } from "@/lib/api"
import { formatBytes } from "@/lib/format"

const tailOptions = ["100", "500", "1000"]
const logLimitBytes = 256 * 1024
const ansi = ansiRegex()

const partialEscape = String.raw`\x1b[ -/]*`
const partialCsi = String.raw`(?:\x1b\[|\x9b)[0-?]*[ -/]*`
const partialOsc = String.raw`(?:\x1b\]|\x9d)[^\x07\x18\x1a\x1b\x80-\x9f]*\x1b?`
// Match complete sequences first, then allow an unfinished sequence at the byte limit.
const truncatedAnsi = new RegExp(`${ansi.source}|(?:${partialCsi}|${partialOsc}|${partialEscape})$`, "g")

type LogOutput = { text: string; truncated: boolean; snapshotTruncated: boolean }
// `missing` is shown instead of the tail when the endpoint answers 404.
type LogProps = { endpoint: string; missing?: string }
// The live pods a follow can narrow to; a job's pods are the usual case, and the API may
// report none.
type FollowProps = { pods?: { name: string; phase?: string }[] | null }

export function WorkloadLogs({ endpoint, defaultOpen = false, missing, pods }: LogProps & { defaultOpen?: boolean } & FollowProps) {
  const [showLogs, setShowLogs] = useState(defaultOpen)
  return <section className="space-y-2">
    <Button size="sm" variant="outline" aria-expanded={showLogs} onClick={() => setShowLogs((show) => !show)}>
      <FileText />{showLogs ? "Hide logs" : "Load logs"}
    </Button>
    {showLogs && <LogTail endpoint={endpoint} missing={missing} pods={pods} />}
  </section>
}

function LogTail({ endpoint, missing, pods }: LogProps & FollowProps) {
  const [tailLines, setTailLines] = useState(tailOptions[0])
  const [filter, setFilter] = useState("")
  const [wrap, setWrap] = useState(false)
  const [pod, setPod] = useState("")
  // Following appends to the tail until the server closes the stream; the abort tears it down.
  const [follow, setFollow] = useState(false)
  const [followed, setFollowed] = useState<string[]>([])
  const [followError, setFollowError] = useState("")
  const abort = useRef<AbortController | undefined>(undefined)
  // A failure stays tied to the output it concerns, so a new tail clears it.
  const [failed, setFailed] = useState<LogOutput>()
  const url = new URL(endpoint, window.location.origin)
  url.searchParams.set("tail_lines", tailLines)
  if (pod) url.searchParams.set("pod", pod)
  const query = useQuery(url.pathname + url.search, readLogTail)
  // A 404 means there is nothing to read, such as a job with neither a live Pod nor an archived log.
  const absent = missing !== undefined && query.status === 404
  const output = query.data
  // Following appends to the tail: the frames arrive after the initial read and stay visible
  // under it.
  const followedText = followed.join("\n")
  const text = [output?.text, followedText].filter(Boolean).join("\n")
  const visible = filter && text
    ? text.split("\n").filter((line) => line.toLowerCase().includes(filter.toLowerCase())).join("\n")
    : text

  useEffect(() => () => abort.current?.abort(), [])
  function toggleFollow() {
    if (follow) {
      abort.current?.abort()
      abort.current = undefined
      setFollow(false)
      return
    }
    setFollow(true)
    setFollowError("")
    const controller = new AbortController()
    abort.current = controller
    void followLogs(`${url.pathname}${url.search}&follow=true`, controller.signal,
      (line) => setFollowed((lines) => [...lines.slice(-2000), line]),
      (message) => {
        setFollowError(message)
        setFollow(false)
      },
      // The server closes the stream when the log ends: following is over.
      () => setFollow(false))
  }

  async function copyLogs(container: HTMLElement | undefined) {
    setFailed(undefined)
    if (text && !await copyWithToast(text, "Logs copied", container)) setFailed(output)
  }

  return <div className="min-w-0 overflow-hidden rounded-lg border">
    <div className="flex flex-wrap items-center justify-between gap-2 border-b bg-muted px-3 py-2">
      <div className="flex min-w-0 items-center gap-2">
        <span className="text-xs font-semibold">Logs</span>
        <Input aria-label="Filter logs" placeholder="Filter logs…" value={filter}
          onChange={(event) => setFilter(event.target.value)} className="h-8 w-40 bg-background" />
      </div>
      <div className="flex flex-wrap items-center gap-1.5">
      {/* Following appends the stream it started; a switch mid-stream would mix pods or
          tails into one output, so the selectors rest until the follow ends. */}
      {!!pods?.length && <Select value={pod || "all"} onValueChange={(value) => setPod(value === "all" ? "" : value)}>
        <SelectTrigger aria-label="Pod" size="sm" disabled={follow}><SelectValue placeholder="All pods" /></SelectTrigger>
        <SelectContent>
          <SelectItem value="all">All pods</SelectItem>
          {pods.map(({ name }) => <SelectItem key={name} value={name}>{name}</SelectItem>)}
        </SelectContent>
      </Select>}
      <Select value={tailLines} onValueChange={setTailLines}>
        <SelectTrigger aria-label="Tail lines" size="sm" disabled={follow}><SelectValue /></SelectTrigger>
        <SelectContent>
          {tailOptions.map((lines) => <SelectItem key={lines} value={lines}>{lines} lines</SelectItem>)}
        </SelectContent>
      </Select>
      <Button size="sm" variant={follow ? "secondary" : "outline"} aria-label={follow ? "Stop following logs" : "Follow logs"}
        aria-pressed={follow} onClick={toggleFollow}>
        {follow ? <Pause /> : <Play />}{follow ? "Following" : "Follow"}
      </Button>
      <Button size="sm" variant="outline" aria-label="Refresh logs" disabled={query.refreshing} onClick={() => void query.refetch()}>
        <RefreshCw className={query.refreshing ? "animate-spin" : undefined} />Refresh
      </Button>
      <Button size="sm" variant="outline" aria-label="Copy logs" disabled={query.refreshing || !text}
        onClick={(event) => void copyLogs(event.currentTarget.parentElement ?? undefined)}>
        <Copy />Copy
      </Button>
      <Button size="icon-sm" variant={wrap ? "secondary" : "outline"} aria-label="Wrap lines" aria-pressed={wrap}
        onClick={() => setWrap(!wrap)}><WrapText /></Button>
      </div>
    </div>
    {followError && <ErrorAlert>{followError}</ErrorAlert>}
    {failed && failed === output && <ErrorAlert>Clipboard access failed.</ErrorAlert>}
    <QueryState query={absent ? { ...query, error: undefined } : query}>
      {absent ? <p className="p-3 text-sm text-muted-foreground">{missing}</p> : <>
        {output?.snapshotTruncated && <p role="status" className="px-3 pt-2 text-sm text-muted-foreground">Archived log snapshot truncated at {formatBytes(logLimitBytes)} per container.</p>}
        {output?.truncated && <p role="status" className="px-3 pt-2 text-sm text-muted-foreground">Log output truncated at {formatBytes(logLimitBytes)}.</p>}
        <pre aria-label="Log tail" aria-busy={query.refreshing || follow} tabIndex={0}
          className={`max-h-80 overflow-auto bg-background p-3 text-xs leading-5 ${wrap ? "whitespace-pre-wrap wrap-anywhere" : ""}`}>
          {visible || (filter && text ? "No matching lines" : "No log output")}
        </pre>
      </>}
    </QueryState>
  </div>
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

// followLogs streams an SSE log endpoint over fetch — not EventSource, which would reconnect
// every few seconds after the server closes the stream when the log ends — appending each
// frame's line until the stream closes, and reporting an `event: error` frame.
async function followLogs(url: string, signal: AbortSignal, onLine: (line: string) => void, onError: (message: string) => void, onEnd: () => void) {
  try {
    const response = await request(url, { signal, cache: "no-store" })
    const reader = response.body?.getReader()
    if (!reader) return onError("Following is unavailable.")
    const decoder = new TextDecoder()
    let buffer = ""
    while (true) {
      const { done, value } = await reader.read()
      if (done) {
        onEnd()
        return
      }
      buffer += decoder.decode(value, { stream: true })
      let index
      while ((index = buffer.indexOf("\n\n")) >= 0) {
        const frame = buffer.slice(0, index)
        buffer = buffer.slice(index + 2)
        const failure = /^event: error$/m.test(frame)
        const data = /^data: (.*)$/m.exec(frame)?.[1]
        if (failure || data) {
          let event: { pod?: string; line?: string }
          try {
            event = JSON.parse(data ?? "{}")
          } catch {
            continue
          }
          if (failure) return onError(event.line ?? "The log stream failed.")
          if (event.line != null) onLine(event.line)
        }
      }
    }
  } catch (err) {
    if ((err as Error).name !== "AbortError") onError(messageOf(err))
  }
}
