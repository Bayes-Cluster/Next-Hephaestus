import { ChevronRight, FileText, Folder, FolderOpen } from "lucide-react"
import { useState } from "react"
import { ErrorAlert, QueryState } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { useQuery, withGroup } from "@/lib/api"
import { formatBytes } from "@/lib/format"

type Entry = { name: string; directory: boolean; size: number }
type BrowseResult = { entries: Entry[]; next?: number; text: string }

export function FileBrowser({ endpoint, group, label, title }: {
  endpoint: string; group?: string; label: string; title: string
}) {
  const [open, setOpen] = useState(false)
  return <Dialog open={open} onOpenChange={setOpen}>
    <DialogTrigger asChild><Button size="sm" variant="outline"><FolderOpen />{label}</Button></DialogTrigger>
    <DialogContent aria-describedby={undefined} className="max-h-[85dvh] min-w-0 overflow-auto sm:max-w-4xl">
      <DialogTitle className="wrap-anywhere pr-6">{title}</DialogTitle>
      {open && <Files key={withGroup(endpoint, group)} endpoint={endpoint} group={group} />}
    </DialogContent>
  </Dialog>
}

function Files({ endpoint, group }: { endpoint: string; group?: string }) {
  const [directory, setDirectory] = useState("")
  const [pages, setPages] = useState([0])
  const [selected, setSelected] = useState<Entry>()
  const offset = pages[pages.length - 1]
  const query = new URLSearchParams()
  if (directory) query.set("path", directory)
  if (offset) query.set("offset", String(offset))
  const listing = useQuery<BrowseResult>(withGroup(query.size ? `${endpoint}?${query}` : endpoint, group))
  const join = (name: string) => directory ? `${directory}/${name}` : name
  const next = listing.data?.next
  const segments = directory ? directory.split("/") : []

  function navigate(path: string) {
    setDirectory(path)
    setPages([0])
    setSelected(undefined)
  }

  return <div className="grid min-w-0 gap-3">
    <nav aria-label="File path" className="flex flex-wrap items-center gap-1 font-mono text-xs">
      <Button size="xs" variant="ghost" aria-current={!directory ? "location" : undefined}
        onClick={() => navigate("")}>Root</Button>
      {segments.map((segment, index) => {
        const path = segments.slice(0, index + 1).join("/")
        return <div key={path} className="flex min-w-0 items-center">
          <ChevronRight aria-hidden="true" className="size-3 shrink-0 text-muted-foreground" />
          <Button size="xs" variant="ghost" aria-current={path === directory ? "location" : undefined}
            className="h-auto min-w-0 whitespace-normal wrap-anywhere" onClick={() => navigate(path)}>{segment}</Button>
        </div>
      })}
    </nav>
    <QueryState query={listing} loadingText="Loading files…">
      {listing.data && (listing.data.entries.length === 0
        ? <p className="text-sm text-muted-foreground">No files</p>
        : <ul className="divide-y rounded-md border">
          {listing.data.entries.map((entry) => <li key={entry.name} data-selected={selected?.name === entry.name}
            className="flex min-w-0 items-center gap-2 pr-3 data-[selected=true]:bg-accent">
            <Button variant="ghost" className="h-auto min-w-0 flex-1 justify-start whitespace-normal text-left"
              aria-pressed={entry.directory ? undefined : selected?.name === entry.name}
              onClick={() => entry.directory ? navigate(join(entry.name)) : setSelected(entry)}>
              {entry.directory ? <Folder /> : <FileText />}
              <span className="min-w-0 wrap-anywhere">{entry.name}</span>
            </Button>
            {!entry.directory && <span className="shrink-0 font-mono text-xs text-muted-foreground tabular-nums">{formatBytes(entry.size)}</span>}
          </li>)}
        </ul>)}
    </QueryState>
    {(pages.length > 1 || next) ? <div className="flex justify-end gap-2">
      <Button size="sm" variant="outline" disabled={pages.length === 1}
        onClick={() => { setPages(pages.slice(0, -1)); setSelected(undefined) }}>Previous page</Button>
      <Button size="sm" variant="outline" disabled={!next}
        onClick={() => { if (next) setPages([...pages, next]); setSelected(undefined) }}>Next page</Button>
    </div> : null}
    {selected && (selected.size > 32 * 1024
      ? <ErrorAlert>File exceeds the {formatBytes(32 * 1024)} preview limit.</ErrorAlert>
      : <Preview endpoint={endpoint} group={group} path={join(selected.name)} />)}
  </div>
}

function Preview({ endpoint, group, path }: { endpoint: string; group?: string; path: string }) {
  const query = useQuery<BrowseResult>(withGroup(`${endpoint}?${new URLSearchParams({ path, preview: "true" })}`, group))
  return <QueryState query={query} loadingText="Loading preview…">
    {query.data && (query.data.text
      ? <pre className="max-h-72 overflow-auto rounded-md border bg-muted/50 p-3 font-mono text-xs leading-5 whitespace-pre-wrap wrap-anywhere">{query.data.text}</pre>
      : <p className="text-sm text-muted-foreground">Empty file</p>)}
  </QueryState>
}
