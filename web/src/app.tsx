import { QueryClient, QueryClientProvider, useQueryClient } from "@tanstack/react-query"
import { useEffect, useState, type ComponentType } from "react"
import { BrowserRouter, Navigate, useRoutes } from "react-router"
import { CircleAlert, ClipboardList, Coins, HardDrive, Layers, LayoutDashboard, Package, RefreshCw, Server, Settings, UsersRound, Wallet, type LucideIcon } from "lucide-react"
import { AppSidebar } from "@/components/app-sidebar"
import { ErrorAlert, QueryState, Status } from "@/components/dashboard"
import { SignIn } from "@/components/sign-in"
import { ThemeSwitcher } from "@/components/theme-switcher"
import { Alert, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Separator } from "@/components/ui/separator"
import { SidebarInset, SidebarProvider, SidebarTrigger } from "@/components/ui/sidebar"
import { messageOf, mutate, useQuery } from "@/lib/api"
import { useAvatarInit } from "@/lib/avatar"
import { useDashboardEvents } from "@/lib/dashboard-events"
import type { MeResponse } from "@/lib/types"
import { Overview } from "@/pages/overview"
import { Billing, BillingAdmin } from "@/pages/billing"
import { Users, Cluster, Audit } from "@/pages/admin"
import { Catalog } from "@/pages/catalog"
import { PlatformSettings } from "@/pages/platform-settings"
import { ArtifactApprovals, Artifacts } from "@/pages/artifacts"
import { Storage } from "@/pages/storage"
import { Workloads } from "@/pages/workloads"

type Page = {
  path: string
  pattern?: string
  title: string
  icon: LucideIcon
  Page: ComponentType<{ me: MeResponse; refresh: () => void }>
}

const administration: Page[] = [
  { path: "/admin/cluster", title: "Cluster & GPUs", icon: Server, Page: Cluster },
  { path: "/admin/tenants", title: "Users & Tenants", icon: UsersRound, Page: Users },
  { path: "/admin/catalog", title: "Catalog", icon: Package, Page: Catalog },
  { path: "/admin/settings", title: "Platform settings", icon: Settings, Page: PlatformSettings },
  { path: "/admin/artifacts", title: "Artifact Approvals", icon: ClipboardList, Page: ArtifactApprovals },
  { path: "/admin/billing", title: "Billing Admin", icon: Coins, Page: BillingAdmin },
  { path: "/admin/audit", title: "Audit", icon: ClipboardList, Page: Audit },
]
const workspace: Page[] = [
  { path: "/overview", title: "Overview", icon: LayoutDashboard, Page: Overview },
  { path: "/workloads", pattern: "/workloads/:kind?/:name?", title: "Workloads", icon: Layers, Page: Workloads },
  { path: "/storage", pattern: "/storage/volumes?", title: "Storage & Secrets", icon: HardDrive, Page: Storage },
  { path: "/artifacts", title: "Artifacts", icon: Package, Page: Artifacts },
  { path: "/billing", title: "Billing", icon: Wallet, Page: Billing },
]

export function App() {
  const [client] = useState(() => new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false } } }))
  return <QueryClientProvider client={client}><BrowserRouter><Session /></BrowserRouter></QueryClientProvider>
}

function Session() {
  const client = useQueryClient()
  const session = useQuery<MeResponse>("/api/v1/me")
  const [signedOut, setSignedOut] = useState(false)
  const [dark, setDark] = useState(() => window.localStorage.getItem("heph-theme") === "dark")
  const me = session.data
  useDashboardEvents(!signedOut && me && me.status !== "suspended"
    ? JSON.stringify([me.namespace, me.id || me.username])
    : undefined)
  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark)
    window.localStorage.setItem("heph-theme", dark ? "dark" : "light")
  }, [dark])

  if (signedOut || session.status === 401) return <SignIn dark={dark} onTheme={() => setDark(!dark)} />
  if (!me) return <main className="mx-auto max-w-sm space-y-3 p-6"><QueryState query={session}>{null}</QueryState>
    {session.error && <Button variant="outline" onClick={() => void session.refetch()}>Retry</Button>}</main>

  return <Dashboard me={me} dark={dark} onTheme={() => setDark(!dark)}
    onLogout={async () => { await mutate("/auth/logout", "POST"); setSignedOut(true); client.clear() }}
    onRefresh={() => void session.refetch()} />
}

type DashboardProps = {
  me: MeResponse; dark: boolean; onTheme: () => void; onLogout: () => Promise<void>; onRefresh: () => void
}

function Dashboard(props: DashboardProps) {
  const isAdmin = props.me.role === "admin"
  const pages = isAdmin ? [...workspace, ...administration] : workspace
  return useRoutes([
    ...pages.map((page) => ({
      path: page.pattern ?? page.path,
      element: <DashboardPage {...props} page={page} />,
    })),
    { path: "*", element: <Navigate replace to={isAdmin ? administration[0].path : workspace[0].path} /> },
  ])
}

function DashboardPage({ me: session, dark, onTheme, onLogout, onRefresh, page }: DashboardProps & { page: Page }) {
  const avatar = useAvatarInit(session)
  const me = { ...session, ...avatar }
  const client = useQueryClient()
  const [error, setError] = useState("")
  const isAdmin = me.role === "admin"
  const blocked = me.status === "pending_approval" || me.status === "suspended"
  const Page = page.Page
  const refresh = () => { void client.invalidateQueries({ predicate: (query) => query.queryKey[0] === "api" && query.queryKey[1] !== "/api/v1/me" }) }
  const heading = blocked ? "Account" : page.title
  const groups = blocked ? [] : [
    { label: "Workspace", items: workspace },
    ...(isAdmin ? [{ label: "Admin", items: administration }] : []),
  ]
  useEffect(() => {
    document.title = `${heading} | Hephaestus`
  }, [heading])

  return <SidebarProvider>
    <AppSidebar groups={groups} me={me} onLogout={() => { onLogout().catch((err) => setError(messageOf(err))) }} />
    <SidebarInset>
      <header className="sticky top-0 z-10 flex h-12 items-center gap-2 border-b bg-background/80 px-4 backdrop-blur-md md:rounded-t-xl">
        <SidebarTrigger /><Separator orientation="vertical" className="mx-1 data-[orientation=vertical]:h-4" />
        <h1 className="min-w-0 flex-1 truncate text-sm font-semibold">{heading}</h1>
        <Button size="icon-sm" variant="ghost" aria-label="Refresh" title="Refresh" onClick={() => { refresh(); onRefresh() }}><RefreshCw /></Button>
        <ThemeSwitcher dark={dark} onTheme={onTheme} />
      </header>
      <main className="grid w-full min-w-0 content-start gap-4 p-4 sm:p-6">
        {error && <ErrorAlert>{error}</ErrorAlert>}
        {blocked ? <Alert><CircleAlert /><AlertTitle>{me.status === "pending_approval" ? "Pending approval" : "Account suspended"}</AlertTitle></Alert> : <>
          {page.path !== "/billing" && (me.billing_state === "warning" || me.billing_state === "suspended") && <Alert><CircleAlert /><AlertTitle className="flex items-center gap-2">Billing <Status value={me.billing_state} /></AlertTitle></Alert>}
          <div key={page.path} className="grid min-w-0 content-start gap-4"><Page me={me} refresh={refresh} /></div>
        </>}
      </main>
    </SidebarInset>
  </SidebarProvider>
}
