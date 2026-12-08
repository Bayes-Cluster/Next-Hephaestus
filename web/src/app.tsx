import { QueryClient, QueryClientProvider, useQueryClient } from "@tanstack/react-query"
import { Component, lazy, Suspense, useEffect, useState, type ComponentType, type ReactNode } from "react"
import { BrowserRouter, Navigate, useNavigate, useRoutes, useSearchParams } from "react-router"
import { BookOpen, CircleAlert, ClipboardList, Coins, HardDrive, Layers, LayoutDashboard, Network, Package, RefreshCw, ScrollText, Search, Server, Settings, UsersRound, Wallet, type LucideIcon } from "lucide-react"
import { AppSidebar } from "@/components/app-sidebar"
import { ErrorAlert, QueryState, Status } from "@/components/dashboard"
import { SignIn } from "@/components/sign-in"
import { ThemeSwitcher } from "@/components/theme-switcher"
import { Alert, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { CommandDialog, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { Separator } from "@/components/ui/separator"
import { SidebarInset, SidebarProvider, SidebarTrigger } from "@/components/ui/sidebar"
import { Toaster } from "@/components/ui/sonner"
import { messageOf, mutate, onUnauthorized, useGroupQuery, useQuery } from "@/lib/api"
import { useAvatarInit } from "@/lib/avatar"
import { useDashboardEvents } from "@/lib/dashboard-events"
import { clearGroupSelection, useGroupScope, useLinkedGroup, type GroupScope } from "@/lib/groups"
import type { BillingSummary, MeResponse } from "@/lib/types"
import { Overview, type PageProps } from "@/pages/overview"
import { Artifacts } from "@/pages/artifacts"
import { Storage } from "@/pages/storage"
import { clearDiscoveryBudgets } from "@/pages/workload-details"
import { Workloads } from "@/pages/workloads"

// The administration pages and the billing charts are the heaviest code in the dashboard and
// none of them is the landing page: they load on the first visit of their route.
const Billing = lazy(() => import("@/pages/billing").then(({ Billing }) => ({ default: Billing })))
const BillingAdmin = lazy(() => import("@/pages/billing-admin").then(({ BillingAdmin }) => ({ default: BillingAdmin })))
const Users = lazy(() => import("@/pages/admin").then(({ Users }) => ({ default: Users })))
const Cluster = lazy(() => import("@/pages/admin").then(({ Cluster }) => ({ default: Cluster })))
const Audit = lazy(() => import("@/pages/admin").then(({ Audit }) => ({ default: Audit })))
const Groups = lazy(() => import("@/pages/groups").then(({ Groups }) => ({ default: Groups })))
const Catalog = lazy(() => import("@/pages/catalog").then(({ Catalog }) => ({ default: Catalog })))
const PlatformSettings = lazy(() => import("@/pages/platform-settings").then(({ PlatformSettings }) => ({ default: PlatformSettings })))
const ArtifactApprovals = lazy(() => import("@/pages/artifact-approvals").then(({ ArtifactApprovals }) => ({ default: ArtifactApprovals })))

type Page = {
  path: string
  pattern?: string
  title: string
  icon: LucideIcon
  Page: ComponentType<PageProps>
}

const administration: Page[] = [
  { path: "/admin/cluster", title: "Cluster & GPUs", icon: Server, Page: Cluster },
  { path: "/admin/tenants", title: "Users & Tenants", icon: UsersRound, Page: Users },
  { path: "/admin/groups", title: "Groups", icon: Network, Page: Groups },
  { path: "/admin/catalog", title: "Catalog", icon: BookOpen, Page: Catalog },
  { path: "/admin/settings", title: "Platform Settings", icon: Settings, Page: PlatformSettings },
  { path: "/admin/artifacts", title: "Artifact Approvals", icon: ClipboardList, Page: ArtifactApprovals },
  { path: "/admin/billing", title: "Billing Admin", icon: Coins, Page: BillingAdmin },
  { path: "/admin/audit", title: "Audit", icon: ScrollText, Page: Audit },
]
// A group administrator sees only the Groups page: its member and role management is theirs,
// the platform fields stay with the platform administrator.
const groupAdministration: Page[] = [administration[2]]
const workspace: Page[] = [
  { path: "/overview", title: "Overview", icon: LayoutDashboard, Page: Overview },
  { path: "/workloads", pattern: "/workloads/:kind?/:name?", title: "Workloads", icon: Layers, Page: Workloads },
  { path: "/storage", pattern: "/storage/volumes?", title: "Storage & Secrets", icon: HardDrive, Page: Storage },
  { path: "/artifacts", title: "Artifacts", icon: Package, Page: Artifacts },
  { path: "/billing", title: "Billing", icon: Wallet, Page: Billing },
]
// Pages whose content belongs to the selected group.
const groupPages = new Set(["/overview", "/artifacts", "/billing"])

// A deploy that removes a chunk turns the dynamic import of a route an old tab never loaded
// into a render error. Without a boundary that error blanks the whole dashboard; the shell
// stays up and the page area explains the failure through the shared error component, whose
// message wraps at narrow widths, and offers the reload beside it.
class PageBoundary extends Component<{ children: ReactNode }, { error: Error | undefined }> {
  state: { error: Error | undefined } = { error: undefined }
  static getDerivedStateFromError(error: Error) { return { error } }
  render() {
    if (this.state.error) {
      return <ErrorAlert onRetry={() => location.reload()}>This page failed to load. A new deployment may have replaced it.</ErrorAlert>
    }
    return this.props.children
  }
}

export function App() {
  // Cached queries stay fresh for a short window so page switches do not refetch everything.
  // The event stream still invalidates the queries its events touch, which refetches regardless
  // of staleness.
  const [client] = useState(() => new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 15_000, refetchOnWindowFocus: false, refetchOnReconnect: false } } }))
  return <QueryClientProvider client={client}><BrowserRouter><Session /></BrowserRouter></QueryClientProvider>
}

