import { useEffect, useState, type MouseEvent, type ReactNode } from "react"
import { CircleAlert, CircleUserRound, ClipboardList, Coins, Hammer, Moon, Package, RefreshCw, Server, Sun, UsersRound, Wallet } from "lucide-react"
import { AppSidebar, NavUser } from "@/components/app-sidebar"
import { ErrorAlert, QueryState, Status } from "@/components/dashboard"
import { Alert, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Separator } from "@/components/ui/separator"
import { SidebarInset, SidebarProvider, SidebarTrigger } from "@/components/ui/sidebar"
import { messageOf, mutate, useQuery } from "@/lib/api"
import type { MeResponse } from "@/lib/types"
import { cn } from "@/lib/utils"
import { Account } from "@/pages/overview"
import { Billing, BillingAdmin } from "@/pages/billing"
import { Users, Cluster, Audit } from "@/pages/admin"
import { Catalog } from "@/pages/catalog"

const administration = [
  { path: "/admin/cluster", title: "Cluster & GPUs", icon: Server, Page: Cluster },
  { path: "/admin/tenants", title: "Users & Tenants", icon: UsersRound, Page: Users },
  { path: "/admin/catalog", title: "Catalog", icon: Package, Page: Catalog },
  { path: "/admin/billing", title: "Billing Admin", icon: Coins, Page: BillingAdmin },
  { path: "/admin/audit", title: "Audit", icon: ClipboardList, Page: Audit },
]
const account = { path: "/account", title: "Account", icon: CircleUserRound, Page: Account }
const billing = { path: "/billing", title: "Billing", icon: Wallet, Page: Billing }
const adminAccount = [account, billing]
const adminRoutes = [...administration, ...adminAccount]
const portalRoutes = [{ ...account, path: "/" }, billing]
const headerClass = "sticky top-0 z-10 flex h-12 items-center gap-2 border-b bg-background/80 backdrop-blur-md"

function Brand() {
  return <div className="flex min-w-0 items-center gap-2 font-semibold">
    <span className="grid size-7 shrink-0 place-items-center rounded-md bg-primary text-primary-foreground"><Hammer className="size-4" /></span>
    <span className="max-[380px]:sr-only group-data-[state=collapsed]/sidebar:sr-only">Hephaestus</span>
  </div>
}

function SignIn() {
  const next = window.location.pathname + window.location.search + window.location.hash
  return <main className="grid min-h-dvh place-items-center p-5"><Card className="w-full max-w-sm gap-5 shadow-none">
    <CardHeader><CardTitle><Brand /></CardTitle></CardHeader>
    <CardContent><Button asChild className="w-full"><a href={`/auth/login?next=${encodeURIComponent(next)}`}>Sign in with OAuth2</a></Button></CardContent>
  </Card></main>
}

export function App() {
  const [sessionRevision, setSessionRevision] = useState(0)
  const session = useQuery<MeResponse>("/api/v1/me", sessionRevision)
  const [signedOut, setSignedOut] = useState(false)
  const [dark, setDark] = useState(() => window.localStorage.getItem("heph-theme") === "dark")
  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark)
    window.localStorage.setItem("heph-theme", dark ? "dark" : "light")
  }, [dark])

  if (signedOut || session.status === 401) return <SignIn />
  if (!session.data) return <main className="mx-auto max-w-sm space-y-3 p-6"><QueryState query={session}>{null}</QueryState>
    {session.error && <Button variant="outline" onClick={() => setSessionRevision((value) => value + 1)}>Retry</Button>}</main>

  return <Dashboard me={session.data} dark={dark} onTheme={() => setDark(!dark)}
    onLogout={async () => { await mutate("/auth/logout", "POST"); setSignedOut(true) }}
    onRefresh={() => setSessionRevision((value) => value + 1)} />
}

function ThemeSwitcher({ dark, onTheme }: { dark: boolean; onTheme: () => void }) {
  const label = dark ? "Use light theme" : "Use dark theme"
  return <Button size="icon-sm" variant="ghost" aria-label={label} title={label} onClick={onTheme}>{dark ? <Sun /> : <Moon />}</Button>
}

function Dashboard({ me, dark, onTheme, onLogout, onRefresh }: {
  me: MeResponse; dark: boolean; onTheme: () => void; onLogout: () => Promise<void>; onRefresh: () => void
}) {
  const [path, setPath] = useState(() => location.pathname)
  const [revision, setRevision] = useState(0)
  const [error, setError] = useState("")
  const isAdmin = me.role === "admin"
  const blocked = me.status === "pending_approval" || me.status === "suspended"
  const routes = isAdmin ? adminRoutes : portalRoutes
  const page = routes.find((route) => route.path === (path.replace(/\/$/, "") || "/")) ?? routes[0]
  const Page = page.Page

  useEffect(() => {
    const pop = () => setPath(location.pathname)
    window.addEventListener("popstate", pop)
    return () => window.removeEventListener("popstate", pop)
  }, [])
  useEffect(() => {
    if (path !== page.path) history.replaceState(history.state, "", page.path)
  }, [path, page.path])

  function navigate(event: MouseEvent<HTMLAnchorElement>, target: string) {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return false
    event.preventDefault()
    if (location.pathname !== target) history.pushState({}, "", target)
    setPath(target)
    return true
  }

  const refresh = () => setRevision((value) => value + 1)
  const user = { me, onLogout: () => { onLogout().catch((err) => setError(messageOf(err))) } }
  const controls = <>
    <Button size="icon-sm" variant="ghost" aria-label="Refresh" title="Refresh" onClick={() => { refresh(); onRefresh() }}><RefreshCw /></Button>
    <ThemeSwitcher dark={dark} onTheme={onTheme} />
    <NavUser {...user} />
  </>
  const heading = blocked ? "Account" : page.title
  const title = <h1 className="min-w-0 truncate text-sm font-semibold">{heading}</h1>

  function content(pageHeading?: ReactNode) {
    return <main className={cn("grid w-full min-w-0 content-start gap-4 p-4 sm:p-6", !isAdmin && "mx-auto max-w-5xl")}>
      {pageHeading}
      {error && <ErrorAlert>{error}</ErrorAlert>}
      {blocked ? <Alert><CircleAlert /><AlertTitle>{me.status === "pending_approval" ? "Pending approval" : "Account suspended"}</AlertTitle></Alert> : <>
        {page.path !== "/billing" && (me.billing_state === "warning" || me.billing_state === "suspended") && <Alert><CircleAlert /><AlertTitle className="flex items-center gap-2">Billing <Status value={me.billing_state} /></AlertTitle></Alert>}
        <div key={page.path} className="grid min-w-0 content-start gap-4"><Page me={me} revision={revision} refresh={refresh} /></div>
      </>}
    </main>
  }

  if (isAdmin) return <SidebarProvider>
    <AppSidebar brand={<Brand />} groups={blocked ? [] : [{ label: "Admin", items: administration }, { label: "My Account", items: adminAccount }]}
      current={page.path} navigate={navigate} user={user} />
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
    <header className={headerClass}>
      <div className="mx-auto flex h-full w-full max-w-5xl items-center gap-1 px-2 sm:gap-3 sm:px-6">
        <Brand />
        {!blocked && <nav aria-label="Account Portal" className="flex h-full items-stretch gap-1 sm:ml-3 sm:gap-3">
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
