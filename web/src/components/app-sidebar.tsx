import { ChevronsUpDown, LogOut, type LucideIcon } from "lucide-react"
import { NavLink } from "react-router"
import { Brand } from "@/components/brand"
import { UserAvatar } from "@/components/user-avatar"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Sidebar, SidebarContent, SidebarFooter, SidebarGroup, SidebarGroupLabel, SidebarHeader, SidebarMenu, SidebarMenuButton, SidebarMenuItem, useSidebar } from "@/components/ui/sidebar"
import type { MeResponse } from "@/lib/types"

type UserMenuProps = { me: MeResponse; onLogout: () => void }

function NavUser({ me, onLogout }: UserMenuProps) {
  const label = `Account menu for ${me.username}`
  const { mobile } = useSidebar()
  return <DropdownMenu>
    <DropdownMenuTrigger asChild>
      <SidebarMenuButton type="button" aria-label={label} title={label} className="h-10 data-[state=open]:bg-sidebar-accent">
        <UserAvatar account={me} className="size-6 shrink-0" />
        <span className="flex-1 truncate group-data-[state=collapsed]/sidebar:sr-only">{me.username}</span>
        <ChevronsUpDown className="ml-auto text-muted-foreground group-data-[state=collapsed]/sidebar:hidden" />
      </SidebarMenuButton>
    </DropdownMenuTrigger>
    <DropdownMenuContent side={mobile ? "top" : "right"} align="end" sideOffset={8} className="min-w-40">
      <DropdownMenuLabel className="max-w-64">
        <div className="truncate">{me.username}</div>
        {me.email && <div className="truncate text-xs font-normal text-muted-foreground">{me.email}</div>}
      </DropdownMenuLabel>
      <DropdownMenuSeparator />
      <DropdownMenuItem onSelect={onLogout}><LogOut />Sign out</DropdownMenuItem>
    </DropdownMenuContent>
  </DropdownMenu>
}

type NavItem = { path: string; title: string; icon: LucideIcon }

export function AppSidebar({ groups, me, onLogout }: UserMenuProps & {
  groups: { label: string; items: NavItem[] }[]
}) {
  const { setMobileOpen } = useSidebar()
  return <Sidebar variant="inset" collapsible="icon">
    <SidebarHeader className="flex h-14 items-center px-4 group-data-[state=collapsed]/sidebar:px-3.5"><Brand compact /></SidebarHeader>
    <SidebarContent>
      {groups.map(({ label, items }) => <SidebarGroup key={label} as="nav" aria-label={label}>
        <SidebarGroupLabel>{label}</SidebarGroupLabel>
        <SidebarMenu>
          {items.map(({ path, title, icon: Icon }) => <SidebarMenuItem key={path}>
            <SidebarMenuButton asChild tooltip={title} className="aria-[current=page]:bg-sidebar-accent aria-[current=page]:font-medium aria-[current=page]:text-sidebar-accent-foreground">
              <NavLink to={path} onClick={(event) => {
                if (event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) setMobileOpen(false)
              }}>
                <Icon /><span className="truncate group-data-[state=collapsed]/sidebar:sr-only">{title}</span>
              </NavLink>
            </SidebarMenuButton>
          </SidebarMenuItem>)}
        </SidebarMenu>
      </SidebarGroup>)}
    </SidebarContent>
    <SidebarFooter><SidebarMenu><SidebarMenuItem><NavUser me={me} onLogout={onLogout} /></SidebarMenuItem></SidebarMenu></SidebarFooter>
  </Sidebar>
}
