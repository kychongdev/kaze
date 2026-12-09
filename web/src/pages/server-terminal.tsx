import { lazy, Suspense } from "react"
import { useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"

import { can, isStatus } from "@/api/client"
import { meQuery, serverQuery } from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { ServerUnreachable } from "@/components/server-unreachable"
import { LoadError } from "@/components/states"
import { ServerStatus } from "@/components/status"
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { usePageTitle } from "@/lib/use-page-title"

// The terminal brings a large library with it. It is fetched when this
// page is opened, not with the first page.
const HostTerminal = lazy(() =>
  import("@/features/terminal").then((module) => ({
    default: module.HostTerminal,
  }))
)

/** A shell on the server itself. */
export function ServerTerminalPage({ serverId }: { serverId: string }) {
  const { data: me } = useSuspenseQuery(meQuery)
  const server = useQuery(serverQuery(serverId))

  usePageTitle(server.data ? `Terminal on ${server.data.name}` : "Terminal")

  if (server.isPending) {
    return (
      <div className="flex flex-col gap-4" role="status">
        <span className="sr-only">Loading the server</span>
        <Skeleton className="h-4 w-40" />
        <Skeleton className="h-8 w-64" />
      </div>
    )
  }

  if (server.isError) {
    const isMissing = isStatus(server.error, 404)

    return (
      <LoadError
        title={
          isMissing
            ? "There is no such server"
            : "The server could not be loaded"
        }
        error={server.error}
        onRetry={isMissing ? undefined : () => void server.refetch()}
      />
    )
  }

  return (
    <>
      <Breadcrumb className="mb-4">
        <BreadcrumbList>
          <BreadcrumbItem>
            <BreadcrumbLink render={<Link to="/servers" />}>
              Servers
            </BreadcrumbLink>
          </BreadcrumbItem>
          <BreadcrumbSeparator />
          <BreadcrumbItem>
            <BreadcrumbLink
              render={<Link to="/servers/$serverId" params={{ serverId }} />}
            >
              {server.data.name}
            </BreadcrumbLink>
          </BreadcrumbItem>
          <BreadcrumbSeparator />
          <BreadcrumbItem>
            <BreadcrumbPage>Terminal</BreadcrumbPage>
          </BreadcrumbItem>
        </BreadcrumbList>
      </Breadcrumb>
      <PageHeader
        title={`Terminal on ${server.data.name}`}
        description={
          "A shell on the server itself, as root unless the server's agent names another account. " +
          (server.data.keeps_terminals
            ? "It keeps running when you leave or reload this page, until you close its tab or it is idle too long. "
            : "") +
          "Kaze records who opened one and when, not what is typed."
        }
        actions={<ServerStatus status={server.data.status} />}
      />

      {!can(me, "terminal.open", server.data.group_id) ? (
        <NotAllowed>
          Your account may not open a terminal on the servers of this group. A
          shell in a container is a separate permission.
        </NotAllowed>
      ) : server.data.status !== "online" ? (
        <ServerUnreachable server={server.data} />
      ) : (
        <Suspense
          fallback={
            <p
              className="flex items-center gap-2 text-sm text-muted-foreground"
              role="status"
            >
              <Spinner /> Loading the terminal
            </p>
          }
        >
          <HostTerminal
            serverId={serverId}
            keepsTerminals={server.data.keeps_terminals}
            idleMinutes={server.data.terminal_idle_minutes}
          />
        </Suspense>
      )}
    </>
  )
}
