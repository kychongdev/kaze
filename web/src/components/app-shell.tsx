import { useState } from "react"
import {
  useMutation,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { Link, Outlet, useLocation, useNavigate } from "@tanstack/react-router"
import {
  ActivityIcon,
  ArchiveIcon,
  BellRingIcon,
  BrushCleaningIcon,
  ChevronsUpDownIcon,
  FolderIcon,
  HistoryIcon,
  KeyRoundIcon,
  LinkIcon,
  type LucideIcon,
  ServerIcon,
  SettingsIcon,
  ShieldUserIcon,
  UsersIcon,
} from "lucide-react"

import { api, can, unwrap } from "@/api/client"
import { meQuery } from "@/api/queries"
import { Logo } from "@/components/logo"
import { useTheme } from "@/components/theme-provider"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarRail,
  SidebarTrigger,
  useSidebar,
} from "@/components/ui/sidebar"

type Area = {
  to:
    | "/servers"
    | "/previews"
    | "/alerts"
    | "/uptime"
    | "/cleanup"
    | "/backups"
    | "/registries"
    | "/audit"
    | "/groups"
    | "/users"
    | "/roles"
    | "/settings"
  label: string
  icon: LucideIcon
}

const SERVERS: Area = { to: "/servers", label: "Servers", icon: ServerIcon }
const PREVIEWS: Area = {
  to: "/previews",
  label: "Previews",
  icon: LinkIcon,
}
const ALERTS: Area = {
  to: "/alerts",
  label: "Alerts",
  icon: BellRingIcon,
}
const UPTIME: Area = {
  to: "/uptime",
  label: "Uptime",
  icon: ActivityIcon,
}
const CLEANUP: Area = {
  to: "/cleanup",
  label: "Cleanup",
  icon: BrushCleaningIcon,
}
const BACKUPS: Area = {
  to: "/backups",
  label: "Backups",
  icon: ArchiveIcon,
}
const REGISTRIES: Area = {
  to: "/registries",
  label: "Registries",
  icon: KeyRoundIcon,
}
const AUDIT: Area = { to: "/audit", label: "Audit log", icon: HistoryIcon }

/** The areas only superadmins can use. Others are not shown a way in. */
const ADMIN_AREAS: Area[] = [
  { to: "/groups", label: "Groups", icon: FolderIcon },
  { to: "/users", label: "Users", icon: UsersIcon },
  { to: "/roles", label: "Roles", icon: ShieldUserIcon },
]

/**
 * Kaze-wide settings: for whoever may change them, and for whoever may
 * install over SSH, who reads the setup script there.
 */
const SETTINGS: Area = {
  to: "/settings",
  label: "Settings",
  icon: SettingsIcon,
}

/** Where the browser remembers whether the sidebar is narrow. */
const SIDEBAR_KEY = "kaze.sidebar"

/**
 * The frame around every signed-in page: the areas of Kaze in a sidebar,
 * the page next to it. The sidebar folds to a strip of icons, and on a
 * phone it is a panel that opens over the page.
 */
export function AppShell() {
  const { data: me } = useSuspenseQuery(meQuery)
  const canSeeSettings =
    can(me, "settings.manage") || can(me, "server.install_ssh")
  const [isOpen, setIsOpen] = useState(
    () => localStorage.getItem(SIDEBAR_KEY) !== "narrow"
  )

  const remember = (open: boolean) => {
    setIsOpen(open)
    localStorage.setItem(SIDEBAR_KEY, open ? "wide" : "narrow")
  }

  return (
    <SidebarProvider open={isOpen} onOpenChange={remember}>
      <a
        href="#content"
        className="sr-only focus:not-sr-only focus:absolute focus:top-2 focus:left-2 focus:z-50 focus:bg-background focus:px-3 focus:py-2 focus:text-sm focus:ring-2 focus:ring-ring"
      >
        Skip to content
      </a>

      <Sidebar collapsible="icon">
        <SidebarHeader>
          <SidebarMenu>
            <SidebarMenuItem>
              <HomeLink />
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarHeader>

        <SidebarContent>
          <nav aria-label="Main">
            <SidebarGroup>
              <SidebarGroupContent>
                <SidebarMenu>
                  <AreaLink area={SERVERS} />
                  {can(me, "preview.view") ? (
                    <AreaLink area={PREVIEWS} />
                  ) : null}
                  {can(me, "alert.view") ? <AreaLink area={ALERTS} /> : null}
                  {can(me, "check.view") || can(me, "check.manage") ? (
                    <AreaLink area={UPTIME} />
                  ) : null}
                  {can(me, "system.prune") ? <AreaLink area={CLEANUP} /> : null}
                  {can(me, "backup.view") ? <AreaLink area={BACKUPS} /> : null}
                  {can(me, "registry.view") ? (
                    <AreaLink area={REGISTRIES} />
                  ) : null}
                  {can(me, "audit.view") ? <AreaLink area={AUDIT} /> : null}
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>

            {me.user.is_superadmin || canSeeSettings ? (
              <SidebarGroup>
                <SidebarGroupLabel>Administration</SidebarGroupLabel>
                <SidebarGroupContent>
                  <SidebarMenu>
                    {me.user.is_superadmin
                      ? ADMIN_AREAS.map((area) => (
                          <AreaLink key={area.to} area={area} />
                        ))
                      : null}
                    {canSeeSettings ? <AreaLink area={SETTINGS} /> : null}
                  </SidebarMenu>
                </SidebarGroupContent>
              </SidebarGroup>
            ) : null}
          </nav>
        </SidebarContent>

        <SidebarFooter>
          <AccountMenu />
        </SidebarFooter>
        <SidebarRail />
      </Sidebar>

      <SidebarInset className="min-w-0">
        <header className="flex h-12 shrink-0 items-center gap-2 border-b px-2 sm:px-4">
          <SidebarTrigger className="max-md:size-11" />
          {/* On a phone the sidebar is closed, so the bar says where you are. */}
          <Link
            to="/servers"
            className="flex h-11 items-center gap-2 font-heading text-base font-semibold md:hidden"
          >
            <Logo />
            Kaze
          </Link>
        </header>

        {/* Tables drop columns by the width of this area, not of the
            window: the sidebar takes its share of the window. */}
        <div
          id="content"
          className="@container/page mx-auto w-full max-w-7xl flex-1 px-4 py-6 sm:px-6 sm:py-8"
        >
          <Outlet />
        </div>
      </SidebarInset>
    </SidebarProvider>
  )
}