function Session() {
  const client = useQueryClient()
  const session = useQuery<MeResponse>("/api/v1/me")
  const [signedOut, setSignedOut] = useState(false)
  const [dark, setDark] = useState(() => {
    const saved = window.localStorage.getItem("heph-theme")
    return saved === "dark" || (saved !== "light" && Boolean(window.matchMedia?.("(prefers-color-scheme: dark)").matches))
  })
  // Any 401 from outside the session machinery means the cookie expired mid-work: re-check me
  // once, and the query's own 401 transitions to the sign-in page.
  useEffect(() => onUnauthorized(() => void client.invalidateQueries({ queryKey: ["api", "/api/v1/me"] })), [client])
  function toggleTheme() {
    const next = !dark
    window.localStorage.setItem("heph-theme", next ? "dark" : "light")
    setDark(next)
  }
  const me = session.data
  useDashboardEvents(!signedOut && me && me.status !== "suspended"
    ? JSON.stringify([me.namespace, me.id || me.username])
    : undefined)
  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark)
  }, [dark])

  return <>
    <Toaster theme={dark ? "dark" : "light"} position="bottom-center" />
    {signedOut || session.status === 401 ? <SignIn dark={dark} onTheme={toggleTheme} />
      : !me ? <main className="mx-auto max-w-sm space-y-3 p-6"><QueryState query={session}>{null}</QueryState></main>
      : <Dashboard me={me} dark={dark} onTheme={toggleTheme}
        onLogout={async () => { try { await mutate("/auth/logout", "POST") } finally { setSignedOut(true); client.clear(); clearGroupSelection(); clearDiscoveryBudgets() } }}
        onRefresh={() => void session.refetch()} />}
  </>
}

type DashboardProps = {
  me: MeResponse; dark: boolean; onTheme: () => void; onLogout: () => Promise<void>; onRefresh: () => void
}

function blocked(status?: MeResponse["status"]) {
  return status === "pending_approval" || status === "suspended"
}

function Dashboard(props: DashboardProps) {
  const isAdmin = props.me.role === "admin"
  // The selected group outlives navigation between pages.
  const scope = useLinkedGroup(useGroupScope(!blocked(props.me.status)))
  const groupAdmin = !isAdmin && scope.memberships.some((membership) => membership.role === "admin")
  const pages = isAdmin ? [...workspace, ...administration] : groupAdmin ? [...workspace, ...groupAdministration] : workspace
  return useRoutes([
    ...pages.map((page) => ({
      path: page.pattern ?? page.path,
      element: <DashboardPage {...props} page={page} scope={scope} />,
    })),
    // While the memberships are still loading a group administrator's route would fall through
    // to the catch-all and bounce the page; hold it instead.
    { path: "*", element: !isAdmin && scope.pending ? null : <Navigate replace to={isAdmin ? administration[0].path : groupAdmin ? administration[2].path : workspace[0].path} /> },
  ])
}

