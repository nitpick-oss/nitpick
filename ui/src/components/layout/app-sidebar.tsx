import { BellIcon, CpuIcon, DatabaseIcon, FlameIcon, GaugeIcon, InboxIcon, NetworkIcon, PackageIcon, PlugIcon, PlugZapIcon, ReceiptTextIcon, KeyRoundIcon, ScaleIcon, ScrollTextIcon, SlidersHorizontalIcon, ServerIcon, ShieldAlertIcon, ShieldCheckIcon, UsersIcon, FolderGitIcon, LightbulbIcon, GitPullRequestArrowIcon, LayoutDashboardIcon, ListChecksIcon, ExternalLinkIcon } from 'lucide-react'
import mark from '@/assets/mark.svg'
import { matchPath, NavLink, useLocation } from 'react-router'
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarRail,
} from '@/components/ui/sidebar'
import { canAdminister, hasComponent, hasRole, session } from '@/lib/session'
import { UserMenu } from './user-menu'

type Item = { to: string; label: string; icon: typeof FlameIcon; end?: boolean }

const insights: Item[] = [
  { to: '/insights', label: 'Overview', icon: LayoutDashboardIcon, end: true },
  { to: '/insights/hotspots', label: 'Hotspots', icon: FlameIcon },
  { to: '/insights/findings', label: 'Findings', icon: ListChecksIcon },
  { to: '/insights/reviews', label: 'Reviews', icon: GitPullRequestArrowIcon },
  { to: '/insights/repos', label: 'Repositories', icon: FolderGitIcon },
  { to: '/insights/learnings', label: 'Learnings', icon: LightbulbIcon },
  { to: '/insights/packages', label: 'Packages', icon: PackageIcon },
  { to: '/insights/vulnerabilities', label: 'Vulnerabilities', icon: ShieldAlertIcon },
  { to: '/insights/rules', label: 'Rules', icon: ScaleIcon },
  { to: '/insights/relationships', label: 'Relationships', icon: NetworkIcon },
  { to: '/insights/mcp', label: 'MCP', icon: PlugIcon },
]
const notary: Item[] = [{ to: '/notary', label: 'Records', icon: DatabaseIcon, end: false }]
const gateway: Item[] = [
  { to: '/gateway/providers', label: 'Providers', icon: PlugZapIcon },
  { to: '/gateway/models', label: 'Models and prices', icon: CpuIcon },
  { to: '/gateway/budgets', label: 'Budgets', icon: GaugeIcon },
  { to: '/gateway/requests', label: 'Requests', icon: InboxIcon },
  { to: '/gateway/usage', label: 'Usage', icon: ReceiptTextIcon },
]
const admin: Item[] = [
  { to: '/admin/access', label: 'Access', icon: ShieldCheckIcon },
  { to: '/admin/users', label: 'Users', icon: UsersIcon },
  { to: '/admin/tokens', label: 'Tokens', icon: KeyRoundIcon },
  { to: '/admin/audit', label: 'Audit log', icon: ScrollTextIcon },
  { to: '/admin/notifications', label: 'Notifications', icon: BellIcon },
  { to: '/admin/settings', label: 'Settings', icon: SlidersHorizontalIcon },
  { to: '/admin/system', label: 'System', icon: ServerIcon },
]

// The period and repository the reader chose follow them from page to page.
const KEEP = ['days', 'repo']

export function AppSidebar() {
  const { search } = useLocation()
  const keep = new URLSearchParams(search)
  const carried = new URLSearchParams()
  for (const k of KEEP) if (keep.get(k)) carried.set(k, keep.get(k)!)
  const suffix = carried.toString() ? `?${carried}` : ''

  const groups = [
    hasComponent('insights') && hasRole('insights') ? { label: 'Insights', items: insights, carry: true } : null,
    hasComponent('notary') && hasRole('authoritative') ? { label: 'Notary', items: notary, carry: false } : null,
    canAdminister() && hasComponent('gateway') ? { label: 'Model gateway', items: gateway, carry: false } : null,
    canAdminister() ? { label: 'Administration', items: admin, carry: false } : null,
  ].filter((g) => g !== null)

  return (
    <Sidebar collapsible="icon">
      <SidebarHeader>
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton size="lg" render={<NavLink to="/" />} tooltip="nitpick">
              {/* The mark has no tile of its own, so it needs none of the clipping the old square logo got: it sits
                  in the same 32px box the nav icons centre in, at 24px, and nothing crops it. */}
              <span className="grid size-8 shrink-0 place-items-center">
                <img src={mark} alt="" className="size-6" />
              </span>
              <span className="grid flex-1 text-left leading-tight">
                <span className="truncate text-sm font-semibold tracking-tight">nitpick</span>
                <span className="text-muted-foreground truncate text-xs">Review hub</span>
              </span>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>
      <SidebarContent>
        {groups.map((g) => (
          <SidebarGroup key={g.label}>
            <SidebarGroupLabel>{g.label}</SidebarGroupLabel>
            <SidebarGroupContent>
              <SidebarMenu>
                {g.items.map((item) => (
                  <SidebarMenuItem key={item.to}>
                    <NavItem item={item} suffix={g.carry ? suffix : ''} />
                  </SidebarMenuItem>
                ))}
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
        ))}
        {session.links.length > 0 && (
          <SidebarGroup>
            <SidebarGroupLabel>Applications</SidebarGroupLabel>
            <SidebarGroupContent>
              <SidebarMenu>
                {session.links.map((l) => (
                  <SidebarMenuItem key={l.url}>
                    {/* A plain anchor, not a router link: the target is another application, opened in this tab. */}
                    <SidebarMenuButton tooltip={l.name} render={<a href={l.url} aria-label={`Open ${l.name}`} />}>
                      <ExternalLinkIcon />
                      <span>{l.name}</span>
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                ))}
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
        )}
        {groups.length === 0 && session.links.length === 0 && (
          <p className="text-muted-foreground px-4 py-3 text-sm group-data-[collapsible=icon]:hidden">
            This account holds no role that opens a page.
          </p>
        )}
      </SidebarContent>
      <SidebarFooter>
        <UserMenu />
      </SidebarFooter>
      <SidebarRail />
    </Sidebar>
  )
}

function NavItem({ item, suffix }: { item: Item; suffix: string }) {
  const { pathname } = useLocation()
  const active = matchPath({ path: item.to, end: item.end ?? false }, pathname) !== null
  return (
    <SidebarMenuButton isActive={active} tooltip={item.label} render={<NavLink to={`${item.to}${suffix}`} end={item.end} />}>
      <item.icon />
      <span>{item.label}</span>
    </SidebarMenuButton>
  )
}