function HomeLink() {
  const { setOpenMobile } = useSidebar()

  return (
    <SidebarMenuButton
      render={<Link to="/servers" />}
      className="font-heading text-base font-semibold max-md:h-11"
      onClick={() => setOpenMobile(false)}
    >
      <Logo />
      <span>Kaze</span>
    </SidebarMenuButton>
  )
}

function AreaLink({ area }: { area: Area }) {
  const { setOpenMobile } = useSidebar()
  // A page inside an area, such as one server, still belongs to the area.
  const isCurrent = useLocation({
    select: (location) =>
      location.pathname === area.to ||
      location.pathname.startsWith(`${area.to}/`),
  })

  return (
    <SidebarMenuItem>
      <SidebarMenuButton
        render={<Link to={area.to} />}
        isActive={isCurrent}
        tooltip={area.label}
        // The current area is marked in the accent red: a line, the icon and
        // a faint tint, plus weight. The label keeps the normal text colour,
        // because light text on the red would be too faint to read.
        className="max-md:h-11 data-active:bg-sidebar-primary/10 data-active:shadow-[inset_3px_0_0_var(--sidebar-primary)] data-active:[&_svg]:text-sidebar-primary"
        // On a phone the panel covers the page: get out of the way.
        onClick={() => setOpenMobile(false)}
      >
        <area.icon aria-hidden="true" />
        <span>{area.label}</span>
      </SidebarMenuButton>
    </SidebarMenuItem>
  )
}

function AccountMenu() {
  const { data: me } = useSuspenseQuery(meQuery)
  const { theme, setTheme } = useTheme()
  const { isMobile } = useSidebar()
  const queryClient = useQueryClient()
  const navigate = useNavigate()

  const signOut = useMutation({
    mutationFn: () => unwrap(api.POST("/auth/logout")),
    // Whatever the server said, this browser forgets what it knew.
    onSettled: async () => {
      queryClient.clear()
      await navigate({ to: "/login" })
    },
  })

  return (
    <SidebarMenu>
      <SidebarMenuItem>
        <DropdownMenu>
          <DropdownMenuTrigger
            render={
              <SidebarMenuButton
                size="lg"
                tooltip="Your account"
                className="group-data-[collapsible=icon]:justify-center"
              />
            }
          >
            <span
              aria-hidden="true"
              className="flex size-8 shrink-0 items-center justify-center bg-sidebar-accent font-heading text-sm font-semibold uppercase"
            >
              {me.user.name.trim().charAt(0) || "?"}
            </span>
            <span className="grid min-w-0 flex-1 leading-tight group-data-[collapsible=icon]:hidden">
              <span className="truncate font-medium">{me.user.name}</span>
              <span className="truncate text-xs text-sidebar-foreground/70">
                {me.user.email}
              </span>
            </span>
            <ChevronsUpDownIcon
              aria-hidden="true"
              className="ml-auto group-data-[collapsible=icon]:hidden"
            />
          </DropdownMenuTrigger>
          <DropdownMenuContent
            side={isMobile ? "top" : "right"}
            align="end"
            className="min-w-56"
          >
            <DropdownMenuGroup>
              <DropdownMenuLabel className="truncate font-normal tracking-normal normal-case">
                {me.user.email}
              </DropdownMenuLabel>
            </DropdownMenuGroup>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuLabel>Theme</DropdownMenuLabel>
              <DropdownMenuRadioGroup
                value={theme}
                onValueChange={(value) => setTheme(value as typeof theme)}
              >
                <DropdownMenuRadioItem value="light">
                  Light
                </DropdownMenuRadioItem>
                <DropdownMenuRadioItem value="dark">Dark</DropdownMenuRadioItem>
                <DropdownMenuRadioItem value="system">
                  Same as system
                </DropdownMenuRadioItem>
              </DropdownMenuRadioGroup>
            </DropdownMenuGroup>
            <DropdownMenuSeparator />
            <DropdownMenuGroup>
              <DropdownMenuItem
                disabled={signOut.isPending}
                onClick={() => signOut.mutate()}
              >
                Sign out
              </DropdownMenuItem>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      </SidebarMenuItem>
    </SidebarMenu>
  )
}
