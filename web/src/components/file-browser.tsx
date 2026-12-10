import { ChevronRight, Copy, Download, FileText, Folder, FolderOpen } from "lucide-react"
import { useRef, useState } from "react"
import { toast } from "sonner"
import { copyWithToast, ErrorAlert, QueryState } from "@/components/dashboard"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { useQuery, withGroup } from "@/lib/api"
import { formatBytes } from "@/lib/format"

type Entry = { name: string; directory: boolean; size: number }
type BrowseResult = { entries: Entry[]; next?: number; text: string }
const previewLimit = 32 * 1024

export function FileBrowser({ endpoint, group, label, title }: {
  endpoint: string; group?: string; label: string; title: string
}) {
  const [open, setOpen] = useState(false)
  return <Dialog open={open} onOpenChange={setOpen}>
    <DialogTrigger asChild><Button size="sm" variant="outline"><FolderOpen />{label}</Button></DialogTrigger>
    <DialogContent aria-describedby={undefined} className="flex h-[85dvh] min-w-0 flex-col gap-0 overflow-hidden p-0 sm:max-w-4xl">
      <DialogTitle className="max-h-[20%] shrink-0 overflow-auto px-4 py-4 pr-12 wrap-anywhere">{title}</DialogTitle>
      {open && <Files key={withGroup(endpoint, group)} endpoint={endpoint} group={group} />}
    </DialogContent>
  </Dialog>
}

function Files({ endpoint, group }: { endpoint: string; group?: string }) {
  const [directory, setDirectory] = useState("")
  const [pages, setPages] = useState([0])
  const [selected, setSelected] = useState<Entry>()
  const fileList = useRef<HTMLDivElement>(null)
  const offset = pages[pages.length - 1]
  const query = new URLSearchParams()
  if (directory) query.set("path", directory)
  if (offset) query.set("offset", String(offset))
  const listing = useQuery<BrowseResult>(withGroup(query.size ? `${endpoint}?${query}` : endpoint, group))
  const join = (name: string) => directory ? `${directory}/${name}` : name
  const next = listing.data?.next
  const segments = directory ? directory.split("/") : []

  function changePage(nextPages: number[]) {
    if (fileList.current) {
      fileList.current.focus({ preventScroll: true })
      fileList.current.scrollTop = 0
    }
    setPages(nextPages)
    setSelected(undefined)
  }

  function navigate(path: string) {
    changePage([0])
    setDirectory(path)
  }

  return <>
    <nav aria-label="File path" className="max-h-[20%] shrink-0 overflow-auto border-y px-3 py-1.5 font-mono text-xs">
      <div className="flex min-w-0 flex-wrap items-center gap-1">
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
      </div>
    </nav>
    <div className="flex min-h-0 min-w-0 flex-1 flex-col sm:flex-row">
      <section aria-label="Files" className="flex h-2/5 min-h-0 min-w-0 shrink-0 flex-col border-b sm:h-full sm:w-64 sm:border-r sm:border-b-0">
        <div ref={fileList} role="region" aria-label="File list" tabIndex={0}
          className="min-h-0 flex-1 overflow-auto p-2 focus-visible:outline-ring focus-visible:-outline-offset-2">
          <QueryState query={listing} loadingText="Loading files…">
            {listing.data && (listing.data.entries.length === 0
              ? <p className="text-sm text-muted-foreground">No files</p>
              : <ul className="divide-y rounded-md border">
                {listing.data.entries.map((entry) => <li key={entry.name} data-selected={selected?.name === entry.name}
                  className="flex min-w-0 items-center gap-2 pr-3 data-[selected=true]:bg-sunken">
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
        </div>
        {(pages.length > 1 || next) ? <div className="flex shrink-0 justify-between gap-1 border-t p-2">
          <Button size="xs" variant="outline" disabled={pages.length === 1}
            onClick={() => changePage(pages.slice(0, -1))}>Previous page</Button>
          <Button size="xs" variant="outline" disabled={!next}
            onClick={() => { if (next) changePage([...pages, next]) }}>Next page</Button>
        </div> : null}
      </section>
      <section aria-label="File preview" className="flex min-h-0 min-w-0 flex-1 flex-col">
        {selected
          ? <Preview key={join(selected.name)} endpoint={endpoint} group={group} path={join(selected.name)} file={selected} />
          : <p className="m-auto p-4 text-sm text-muted-foreground">No file selected</p>}
      </section>
    </div>
  </>
}

function Preview({ endpoint, group, path, file }: { endpoint: string; group?: string; path: string; file: Entry }) {
  const tooLarge = file.size > previewLimit
  const query = useQuery<BrowseResult>(
    withGroup(`${endpoint}?${new URLSearchParams({ path, preview: "true" })}`, group),
    undefined, { enabled: !tooLarge },
  )
  const text = tooLarge || query.error ? undefined : query.data?.text

  return <>
    <div className="flex max-h-[50%] shrink-0 items-start gap-3 overflow-auto border-b px-3 py-2">
      <div className="min-w-0 flex-1">
        <h3 className="text-sm font-medium wrap-anywhere">{file.name}</h3>
        <p className="font-mono text-xs text-muted-foreground tabular-nums">{formatBytes(file.size)}</p>
      </div>
      <div className="flex shrink-0 gap-2">
        <Button size="sm" variant="outline" asChild>
          <a href={withGroup(`${endpoint}?${new URLSearchParams({ path, download: "true" })}`, group)} download>
            <Download />Download
          </a>
        </Button>
        <Button size="sm" variant="outline" disabled={!text} onClick={async (event) => {
          if (!text) return
          const container = event.currentTarget.closest<HTMLElement>('[role="dialog"]') ?? undefined
          if (!await copyWithToast(text, "Copied", container)) toast.error("Unable to copy")
        }}><Copy />Copy</Button>
      </div>
    </div>
    <div role="region" aria-label="Preview content" tabIndex={0}
      className="min-h-0 flex-1 overflow-auto p-3 focus-visible:outline-ring focus-visible:-outline-offset-2">
      {tooLarge
        ? <ErrorAlert>File exceeds the {formatBytes(previewLimit)} preview limit.</ErrorAlert>
        : <QueryState query={query} loadingText="Loading preview…">
          {text ? <pre className="min-h-full rounded-md bg-muted/50 p-3 font-mono text-xs leading-5 whitespace-pre-wrap wrap-anywhere">{text}</pre>
            : query.data && !query.error && <p className="text-sm text-muted-foreground">Empty file</p>}
        </QueryState>}
    </div>
  </>
}
