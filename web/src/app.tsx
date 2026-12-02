import { QueryClient, QueryClientProvider, useQueryClient } from "@tanstack/react-query"
import { useEffect, useState, type MouseEvent, type ReactNode } from "react"
import { CircleAlert, CircleUserRound, ClipboardList, Coins, Layers, Package, RefreshCw, Server, Settings, UsersRound, Wallet } from "lucide-react"
import { AppSidebar, NavUser } from "@/components/app-sidebar"
import { Brand } from "@/components/brand"
import { ErrorAlert, QueryState, Status } from "@/components/dashboard"
import { SignIn } from "@/components/sign-in"
import { ThemeSwitcher } from "@/components/theme-switcher"
import { Alert, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Separator } from "@/components/ui/separator"
import { SidebarInset, SidebarProvider, SidebarTrigger } from "@/components/ui/sidebar"
import { messageOf, mutate, useQuery } from "@/lib/api"
import { useAvatarInit } from "@/lib/avatar"
import type { MeResponse } from "@/lib/types"
import { cn } from "@/lib/utils"
import { Account } from "@/pages/overview"
import { Billing, BillingAdmin } from "@/pages/billing"
import { Users, Cluster, Audit } from "@/pages/admin"
import { Catalog } from "@/pages/catalog"
import { PlatformSettings } from "@/pages/platform-settings"
import { ArtifactApprovals, Artifacts } from "@/pages/artifacts"
import { Workloads } from "@/pages/workloads"

const administration = [
  { path: "/admin/cluster", title: "Cluster & GPUs", icon: Server, Page: Cluster },
  { path: "/admin/tenants", title: "Users & Tenants", icon: UsersRound, Page: Users },
  { path: "/admin/catalog", title: "Catalog", icon: Package, Page: Catalog },
  { path: "/admin/settings", title: "Platform settings", icon: Settings, Page: PlatformSettings },
  { path: "/admin/artifacts", title: "Artifact Approvals", icon: ClipboardList, Page: ArtifactApprovals },
  { path: "/admin/billing", title: "Billing Admin", icon: Coins, Page: BillingAdmin },
  { path: "/admin/audit", title: "Audit", icon: ClipboardList, Page: Audit },
]
const account = { path: "/account", title: "Account", icon: CircleUserRound, Page: Account }
const billing = { path: "/billing", title: "Billing", icon: Wallet, Page: Billing }
const artifacts = { path: "/artifacts", title: "Artifacts", icon: Package, Page: Artifacts }
const workloads = { path: "/workloads", title: "Workloads", icon: Layers, Page: Workloads }
const adminAccount = [account, billing, artifacts, workloads]
const adminRoutes = [...administration, ...adminAccount]
const portalRoutes = [{ ...account, path: "/" }, billing, artifacts, workloads]
const headerClass = "sticky top-0 z-10 flex h-12 items-center gap-2 border-b bg-background/80 backdrop-blur-md"

export function App() {
  const [client] = useState(() => new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false } } }))
  return <QueryClientProvider client={client}><Session /></QueryClientProvider>
}

function Session() {
  const client = useQueryClient()
  const session = useQuery<MeResponse>("/api/v1/me")
  const [signedOut, setSignedOut] = useState(false)
  const [dark, setDark] = useState(() => window.localStorage.getItem("heph-theme") === "dark")
  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark)
    window.localStorage.setItem("heph-theme", dark ? "dark" : "light")
  }, [dark])

  if (signedOut || session.status === 401) return <SignIn dark={dark} onTheme={() => setDark(!dark)} />
  if (!session.data) return <main className="mx-auto max-w-sm space-y-3 p-6"><QueryState query={session}>{null}</QueryState>
    {session.error && <Button variant="outline" onClick={() => void session.refetch()}>Retry</Button>}</main>

  return <Dashboard me={session.data} dark={dark} onTheme={() => setDark(!dark)}
    onLogout={async () => { await mutate("/auth/logout", "POST"); setSignedOut(true); client.clear() }}
    onRefresh={() => void session.refetch()} />
}

