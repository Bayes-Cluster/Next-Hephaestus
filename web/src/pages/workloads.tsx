import { useRef } from "react"
import { Link, Navigate, useLocation, useNavigate, useParams } from "react-router"
import { GridTable, QueryState, Status } from "@/components/dashboard"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { TableCell, TableRow } from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { resource, useQuery } from "@/lib/api"
import { DevPodDetail, JobDetail, WorkflowDetail } from "./workload-details"

const collections = [
  { kind: "devpods", label: "DevPods", Detail: DevPodDetail },
  { kind: "jobs", label: "Jobs", Detail: JobDetail },
  { kind: "workflows", label: "Workflows", Detail: WorkflowDetail },
] as const

export function Workloads() {
  const { kind, name } = useParams()
  const { state } = useLocation()
  const navigate = useNavigate()
  const tabs = useRef<HTMLDivElement>(null)
  const collection = collections.find((item) => item.kind === (kind ?? "jobs"))
  // Workload names are Kubernetes resource names.
  if (!collection || (name && !/^[a-z0-9][a-z0-9.-]*$/.test(name))) return <Navigate replace to="/workloads" />

  const { Detail } = collection
  const listPath = `/workloads/${collection.kind}`
  function closeDetail() {
    if (state?.fromWorkloadList) navigate(-1)
    else navigate(listPath, { replace: true })
  }

  return <>
    <Tabs ref={tabs} value={collection.kind} activationMode="manual" onValueChange={(value) => navigate(`/workloads/${value}`)}>
      <TabsList aria-label="Workload types">
        {collections.map(({ kind, label }) => <TabsTrigger key={kind} value={kind}>{label}</TabsTrigger>)}
      </TabsList>
      {collections.map(({ kind, label }) => <TabsContent key={kind} value={kind}>
        {kind === collection.kind && <WorkloadList kind={kind} label={label} selected={name} />}
      </TabsContent>)}
    </Tabs>
    <Sheet open={Boolean(name)} onOpenChange={(open) => { if (!open) closeDetail() }}>
      {name && <SheetContent
        className="w-full min-w-0 gap-0 sm:max-w-xl"
        aria-describedby={undefined}
        onCloseAutoFocus={(event) => {
          event.preventDefault()
          const panel = tabs.current?.querySelector<HTMLDivElement>('[role="tabpanel"][data-state="active"]')
          const rowLink = panel?.querySelector<HTMLAnchorElement>(`a[href="${listPath}/${encodeURIComponent(name)}"]`)
          const focusTarget = rowLink ?? panel
          focusTarget?.focus()
        }}
      >
        <SheetHeader className="shrink-0 border-b pr-12">
          <SheetTitle className="wrap-anywhere">{name}</SheetTitle>
        </SheetHeader>
        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
          <Detail key={`${collection.kind}/${name}`} path={resource(collection.kind, name)} />
        </div>
      </SheetContent>}
    </Sheet>
  </>
}

function WorkloadList({ kind, label, selected }: { kind: string; label: string; selected?: string }) {
  const query = useQuery<{ name: string; status: string }[] | null>(`/api/v1/${kind}`)
  return <QueryState query={query}>
    <GridTable columns={["Name", "Status"]} empty={`No ${label.toLowerCase()}`}>
      {query.data?.length ? query.data.map((item) => <TableRow key={item.name} data-state={selected === item.name ? "selected" : undefined}>
        <TableCell className="whitespace-normal wrap-anywhere">
          <Link
            aria-current={selected === item.name ? "true" : undefined}
            className="font-medium underline underline-offset-4"
            to={`/workloads/${kind}/${encodeURIComponent(item.name)}`}
            state={{ fromWorkloadList: true }}
          >{item.name}</Link>
        </TableCell>
        <TableCell><Status value={item.status} /></TableCell>
      </TableRow>) : undefined}
    </GridTable>
  </QueryState>
}
