import { Check, ChevronsUpDown, LogOut, RefreshCw, Search, Settings, UsersRound, type LucideIcon } from "lucide-react"
import { useState, type MouseEvent } from "react"
import { Brand } from "@/components/brand"
import { GroupName } from "@/components/dashboard"
import { PersonalSettings } from "@/components/personal-settings"
import { ThemeSwitcher } from "@/components/theme-switcher"
import { NavLink } from "react-router"
import { UserAvatar } from "@/components/user-avatar"
import { Button } from "@/components/ui/button"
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
          className="data-[state=open]:bg-sunken">
          <UsersRound />
          <span className="flex-1 truncate">{active?.display_name ?? label}</span>
          <ChevronsUpDown className="text-ink-2" />
        </SidebarMenuButton>
      </DropdownMenuTrigger>
      <DropdownMenuContent data-group-switcher side={mobile ? "bottom" : "right"} align="start" sideOffset={8} className="min-w-48">
        {scope.memberships.map((membership) => <DropdownMenuItem key={membership.id} className="gap-3" onSelect={() => scope.select(membership.id)}>
          <GroupName name={membership.display_name} id={membership.id} className="flex-1" />
          <span className="ml-auto flex items-center gap-2 text-xs text-muted-foreground">
            {membership.status === "archived" && "archived"}
            {membership.default && "default"}
            {membership.id === active?.id && <Check className="text-ink" />}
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
      <SidebarMenuButton type="button" aria-label={label} title={label} className="data-[state=open]:bg-sunken">
        <UserAvatar account={me} className="size-6 shrink-0" />
        <span className="flex-1 truncate font-medium">{me.username}</span>
        <ChevronsUpDown className="text-ink-2" />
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

export function AppSidebar({ groups, me, scope, onLogout, onRefresh, dark, onTheme, onSearch }: UserMenuProps & {
  groups: { label: string; items: NavItem[] }[]
  // A scope is given when the account may act under a group.
  scope?: GroupScope
  onRefresh: () => void
  dark: boolean
  onTheme: () => void
  onSearch: () => void
}) {
  const { setMobileOpen } = useSidebar()
  // Plain left clicks navigate; the mobile sheet closes so the page shows.
  const close = (event: MouseEvent<HTMLAnchorElement>) => {
    if (event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) setMobileOpen(false)
  }
  return <Sidebar>
    <SidebarHeader className="grid gap-1">
      <SidebarMenu><SidebarMenuItem>
        <SidebarMenuButton asChild className="px-1.5">
          <NavLink to="/overview" onClick={close} className="hover:bg-sunken"><Brand /></NavLink>
        </SidebarMenuButton>
      </SidebarMenuItem></SidebarMenu>
      <SidebarMenu><SidebarMenuItem>
        <SidebarMenuButton type="button" onClick={onSearch} aria-label="Search" aria-keyshortcuts="Control+K Meta+K" title="Search">
          <Search /><span className="flex-1">Search</span>
          <kbd className="rounded-xs border border-line bg-surface px-1 py-0.5 font-mono text-xs font-medium text-ink-2">⌘K</kbd>
        </SidebarMenuButton>
      </SidebarMenuItem></SidebarMenu>
      {scope && <GroupSwitcher scope={scope} />}
    </SidebarHeader>
    <SidebarContent>
      {groups.map(({ label, items }) => <SidebarGroup key={label} as="nav" aria-label={label}>
        <SidebarGroupLabel>{label}</SidebarGroupLabel>
        <SidebarMenu>
          {items.map(({ path, title, icon: Icon }) => <SidebarMenuItem key={path}>
            <SidebarMenuButton asChild>
              <NavLink to={path} onClick={close}>
                <Icon /><span className="truncate">{title}</span>
              </NavLink>
            </SidebarMenuButton>
          </SidebarMenuItem>)}
        </SidebarMenu>
      </SidebarGroup>)}
    </SidebarContent>
    <SidebarFooter className="grid gap-1">
      <div className="flex items-center gap-0.5">
        <Button type="button" size="icon" variant="ghost" aria-label="Refresh" title="Refresh" onClick={onRefresh}><RefreshCw /></Button>
        <ThemeSwitcher dark={dark} onTheme={onTheme} />
      </div>
      <SidebarMenu><SidebarMenuItem><NavUser me={me} onLogout={onLogout} /></SidebarMenuItem></SidebarMenu>
    </SidebarFooter>
  </Sidebar>
}