function DashboardPage({ me: session, dark, onTheme, onLogout, onRefresh, page, scope }: DashboardProps & { page: Page; scope: GroupScope }) {
  const avatar = useAvatarInit(session)
  const me = { ...session, ...avatar }
  const client = useQueryClient()
  const [error, setError] = useState("")
  const isAdmin = me.role === "admin"
  const blockedAccount = blocked(me.status)
  const navigate = useNavigate()
  const [params] = useSearchParams()
  const [paletteOpen, setPaletteOpen] = useState(false)
  useEffect(() => {
    if (blockedAccount) return
    function shortcut(event: KeyboardEvent) {
      if (event.defaultPrevented || event.repeat || event.isComposing || event.altKey || event.shiftKey ||
          !(event.metaKey || event.ctrlKey) || event.key.toLowerCase() !== "k") return
      event.preventDefault()
      setPaletteOpen((open) => !open)
    }
    window.addEventListener("keydown", shortcut)
    return () => window.removeEventListener("keydown", shortcut)
  }, [blockedAccount])
  const Page = page.Page
  const refresh = () => { void client.invalidateQueries({ predicate: (query) => query.queryKey[0] === "api" && query.queryKey[1] !== "/api/v1/me" }) }
  const heading = blockedAccount ? "Account" : page.title
  const groups = blockedAccount ? [] : [
    { label: "Workspace", items: workspace },
    ...(isAdmin ? [{ label: "Admin", items: administration }]
      : scope.memberships.some((membership) => membership.role === "admin") ? [{ label: "Admin", items: groupAdministration }] : []),
  ]
  const billing = useGroupQuery<BillingSummary>("/api/v1/billing/summary", scope.group)
  // A group page waits until the memberships name the group to act under. Overview keeps
  // rendering without one, because its group list is where a default is selected.
  const groupPage = groupPages.has(page.path)
  // The billing drill-down names its group in the URL: a platform admin reads any group's
  // billing without switching their own, and the param wins over the selected group.
  const group = page.path === "/billing" && isAdmin ? params.get("group") || scope.group : scope.group
  const missingGroup = groupPage && !group && !scope.pending
  useEffect(() => {
    document.title = `${heading} | Hephaestus`
  }, [heading])

  return <SidebarProvider>
    <AppSidebar groups={groups} me={me} scope={blockedAccount ? undefined : scope}
      onLogout={() => { onLogout().catch((err) => setError(messageOf(err))) }} />
    <SidebarInset className="md:m-0 md:rounded-none md:border-0 md:shadow-none">
      <header className="sticky top-0 z-10 flex h-14 shrink-0 items-center gap-2 border-b bg-background/95 px-4 backdrop-blur-md">
        <SidebarTrigger /><Separator orientation="vertical" className="mx-1 data-[orientation=vertical]:h-4" />
        <h1 className="min-w-0 flex-1 truncate text-sm font-semibold">{heading}</h1>
        {!blockedAccount && <Button size="sm" variant="outline" aria-label="Search" aria-keyshortcuts="Control+K Meta+K"
          className="size-8 px-0 text-muted-foreground sm:w-52 sm:justify-start sm:px-2" onClick={() => setPaletteOpen(true)}>
          <Search /><span className="hidden sm:inline">Search</span><kbd className="ml-auto hidden rounded border px-1 font-mono text-xs sm:inline">⌘K</kbd>
        </Button>}
        <Button size="icon-sm" variant="ghost" aria-label="Refresh" title="Refresh" onClick={() => { refresh(); onRefresh() }}><RefreshCw /></Button>
        <ThemeSwitcher dark={dark} onTheme={onTheme} />
      </header>
      <main className="mx-auto grid w-full min-w-0 max-w-7xl content-start gap-5 px-4 py-5 sm:px-6">
        {error && <ErrorAlert>{error}</ErrorAlert>}
        {blockedAccount ? <Alert><CircleAlert /><AlertTitle>{me.status === "pending_approval" ? "Pending approval" : "Account suspended"}</AlertTitle></Alert>
          : groupPage && !group && scope.pending ? <QueryState query={{ loading: true }}>{null}</QueryState> : <>
            {missingGroup && <Alert><CircleAlert /><AlertTitle>{scope.error ?? (scope.memberships.length ? "Select a group" : "No group")}</AlertTitle></Alert>}
            {page.path !== "/billing" && (billing.data?.billing_state === "warning" || billing.data?.billing_state === "suspended") && <Alert><CircleAlert /><AlertTitle className="flex items-center gap-2">Billing <Status value={billing.data.billing_state} /></AlertTitle></Alert>}
            {(page.path === "/overview" || !missingGroup) && <div key={page.path === "/billing" ? group : page.path} className="grid min-w-0 content-start gap-4">
              <Suspense fallback={<QueryState query={{ loading: true }}>{null}</QueryState>}>
                <PageBoundary>
                  <Page me={me} refresh={refresh} group={group} scope={scope} />
                </PageBoundary>
              </Suspense>
            </div>}
          </>}
      </main>
    </SidebarInset>
    {!blockedAccount && <CommandDialog title="Command palette" description="Navigate or switch group" open={paletteOpen} onOpenChange={setPaletteOpen}>
      <CommandInput aria-label="Search commands" placeholder="Search commands…" />
      <CommandList>
        <CommandEmpty>No results</CommandEmpty>
        {groups.map(({ label, items }) => <CommandGroup key={label} heading={label}>
          {items.map(({ path, title, icon: Icon }) => <CommandItem key={path} value={path} keywords={[title]} onSelect={() => {
            setPaletteOpen(false)
            navigate(path)
          }}><Icon />{title}</CommandItem>)}
        </CommandGroup>)}
        {!!scope.memberships.length && <CommandGroup heading="Switch group">
          {scope.memberships.map(({ id, display_name, status }) => <CommandItem key={id} value={`group ${id}`} keywords={[display_name]} onSelect={() => {
            setPaletteOpen(false)
            scope.select(id)
          }}><UsersRound />{display_name}{scope.group === id ? <span className="ml-auto text-xs text-muted-foreground">Current</span>
            : status === "archived" ? <span className="ml-auto text-xs text-muted-foreground">Archived</span> : null}</CommandItem>)}
        </CommandGroup>}
      </CommandList>
    </CommandDialog>}
  </SidebarProvider>
}
