import type { MouseEvent, ReactNode } from "react"
import { LogOut, type LucideIcon } from "lucide-react"
import { UserAvatar } from "@/components/user-avatar"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Sidebar, SidebarContent, SidebarGroup, SidebarGroupLabel, SidebarHeader, SidebarMenu, SidebarMenuButton, SidebarMenuItem, useSidebar } from "@/components/ui/sidebar"
import type { MeResponse } from "@/lib/types"

type UserMenuProps = { me: MeResponse; onLogout: () => void }

export function NavUser({ me, onLogout }: UserMenuProps) {
  const label = `Account menu for ${me.username}`
  return <DropdownMenu>
    <DropdownMenuTrigger asChild>
      <Button size="icon-sm" variant="ghost" aria-label={label} title={label}><UserAvatar account={me} className="size-6" /></Button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="end" className="min-w-40">
      <DropdownMenuLabel className="max-w-64 truncate">{me.username}</DropdownMenuLabel>
      <DropdownMenuSeparator />
      <DropdownMenuItem onSelect={onLogout}><LogOut />Sign out</DropdownMenuItem>
    </DropdownMenuContent>
  </DropdownMenu>
}

type NavItem = { path: string; title: string; icon: LucideIcon }

export function AppSidebar({ brand, groups, current, navigate }: {
  brand: ReactNode
  groups: { label: string; items: NavItem[] }[]
  current: string
  navigate: (event: MouseEvent<HTMLAnchorElement>, path: string) => boolean
}) {
  const { setMobileOpen } = useSidebar()
  return <Sidebar variant="inset" collapsible="icon">
    <SidebarHeader className="flex h-14 items-center px-4 group-data-[state=collapsed]/sidebar:px-3.5">{brand}</SidebarHeader>
    <SidebarContent aria-label="Admin Console" className="flex min-h-0 flex-1 flex-col gap-3 overflow-auto py-1">
      {groups.map(({ label, items }) => <SidebarGroup key={label}>
        <SidebarGroupLabel>{label}</SidebarGroupLabel>
        <SidebarMenu>
          {items.map(({ path, title, icon: Icon }) => <SidebarMenuItem key={path}>
            <SidebarMenuButton asChild active={current === path} tooltip={title}>
              <a href={path} aria-current={current === path ? "page" : undefined} onClick={(event) => {
                if (navigate(event, path)) setMobileOpen(false)
              }}>
                <Icon /><span className="truncate group-data-[state=collapsed]/sidebar:sr-only">{title}</span>
              </a>
            </SidebarMenuButton>
          </SidebarMenuItem>)}
        </SidebarMenu>
      </SidebarGroup>)}
    </SidebarContent>
  </Sidebar>
}
