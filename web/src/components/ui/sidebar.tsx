import { createContext, useContext, useEffect, useState, type ComponentProps, type ReactNode } from "react"
import { PanelLeft } from "lucide-react"
import { Slot } from "radix-ui"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetDescription, SheetTitle, SheetTrigger } from "@/components/ui/sheet"
import { cn } from "@/lib/utils"

const mobileQuery = "(width < 48rem)"
const SidebarContext = createContext<{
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
  const [mobile, setMobile] = useState(() => window.matchMedia?.(mobileQuery).matches ?? false)
  const [mobileOpen, setMobileOpen] = useState(false)
  useEffect(() => {
    const viewport = window.matchMedia?.(mobileQuery)
    if (!viewport) return
    const update = () => { setMobile(viewport.matches); setMobileOpen(false) }
    viewport.addEventListener("change", update)
    return () => viewport.removeEventListener("change", update)
  }, [])

  return <SidebarContext.Provider value={{ mobile, mobileOpen, setMobileOpen }}>
    <Sheet open={mobileOpen} onOpenChange={setMobileOpen}>
      <div data-slot="sidebar-wrapper" className="flex min-h-dvh w-full bg-canvas">{children}</div>
    </Sheet>
  </SidebarContext.Provider>
}

// The rail: a fixed 232px navigation column on the desktop, an off-canvas sheet on the phone.
export function Sidebar({ children }: { children: ReactNode }) {
  const { mobile } = useSidebar()
  if (mobile) return <SheetContent side="left" overlay className="w-60 gap-0 bg-surface p-0 text-ink">
    <SheetTitle className="sr-only">Navigation</SheetTitle>
    <SheetDescription className="sr-only">Hephaestus navigation</SheetDescription>
    {children}
  </SheetContent>
  return <aside id="app-sidebar" data-slot="sidebar" data-state="expanded"
    className="sticky top-0 hidden h-dvh w-58 shrink-0 flex-col border-r border-line bg-surface text-ink md:flex">{children}</aside>
}

export function SidebarInset({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="sidebar-inset" className={cn("min-w-0 flex-1 bg-canvas", className)} {...props} />
}

// Only the phone gets a trigger; the desktop rail is always there.
export function SidebarTrigger() {
  const { mobileOpen, setMobileOpen } = useSidebar()
  return <SheetTrigger asChild>
    <Button type="button" size="icon" variant="ghost" aria-label="Open navigation"
      aria-expanded={mobileOpen} onClick={() => setMobileOpen(true)}><PanelLeft /></Button>
  </SheetTrigger>
}

export function SidebarHeader({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="sidebar-header" className={cn("shrink-0 p-2", className)} {...props} />
}

export function SidebarContent({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="sidebar-content" className={cn("flex min-h-0 flex-1 flex-col gap-4 overflow-auto px-2 py-2", className)} {...props} />
}

export function SidebarFooter({ className, ...props }: ComponentProps<"div">) {
  return <div data-slot="sidebar-footer" className={cn("shrink-0 p-2", className)} {...props} />
}

export function SidebarGroup({ as: Component = "div", ...props }: ComponentProps<"div"> & { as?: "div" | "nav" }) {
  return <Component data-slot="sidebar-group" className="grid gap-0.5" {...props} />
}

export function SidebarGroupLabel(props: ComponentProps<"div">) {
  return <div data-slot="sidebar-group-label" className="flex items-center px-2 pt-1 pb-1 text-xs text-ink-2" {...props} />
}

export function SidebarMenu(props: ComponentProps<"ul">) {
  return <ul data-slot="sidebar-menu" className="flex min-w-0 flex-col gap-0.5" {...props} />
}

export function SidebarMenuItem(props: ComponentProps<"li">) {
  return <li data-slot="sidebar-menu-item" {...props} />
}

export function SidebarMenuButton({ asChild, active, className, ...props }: ComponentProps<"button"> & {
  asChild?: boolean; active?: boolean
}) {
  const Component = asChild ? Slot.Root : "button"
  return <Component data-slot="sidebar-menu-button" data-active={active} className={cn(
    "flex h-8 w-full min-w-0 items-center gap-2 rounded-md px-2 text-left text-sm outline-none",
    "hover:bg-sunken focus-visible:ring-2 focus-visible:ring-accent",
    "aria-[current=page]:bg-accent-wash aria-[current=page]:font-medium aria-[current=page]:text-accent-ink",
    "[&>svg]:size-4 [&>svg]:shrink-0", className,
  )} {...props} />
}
