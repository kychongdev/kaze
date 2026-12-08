import { lazy, Suspense } from "react"
import { useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"

import { can, isStatus } from "@/api/client"
import { meQuery, serverQuery } from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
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
import { buttonVariants } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { METRICS_RANGES, RANGE_LABEL, type MetricsRange } from "@/lib/metrics"
import { usePageTitle } from "@/lib/use-page-title"
import { cn } from "@/lib/utils"

// The charts bring a large library with them. It is fetched when this page
// is opened, not with the first page.
const MetricsCharts = lazy(() =>
  import("@/features/metrics-charts").then((module) => ({
    default: module.MetricsCharts,
  }))
)

/** A server's CPU, memory, network and disk use, live or over a range. */
export function ServerMetricsPage({
  serverId,
  range,
}: {
  serverId: string
  range: MetricsRange
}) {
  const { data: me } = useSuspenseQuery(meQuery)
  const server = useQuery(serverQuery(serverId))

  usePageTitle(server.data ? `Metrics of ${server.data.name}` : "Metrics")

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

  const isAllowed = can(me, "metrics.view", server.data.group_id)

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
            <BreadcrumbPage>Metrics</BreadcrumbPage>
          </BreadcrumbItem>
        </BreadcrumbList>
      </Breadcrumb>
      <PageHeader
        title={`Metrics of ${server.data.name}`}
        description="What the server's agent measures every 5 seconds. Kaze keeps every sample for a day, minutes for two weeks and hours for a year."
        actions={<ServerStatus status={server.data.status} />}
      />

      {!isAllowed ? (
        <NotAllowed>
          Your account may not see the metrics of the servers in this group.
        </NotAllowed>
      ) : (
        <>
          <nav aria-label="Time range" className="mb-6 flex flex-wrap gap-1">
            {METRICS_RANGES.map((item) => (
              <Link
                key={item}
                to="/servers/$serverId/metrics"
                params={{ serverId }}
                search={{ range: item }}
                aria-current={item === range ? "page" : undefined}
                className={cn(
                  buttonVariants({
                    variant: item === range ? "secondary" : "ghost",
                    size: "sm",
                  }),
                  item === range && "ring-1 ring-border"
                )}
              >
                {RANGE_LABEL[item]}
              </Link>
            ))}
          </nav>

          <Suspense
            fallback={
              <p
                className="flex items-center gap-2 text-sm text-muted-foreground"
                role="status"
              >
                <Spinner /> Loading the charts
              </p>
            }
          >
            <MetricsCharts
              serverId={serverId}
              range={range}
              isOnline={server.data.status === "online"}
              clockAheadSeconds={server.data.clock_ahead_seconds}
            />
          </Suspense>
        </>
      )}
    </>
  )
}
