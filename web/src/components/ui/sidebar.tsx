import { createContext, useContext, useEffect, useState, type ComponentProps, type ReactNode } from "react"
import { PanelLeft } from "lucide-react"
import { Slot } from "radix-ui"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetDescription, SheetTitle, SheetTrigger } from "@/components/ui/sheet"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"

const storageKey = "heph-sidebar-open"
const mobileQuery = "(width < 48rem)"
const SidebarContext = createContext<{
  open: boolean
  setOpen: (open: boolean) => void
  mobile: boolean
  mobileOpen: boolean
  setMobileOpen: (open: boolean) => void
} | null>(null)

export function useSidebar() {
  const sidebar = useContext(SidebarContext)
  if (!sidebar) throw new Error("Sidebar components require SidebarProvider")
  return sidebar
}

export function SidebarProvider({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(() => localStorage.getItem(storageKey) !== "false")
  const [mobile, setMobile] = useState(() => window.matchMedia?.(mobileQuery).matches ?? false)
  const [mobileOpen, setMobileOpen] = useState(false)
  useEffect(() => {
    const viewport = window.matchMedia?.(mobileQuery)
    if (!viewport) return
    const update = () => { setMobile(viewport.matches); setMobileOpen(false) }
    viewport.addEventListener("change", update)
    return () => viewport.removeEventListener("change", update)
  }, [])
  useEffect(() => { localStorage.setItem(storageKey, String(open)) }, [open])

  return <SidebarContext.Provider value={{ open, setOpen, mobile, mobileOpen, setMobileOpen }}>
    <TooltipProvider delayDuration={150}>
      <Sheet open={mobileOpen} onOpenChange={setMobileOpen}>
        <div data-slot="sidebar-wrapper" className="flex min-h-dvh w-full bg-sidebar">{children}</div>
      </Sheet>
    </TooltipProvider>
  </SidebarContext.Provider>
}

export function Sidebar({ children, variant = "sidebar", collapsible = "icon" }: {
  children: ReactNode; variant?: "sidebar" | "inset"; collapsible?: "icon" | "none"
}) {
  const { mobile, open } = useSidebar()
  if (mobile) return <SheetContent side="left" className="w-64 gap-0 bg-sidebar text-sidebar-foreground">
    <SheetTitle className="sr-only">Navigation</SheetTitle>
    <SheetDescription className="sr-only">Hephaestus navigation</SheetDescription>
    {children}
  </SheetContent>

  const collapsed = collapsible === "icon" && !open
  return <aside id="app-sidebar" data-slot="sidebar" data-variant={variant} data-state={collapsed ? "collapsed" : "expanded"}
    className={cn("group/sidebar sticky top-0 hidden h-dvh shrink-0 flex-col bg-sidebar text-sidebar-foreground transition-[width] motion-reduce:transition-none md:flex",
      collapsed ? "w-14" : "w-60", variant === "sidebar" && "border-r border-sidebar-border")}>{children}</aside>
}

export function SidebarInset({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="sidebar-inset" className={cn(
    "min-w-0 flex-1 bg-background md:m-2 md:ml-0 md:rounded-xl md:border md:shadow-xs", className,
  )} {...props} />
}

export function SidebarTrigger() {
  const { mobile, mobileOpen, open, setOpen } = useSidebar()
  const trigger = <Button type="button" size="icon-sm" variant="ghost" aria-label="Toggle Sidebar"
    title="Toggle Sidebar" aria-expanded={mobile ? mobileOpen : open} aria-controls={mobile ? undefined : "app-sidebar"}
    onClick={mobile ? undefined : () => setOpen(!open)}><PanelLeft /></Button>
  return mobile ? <SheetTrigger asChild>{trigger}</SheetTrigger> : trigger
}

export function SidebarHeader({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="sidebar-header" className={cn("shrink-0 p-2", className)} {...props} />
}

export function SidebarContent({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="sidebar-content" className={cn("flex min-h-0 flex-1 flex-col gap-3 overflow-auto py-1", className)} {...props} />
}

export function SidebarFooter({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="sidebar-footer" className={cn("shrink-0 p-2", className)} {...props} />
}

export function SidebarGroup({ as: Component = "div", ...props }: ComponentProps<"div"> & { as?: "div" | "nav" }) {
  return <Component data-slot="sidebar-group" className="min-w-0 px-2" {...props} />
}

export function SidebarGroupLabel(props: ComponentProps<"div">) {
  return <div data-slot="sidebar-group-label" className="flex h-8 items-center px-2 text-xs font-medium text-muted-foreground group-data-[state=collapsed]/sidebar:sr-only" {...props} />
}

export function SidebarMenu(props: ComponentProps<"ul">) {
  return <ul data-slot="sidebar-menu" className="flex min-w-0 flex-col gap-1" {...props} />
}

export function SidebarMenuItem(props: ComponentProps<"li">) {
  return <li data-slot="sidebar-menu-item" {...props} />
}

export function SidebarMenuButton({ asChild, active, tooltip, className, ...props }: ComponentProps<"button"> & {
  asChild?: boolean; active?: boolean; tooltip?: string
}) {
  const { mobile, open } = useSidebar()
  const Component = asChild ? Slot.Root : "button"
  const button = <Component data-slot="sidebar-menu-button" data-active={active} className={cn(
    "flex h-8 w-full min-w-0 items-center gap-2 rounded-md px-2 text-left text-sm outline-none",
    "hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:ring-2 focus-visible:ring-sidebar-ring",
    "data-[active=true]:bg-sidebar-accent data-[active=true]:font-medium data-[active=true]:text-sidebar-accent-foreground",
    "group-data-[state=collapsed]/sidebar:mx-auto group-data-[state=collapsed]/sidebar:size-8 group-data-[state=collapsed]/sidebar:justify-center group-data-[state=collapsed]/sidebar:p-0",
    "[&>svg]:size-4 [&>svg]:shrink-0", className,
  )} {...props} />
  if (!tooltip || mobile || open) return button
  return <Tooltip><TooltipTrigger asChild>{button}</TooltipTrigger><TooltipContent side="right">{tooltip}</TooltipContent></Tooltip>
}
