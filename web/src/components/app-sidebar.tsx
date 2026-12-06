import { Check, ChevronsUpDown, LogOut, Settings, UsersRound, type LucideIcon } from "lucide-react"
import { useState } from "react"
import { PersonalSettings } from "@/components/personal-settings"
import { NavLink } from "react-router"
import { Brand } from "@/components/brand"
import { GroupName } from "@/components/dashboard"
import { UserAvatar } from "@/components/user-avatar"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Sidebar, SidebarContent, SidebarFooter, SidebarGroup, SidebarGroupLabel, SidebarHeader, SidebarMenu, SidebarMenuButton, SidebarMenuItem, useSidebar } from "@/components/ui/sidebar"
import type { GroupScope } from "@/lib/groups"
import type { MeResponse } from "@/lib/types"

type UserMenuProps = { me: MeResponse; onLogout: () => void }

// GroupSwitcher selects the group the dashboard acts under until the next sign-in.
function GroupSwitcher({ scope }: { scope: GroupScope }) {
  const { mobile } = useSidebar()
  const active = scope.memberships.find((membership) => membership.id === scope.group)
  const label = active ? `Group ${active.display_name}` : scope.pending ? "Group" : scope.memberships.length ? "Select group" : "No group"
  return <SidebarMenu><SidebarMenuItem>
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <SidebarMenuButton type="button" data-group-switcher aria-label={label} title={label} disabled={!scope.memberships.length}
          className="h-10 data-[state=open]:bg-sidebar-accent">
          <UsersRound />
          <span className="flex-1 truncate group-data-[state=collapsed]/sidebar:sr-only">{active?.display_name ?? label}</span>
          <ChevronsUpDown className="text-muted-foreground group-data-[state=collapsed]/sidebar:hidden" />
        </SidebarMenuButton>
      </DropdownMenuTrigger>
      <DropdownMenuContent data-group-switcher side={mobile ? "bottom" : "right"} align="start" sideOffset={8} className="min-w-48">
        {scope.memberships.map((membership) => <DropdownMenuItem key={membership.id} className="gap-3" onSelect={() => scope.select(membership.id)}>
          <GroupName name={membership.display_name} id={membership.id} className="flex-1" />
          <span className="ml-auto flex items-center gap-2 text-xs text-muted-foreground">
            {membership.status === "archived" && "archived"}
            {membership.default && "default"}
            {membership.id === active?.id && <Check className="text-foreground" />}
          </span>
        </DropdownMenuItem>)}
      </DropdownMenuContent>
    </DropdownMenu>
  </SidebarMenuItem></SidebarMenu>
}

function NavUser({ me, onLogout }: UserMenuProps) {
  const [settings, setSettings] = useState(false)
  const label = `Account menu for ${me.username}`
  const { mobile } = useSidebar()
  return <><DropdownMenu>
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
      <DropdownMenuItem onSelect={() => setSettings(true)}><Settings />Personal settings</DropdownMenuItem>
      <DropdownMenuItem onSelect={onLogout}><LogOut />Sign out</DropdownMenuItem>
    </DropdownMenuContent>
  </DropdownMenu>
    {settings && <PersonalSettings onClose={() => setSettings(false)} />}
  </>
}

type NavItem = { path: string; title: string; icon: LucideIcon }

export function AppSidebar({ groups, me, scope, onLogout }: UserMenuProps & {
  groups: { label: string; items: NavItem[] }[]
  // A scope is given when the account may act under a group.
  scope?: GroupScope
}) {
  const { setMobileOpen } = useSidebar()
  return <Sidebar collapsible="icon">
    <SidebarHeader className="flex h-14 shrink-0 justify-center border-b px-4 group-data-[state=collapsed]/sidebar:px-3.5"><Brand compact /></SidebarHeader>
    <SidebarContent>
      {scope && <div className="px-2"><GroupSwitcher scope={scope} /></div>}
      {groups.map(({ label, items }) => <SidebarGroup key={label} as="nav" aria-label={label}>
        <SidebarGroupLabel>{label}</SidebarGroupLabel>
        <SidebarMenu>
          {items.map(({ path, title, icon: Icon }) => <SidebarMenuItem key={path}>
            <SidebarMenuButton asChild tooltip={title} className="aria-[current=page]:bg-sidebar-accent aria-[current=page]:font-medium aria-[current=page]:text-accent-brand">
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