function Dashboard({ me: session, dark, onTheme, onLogout, onRefresh }: {
  me: MeResponse; dark: boolean; onTheme: () => void; onLogout: () => Promise<void>; onRefresh: () => void
}) {
  const avatar = useAvatarInit(session)
  const me = { ...session, ...avatar }
  const [path, setPath] = useState(() => location.pathname)
  const client = useQueryClient()
  const [error, setError] = useState("")
  const isAdmin = me.role === "admin"
  const blocked = me.status === "pending_approval" || me.status === "suspended"
  const routes = isAdmin ? adminRoutes : portalRoutes
  const matchedPage = routes.find((route) => route.path === (path.replace(/\/$/, "") || "/"))
  const page = matchedPage ?? routes[0]
  const Page = page.Page

  useEffect(() => {
    const pop = () => setPath(location.pathname)
    window.addEventListener("popstate", pop)
    return () => window.removeEventListener("popstate", pop)
  }, [])
  useEffect(() => {
    if (path !== page.path) {
      const suffix = matchedPage ? location.search + location.hash : ""
      history.replaceState(history.state, "", page.path + suffix)
    }
  }, [path, page.path, matchedPage])

  function navigate(event: MouseEvent<HTMLAnchorElement>, target: string) {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return false
    event.preventDefault()
    if (location.pathname !== target) history.pushState({}, "", target)
    setPath(target)
    return true
  }

  const refresh = () => { void client.invalidateQueries({ predicate: (query) => query.queryKey[0] === "api" && query.queryKey[1] !== "/api/v1/me" }) }
  const controls = <>
    <Button size="icon-sm" variant="ghost" aria-label="Refresh" title="Refresh" onClick={() => { refresh(); onRefresh() }}><RefreshCw /></Button>
    <ThemeSwitcher dark={dark} onTheme={onTheme} />
    <NavUser me={me} onLogout={() => { onLogout().catch((err) => setError(messageOf(err))) }} />
  </>
  const heading = blocked ? "Account" : page.title
  const title = <h1 className="min-w-0 truncate text-sm font-semibold">{heading}</h1>

  function content(pageHeading?: ReactNode) {
    return <main className={cn("grid w-full min-w-0 content-start gap-4 p-4 sm:p-6", !isAdmin && "mx-auto max-w-5xl")}>
      {pageHeading}
      {error && <ErrorAlert>{error}</ErrorAlert>}
      {blocked ? <Alert><CircleAlert /><AlertTitle>{me.status === "pending_approval" ? "Pending approval" : "Account suspended"}</AlertTitle></Alert> : <>
        {page.path !== "/billing" && (me.billing_state === "warning" || me.billing_state === "suspended") && <Alert><CircleAlert /><AlertTitle className="flex items-center gap-2">Billing <Status value={me.billing_state} /></AlertTitle></Alert>}
        <div key={page.path} className="grid min-w-0 content-start gap-4"><Page me={me} refresh={refresh} /></div>
      </>}
    </main>
  }

  if (isAdmin) return <SidebarProvider>
    <AppSidebar brand={<Brand compact />} groups={blocked ? [] : [{ label: "Admin", items: administration }, { label: "My Account", items: adminAccount }]}
      current={page.path} navigate={navigate} />
    <SidebarInset>
      <header className={cn(headerClass, "px-4 md:rounded-t-xl")}>
        <SidebarTrigger /><Separator orientation="vertical" className="mx-1 data-[orientation=vertical]:h-4" />
        <div className="min-w-0 flex-1">{title}</div>
        {controls}
      </header>
      {content()}
    </SidebarInset>
  </SidebarProvider>

  return <div className="min-h-dvh">
    <header className={cn(headerClass, "h-auto")}>
      <div className="mx-auto flex min-h-12 w-full max-w-5xl flex-wrap items-center gap-x-1 px-2 sm:gap-x-3 sm:px-6">
        <Brand compact />
        {!blocked && <nav aria-label="Account Portal" className="order-last flex min-h-10 w-full items-stretch gap-1 overflow-x-auto sm:order-none sm:h-12 sm:w-auto sm:gap-3">
          {portalRoutes.map((item) => <a key={item.path} href={item.path} onClick={(event) => navigate(event, item.path)}
            aria-current={page.path === item.path ? "page" : undefined}
            className="flex items-center border-b-2 border-transparent px-2 text-sm font-medium text-muted-foreground hover:text-foreground aria-[current=page]:border-primary aria-[current=page]:text-foreground">
            {item.title}
          </a>)}
        </nav>}
        <div className="flex-1" />
        {controls}
      </div>
    </header>
    {content(<h1 className="text-xl font-semibold">{heading}</h1>)}
  </div>
}
