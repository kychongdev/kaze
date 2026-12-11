import { lazy, Suspense } from "react"
import { QueryCache, QueryClient } from "@tanstack/react-query"
import {
  createRootRouteWithContext,
  createRoute,
  createRouter,
  Link,
  Outlet,
  redirect,
} from "@tanstack/react-router"

import { api, ApiError, isStatus } from "@/api/client"
import { meQuery } from "@/api/queries"
import { AppShell } from "@/components/app-shell"
import { AuthFrame } from "@/components/auth-frame"
import { LoadError } from "@/components/states"
import { buttonVariants } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { dayOf, type AuditFilter } from "@/lib/audit"
import { logViewOf, type LogView } from "@/lib/log-view"
import { safePath } from "@/lib/safe-path"
import { usePageTitle } from "@/lib/use-page-title"
import { ALERT_TABS, AlertsPage, type AlertTab } from "@/pages/alerts"
import { BackupsPage } from "@/pages/backups"
import { RegistriesPage } from "@/pages/registries"
import { CleanupPage } from "@/pages/cleanup"
import { UptimePage } from "@/pages/uptime"
import { UptimeCheckPage } from "@/pages/uptime-check"
import { AuditPage } from "@/pages/audit"
import {
  CONTAINER_TABS,
  ContainerPage,
  type ContainerTab,
} from "@/pages/container"
import { ComposeNewPage } from "@/pages/compose-new"
import { ComposeProjectPage } from "@/pages/compose-project"
import { ComposeProjectsPage } from "@/pages/compose-projects"
import { ContainerEditPage } from "@/pages/container-edit"
import { GroupsPage } from "@/pages/groups"
import { ImagesPage } from "@/pages/images"
import { LoginPage } from "@/pages/login"
import { PreviewsPage } from "@/pages/previews"
import { RolePage } from "@/pages/role"
import { RolesPage } from "@/pages/roles"
import { METRICS_RANGES, type MetricsRange } from "@/lib/metrics"
import { ServerPage } from "@/pages/server"
import { ServerMetricsPage } from "@/pages/server-metrics"
import { ServerTerminalPage } from "@/pages/server-terminal"
import { ServersPage } from "@/pages/servers"
import { SettingsPage } from "@/pages/settings"
import { UserPage } from "@/pages/user"
import { UsersPage } from "@/pages/users"

// The setup page is opened once per person and brings the QR code library
// with it, so it is fetched only when a setup link is opened.
const SetupPage = lazy(() =>
  import("@/pages/setup").then((module) => ({ default: module.SetupPage }))
)

const UNAUTHORIZED = 401

export const queryClient = new QueryClient({
  queryCache: new QueryCache({
    // A session can end while a page is open. The next answer that says so
    // sends the user to the sign-in page and back to where they were.
    onError: (error) => {
      const isOnSignIn = window.location.pathname === "/login"

      if (isStatus(error, UNAUTHORIZED) && !isOnSignIn) {
        queryClient.clear()
        void router.navigate({
          to: "/login",
          search: {
            redirect: window.location.pathname + window.location.search,
          },
        })
      }
    },
  }),
  defaultOptions: {
    queries: {
      // Asking again does not change an answer like "not found" or "not allowed".
      retry: (failures, error) =>
        failures < 2 &&
        !(
          error instanceof ApiError &&
          error.status >= 400 &&
          error.status < 500
        ),
      staleTime: 2000,
    },
  },
})

const rootRoute = createRootRouteWithContext<{ queryClient: QueryClient }>()({
  component: Outlet,
  notFoundComponent: NotFound,
})

type LoginSearch = { redirect?: string; ready?: boolean }

const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/login",
  validateSearch: (search: Record<string, unknown>): LoginSearch => ({
    redirect: typeof search.redirect === "string" ? search.redirect : undefined,
    ready: search.ready === true || search.ready === "true" ? true : undefined,
  }),
  // Someone already signed in has nothing to do here. Asked directly, not
  // through the query cache: its "session ended" handler must not see the
  // 401 of someone who is not signed in. Any failure shows the form, so a
  // broken server never hides the sign-in page.
  beforeLoad: async ({ context, search }) => {
    const me = await api
      .GET("/auth/me")
      .then(({ data }) => data)
      .catch(() => undefined)

    if (me) {
      context.queryClient.setQueryData(meQuery.queryKey, me)
      throw redirect({ href: safePath(search.redirect), replace: true })
    }
  },
  component: function LoginRoute() {
    const search = loginRoute.useSearch()

    return (
      <LoginPage
        redirectTo={search.redirect}
        isNewAccount={search.ready === true}
      />
    )
  },
})

const setupRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/setup/$token",
  component: function SetupRoute() {
    const { token } = setupRoute.useParams()

    return (
      <Suspense fallback={<PageLoading label="Loading" />}>
        <SetupPage token={token} />
      </Suspense>
    )
  },
})

/** Everything under this route needs a signed-in user. */
const appRoute = createRoute({
  getParentRoute: () => rootRoute,
  id: "app",
  beforeLoad: async ({ context, location }) => {
    try {
      await context.queryClient.ensureQueryData(meQuery)
    } catch (error) {
      if (isStatus(error, UNAUTHORIZED)) {
        throw redirect({ to: "/login", search: { redirect: location.href } })
      }

      throw error
    }
  },
  component: AppShell,
  pendingComponent: () => <PageLoading label="Loading Kaze" />,
  errorComponent: ({ error, reset }) => (
    <AuthFrame title="Kaze could not start">
      <LoadError
        title="Your account could not be loaded"
        error={error}
        onRetry={reset}
      />
    </AuthFrame>
  ),
})

const indexRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/",
  beforeLoad: () => {
    throw redirect({ to: "/servers" })
  },
})

const serversRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/servers",
  component: ServersPage,
})

const serverRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/servers/$serverId",
  component: function ServerRoute() {
    const { serverId } = serverRoute.useParams()

    return <ServerPage key={serverId} serverId={serverId} />
  },
})

const serverTerminalRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/servers/$serverId/terminal",
  component: function ServerTerminalRoute() {
    const { serverId } = serverTerminalRoute.useParams()

    return <ServerTerminalPage key={serverId} serverId={serverId} />
  },
})

const serverMetricsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/servers/$serverId/metrics",
  validateSearch: (
    search: Record<string, unknown>
  ): { range?: MetricsRange } => ({
    range: METRICS_RANGES.find((range) => range === search.range),
  }),
  component: function ServerMetricsRoute() {
    const { serverId } = serverMetricsRoute.useParams()
    const { range } = serverMetricsRoute.useSearch()

    return (
      <ServerMetricsPage
        key={serverId}
        serverId={serverId}
        range={range ?? "live"}
      />
    )
  },
})

const composeProjectsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/servers/$serverId/compose",
  component: function ComposeProjectsRoute() {
    const { serverId } = composeProjectsRoute.useParams()

    return <ComposeProjectsPage key={serverId} serverId={serverId} />
  },
})

// Not under /compose/, where "new" would hide a project of that name.
const composeNewRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/servers/$serverId/new-compose-project",
  component: function ComposeNewRoute() {
    const { serverId } = composeNewRoute.useParams()

    return <ComposeNewPage key={serverId} serverId={serverId} />
  },
})

const composeProjectRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/servers/$serverId/compose/$name",
  component: function ComposeProjectRoute() {
    const { serverId, name } = composeProjectRoute.useParams()

    return (
      <ComposeProjectPage
        key={`${serverId}/${name}`}
        serverId={serverId}
        name={name}
      />
    )
  },
})

const containerRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/servers/$serverId/containers/$containerId",
  // The log's view is kept beside the tab, so a link can open a container's
  // log between two times.
  validateSearch: (
    search: Record<string, unknown>
  ): { tab?: ContainerTab } & LogView => ({
    tab: CONTAINER_TABS.find((tab) => tab === search.tab),
    ...logViewOf(search),
  }),
  component: function ContainerRoute() {
    const { serverId, containerId } = containerRoute.useParams()
    const { tab, ...logView } = containerRoute.useSearch()

    return (
      <ContainerPage
        key={`${serverId}/${containerId}`}
        serverId={serverId}
        containerId={containerId}
        tab={tab ?? "logs"}
        logView={logView}
      />
    )
  },
})

const containerEditRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/servers/$serverId/containers/$containerId/edit",
  component: function ContainerEditRoute() {
    const { serverId, containerId } = containerEditRoute.useParams()

    return (
      <ContainerEditPage
        key={`${serverId}/${containerId}`}
        serverId={serverId}
        containerId={containerId}
      />
    )
  },
})

const imagesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/servers/$serverId/images",
  component: function ImagesRoute() {
    const { serverId } = imagesRoute.useParams()

    return <ImagesPage key={serverId} serverId={serverId} />
  },
})

const previewsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/previews",
  component: PreviewsPage,
})

const alertsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/alerts",
  validateSearch: (search: Record<string, unknown>): { tab?: AlertTab } => ({
    tab: ALERT_TABS.find((tab) => tab === search.tab),
  }),
  component: function AlertsRoute() {
    const { tab } = alertsRoute.useSearch()

    return <AlertsPage tab={tab ?? "alerts"} />
  },
})

const uptimeRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/uptime",
  component: UptimePage,
})

const uptimeCheckRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/uptime/$checkId",
  component: function UptimeCheckRoute() {
    const { checkId } = uptimeCheckRoute.useParams()

    return <UptimeCheckPage key={checkId} checkId={checkId} />
  },
})

const cleanupRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/cleanup",
  component: CleanupPage,
})

const backupsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/backups",
  component: BackupsPage,
})

const registriesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/registries",
  component: RegistriesPage,
})

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

const auditRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/audit",
  // Anything in the address that is not a usable filter is dropped, so a
  // mistyped link shows the whole log instead of an error from the API.
  validateSearch: (search: Record<string, unknown>): AuditFilter => ({
    user:
      typeof search.user === "string" && UUID.test(search.user)
        ? search.user
        : undefined,
    action:
      typeof search.action === "string" && search.action !== ""
        ? search.action
        : undefined,
    from: dayOf(search.from),
    to: dayOf(search.to),
  }),
  component: function AuditRoute() {
    return <AuditPage filter={auditRoute.useSearch()} />
  },
})

const groupsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/groups",
  component: GroupsPage,
})

const settingsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/settings",
  component: SettingsPage,
})

const rolesRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/roles",
  component: RolesPage,
})

const newRoleRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/roles/new",
  component: function NewRoleRoute() {
    return <RolePage />
  },
})

const roleRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/roles/$roleId",
  component: function RoleRoute() {
    const { roleId } = roleRoute.useParams()

    return <RolePage key={roleId} roleId={roleId} />
  },
})

const usersRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/users",
  component: UsersPage,
})

const userRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/users/$userId",
  component: function UserRoute() {
    const { userId } = userRoute.useParams()

    return <UserPage key={userId} userId={userId} />
  },
})

function PageLoading({ label }: { label: string }) {
  return (
    <div
      className="flex min-h-svh items-center justify-center gap-2 text-sm text-muted-foreground"
      role="status"
    >
      <Spinner /> {label}
    </div>
  )
}

function NotFound() {
  usePageTitle("Not found")

  return (
    <AuthFrame
      title="There is nothing at this address"
      description="The link may be old, or the address was mistyped."
    >
      {/* A link that looks like a button: it goes somewhere, so it is a link. */}
      <Link to="/servers" className={buttonVariants()}>
        Go to the servers
      </Link>
    </AuthFrame>
  )
}

const routeTree = rootRoute.addChildren([
  loginRoute,
  setupRoute,
  appRoute.addChildren([
    indexRoute,
    serversRoute,
    serverRoute,
    serverTerminalRoute,
    serverMetricsRoute,
    composeProjectsRoute,
    composeNewRoute,
    composeProjectRoute,
    containerRoute,
    containerEditRoute,
    imagesRoute,
    previewsRoute,
    alertsRoute,
    uptimeRoute,
    uptimeCheckRoute,
    cleanupRoute,
    backupsRoute,
    registriesRoute,
    auditRoute,
    groupsRoute,
    rolesRoute,
    newRoleRoute,
    settingsRoute,
    roleRoute,
    usersRoute,
    userRoute,
  ]),
])

export const router = createRouter({
  routeTree,
  context: { queryClient },
  defaultPreload: false,
})

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router
  }
}
