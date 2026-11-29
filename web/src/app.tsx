import { useEffect, useState, type MouseEvent } from "react"
import { Activity, Box, CircleAlert, ClipboardList, Coins, GitBranch, Hammer, LayoutDashboard, LogOut, Menu, Moon, Package, RefreshCw, Server, Sun, UsersRound, Wallet } from "lucide-react"
import { ErrorAlert, QueryState, Status } from "@/components/dashboard"
import { Alert, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { ScrollArea } from "@/components/ui/scroll-area"
import { Separator } from "@/components/ui/separator"
import { Sheet, SheetContent, SheetDescription, SheetTitle, SheetTrigger } from "@/components/ui/sheet"
import { messageOf, mutate, useQuery } from "@/lib/api"
import type { MeResponse } from "@/lib/types"
import { cn } from "@/lib/utils"
import { Overview } from "@/pages/overview"
import { Jobs, DevPods, Workflows } from "@/pages/workloads"
import { Billing, BillingAdmin } from "@/pages/billing"
import { Users, Cluster, Audit } from "@/pages/admin"
import { Catalog } from "@/pages/catalog"

const workspace = [
  { path: "/", title: "Overview", icon: LayoutDashboard },
  { path: "/jobs", title: "Jobs", icon: Activity },
  { path: "/devpods", title: "DevPods", icon: Box },
  { path: "/workflows", title: "Workflows", icon: GitBranch },
  { path: "/billing", title: "Billing", icon: Wallet },
]
const administration = [
  { path: "/admin/tenants", title: "Users & Tenants", icon: UsersRound },
  { path: "/admin/cluster", title: "Cluster & GPUs", icon: Server },
  { path: "/admin/billing", title: "Billing Admin", icon: Coins },
  { path: "/admin/catalog", title: "Catalog", icon: Package },
  { path: "/admin/audit", title: "Audit", icon: ClipboardList },
]

function Brand() {
  return <div className="flex items-center gap-2.5 font-semibold"><span className="grid size-7 place-items-center rounded-md bg-primary text-primary-foreground"><Hammer className="size-4" /></span>Hephaestus</div>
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

  return <Workspace me={session.data} dark={dark} onTheme={() => setDark(!dark)}
    onLogout={async () => { await mutate("/auth/logout", "POST"); setSignedOut(true) }}
    onRefresh={() => setSessionRevision((value) => value + 1)} />
}

function Workspace({ me, dark, onTheme, onLogout, onRefresh }: {
  me: MeResponse; dark: boolean; onTheme: () => void; onLogout: () => Promise<void>; onRefresh: () => void
}) {
  const [path, setPath] = useState(() => location.pathname.replace(/\/$/, "") || "/")
  const [mobileOpen, setMobileOpen] = useState(false)
  const [revision, setRevision] = useState(0)
  const [error, setError] = useState("")
  const isAdmin = me.role === "admin"
  const blocked = me.status === "pending_approval" || me.status === "suspended"
  const page = [...workspace, ...(isAdmin ? administration : [])].find((item) => item.path === path) ?? workspace[0]
  useEffect(() => {
    const pop = () => setPath(location.pathname.replace(/\/$/, "") || "/")
    window.addEventListener("popstate", pop)
    return () => window.removeEventListener("popstate", pop)
  }, [])

  function navigate(event: MouseEvent<HTMLAnchorElement>, target: string) {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    event.preventDefault()
    if (location.pathname !== target) history.pushState({}, "", target)
    setPath(target)
    setMobileOpen(false)
  }

  function navGroup(label: string, items: typeof workspace) {
    return <div className="space-y-1"><div className="px-2 pb-1 text-xs font-medium text-muted-foreground">{label}</div>
      {items.map((item) => <a key={item.path} href={item.path} onClick={(event) => navigate(event, item.path)} aria-current={page.path === item.path ? "page" : undefined}
        className={cn("flex min-h-9 items-center gap-2.5 rounded-md px-2 text-sm text-muted-foreground hover:bg-accent hover:text-foreground", page.path === item.path && "bg-accent font-medium text-foreground")}>
        <item.icon className="size-4" />{item.title}
      </a>)}</div>
  }

  function navigation() {
    return <ScrollArea className="min-h-0 flex-1"><nav aria-label="Dashboard" className="space-y-5 p-3">
      {navGroup("Workspace", workspace)}
      {isAdmin && <><Separator />{navGroup("Admin", administration)}</>}
    </nav></ScrollArea>
  }

  const props = { revision, refresh: () => setRevision((value) => value + 1) }
  const pages = {
    "/": <Overview {...props} me={me} />,
    "/jobs": <Jobs {...props} />,
    "/devpods": <DevPods {...props} />,
    "/workflows": <Workflows {...props} />,
    "/billing": <Billing {...props} />,
    "/admin/tenants": <Users {...props} me={me} />,
    "/admin/cluster": <Cluster {...props} />,
    "/admin/billing": <BillingAdmin {...props} />,
    "/admin/catalog": <Catalog {...props} />,
    "/admin/audit": <Audit {...props} />,
  }

  return <div className="min-h-dvh md:grid md:grid-cols-[218px_minmax(0,1fr)]">
    <aside className="sticky top-0 hidden h-dvh flex-col border-r bg-card md:flex">
      <div className="flex h-14 shrink-0 items-center border-b px-4"><Brand /></div>
      {!blocked && navigation()}
    </aside>
    <div className="min-w-0">
      <header className="sticky top-0 z-10 flex h-14 items-center gap-3 border-b bg-card px-4 sm:px-6">
        {!blocked && <Sheet open={mobileOpen} onOpenChange={setMobileOpen}>
          <SheetTrigger asChild><Button size="icon-sm" variant="ghost" className="md:hidden" aria-label="Open navigation"><Menu /></Button></SheetTrigger>
          <SheetContent side="left" className="w-60 gap-0">
            <SheetTitle className="border-b px-4 py-4"><Brand /></SheetTitle>
            <SheetDescription className="sr-only">Dashboard navigation</SheetDescription>
            {navigation()}
          </SheetContent>
        </Sheet>}
        <span className="min-w-0 flex-1 truncate font-mono text-xs text-muted-foreground">{me.namespace || me.username}</span>
        <Button size="icon-sm" variant="ghost" aria-label={dark ? "Use light theme" : "Use dark theme"} onClick={onTheme}>{dark ? <Sun /> : <Moon />}</Button>
        <DropdownMenu>
          <DropdownMenuTrigger asChild><Button variant="ghost" size="sm"><span className="max-w-28 truncate">{me.username}</span></Button></DropdownMenuTrigger>
          <DropdownMenuContent align="end"><DropdownMenuItem onSelect={() => { onLogout().catch((err) => setError(messageOf(err))) }}><LogOut />Sign out</DropdownMenuItem></DropdownMenuContent>
        </DropdownMenu>
      </header>
      <main className="grid max-w-[1600px] min-w-0 gap-5 p-4 sm:p-6">
        <div className="flex items-center justify-between gap-3">
          <h1 className="text-2xl font-semibold">{blocked ? "Account" : page.title}</h1>
          <Button size="icon-sm" variant="outline" aria-label="Refresh" title="Refresh" onClick={() => { props.refresh(); onRefresh() }}><RefreshCw /></Button>
        </div>
        {error && <ErrorAlert>{error}</ErrorAlert>}
        {blocked ? <Alert><CircleAlert /><AlertTitle>{me.status === "pending_approval" ? "Pending approval" : "Account suspended"}</AlertTitle></Alert> : <>
          {(me.billing_state === "warning" || me.billing_state === "suspended") && <Alert><CircleAlert /><AlertTitle className="flex items-center gap-2">Billing <Status value={me.billing_state} /></AlertTitle></Alert>}
          <div key={page.path} className="grid min-w-0 gap-5">{pages[page.path as keyof typeof pages]}</div>
        </>}
      </main>
    </div>
  </div>
}
