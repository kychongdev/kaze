import { useState } from "react"
import { useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"

import { can, type Server } from "@/api/client"
import {
  groupsQuery,
  meQuery,
  metricsOverviewQuery,
  serversQuery,
} from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows } from "@/components/states"
import { AgentVersion, ServerStatus } from "@/components/status"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { AddServer, AddServerButton } from "@/features/add-server"
import { UpgradeAllAgents } from "@/features/upgrade-all-agents"
import { dateTime, timeAgo } from "@/lib/format"
import {
  formatBytes,
  formatPercent,
  share,
  type MetricsSample,
} from "@/lib/metrics"
import { usePageTitle } from "@/lib/use-page-title"

const COLUMNS = 7
const METRICS_COLUMNS = 3

/**
 * Every server the user may see. The question this page answers is "which
 * server do I need, and is it reachable?", so the state comes right after
 * the name.
 */
export function ServersPage() {
  usePageTitle("Servers")

  const { data: me } = useSuspenseQuery(meQuery)
  const canView = can(me, "server.view")
  const [isAdding, setIsAdding] = useState(false)
  const servers = useQuery({ ...serversQuery, enabled: canView })
  const groups = useQuery({ ...groupsQuery, enabled: canView })
  const canSeeMetrics = can(me, "metrics.view")
  // The figures are extra: when they cannot be loaded the list still works.
  const overview = useQuery({
    ...metricsOverviewQuery,
    enabled: canView && canSeeMetrics,
  })

  if (!canView) {
    return (
      <>
        <PageHeader title="Servers" />
        <NotAllowed>
          Your account has not been given access to any servers yet. A Kaze
          administrator can give you a role for a server group.
        </NotAllowed>
      </>
    )
  }

  const samples = new Map(
    (overview.data?.servers ?? []).map((entry) => [
      entry.server_id,
      entry.sample,
    ])
  )
  const groupNames = new Map(
    (groups.data ?? []).map((group) => [group.id, group.name])
  )
  const list = servers.data ?? []
  const online = list.filter((server) => server.status === "online").length

  return (
    <>
      <PageHeader
        title="Servers"
        description={
          servers.isSuccess && list.length > 0
            ? `${list.length} ${list.length === 1 ? "server" : "servers"}, ${online} online`
            : undefined
        }
        // With no servers the empty state below carries the button.
        actions={
          list.length > 0 ? (
            <>
              <UpgradeAllAgents me={me} servers={list} />
              <AddServerButton me={me} onClick={() => setIsAdding(true)} />
            </>
          ) : undefined
        }
      />

      {servers.isError ? (
        <LoadError
          title="The servers could not be loaded"
          error={servers.error}
          onRetry={() => void servers.refetch()}
        />
      ) : servers.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No servers yet</EmptyTitle>
            <EmptyDescription>
              {can(me, "server.enroll")
                ? "A server joins Kaze through a small agent that you start on it. Add the first one to manage its containers from here."
                : "You have not been given access to a server group yet, or the groups you can see are empty. Ask a Kaze administrator."}
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <AddServerButton me={me} onClick={() => setIsAdding(true)} />
          </EmptyContent>
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead>State</TableHead>
              {canSeeMetrics ? (
                <>
                  <TableHead className="hidden text-right @3xl/page:table-cell">
                    CPU
                  </TableHead>
                  <TableHead className="hidden text-right @3xl/page:table-cell">
                    Memory
                  </TableHead>
                  <TableHead className="hidden text-right @3xl/page:table-cell">
                    Fullest disk
                  </TableHead>
                </>
              ) : null}
              <TableHead className="hidden @3xl/page:table-cell">
                Group
              </TableHead>
              {/* The widest column goes first: the server's page shows the
                  same facts. */}
              <TableHead className="hidden @6xl/page:table-cell">
                Machine
              </TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Docker
              </TableHead>
              <TableHead className="hidden @4xl/page:table-cell">
                Agent
              </TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Last seen
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {servers.isPending ? (
              <LoadingRows
                columns={COLUMNS + (canSeeMetrics ? METRICS_COLUMNS : 0)}
                label="Loading servers"
              />
            ) : (
              list.map((server) => (
                <ServerRow
                  key={server.id}
                  server={server}
                  groupName={groupNames.get(server.group_id) ?? ""}
                  showsMetrics={canSeeMetrics}
                  sample={samples.get(server.id)}
                  kazeVersion={me.kaze_version}
                />
              ))
            )}
          </TableBody>
        </Table>
      )}

      {/* One dialog for both buttons, outside the empty state: adding the
          first server ends that state while the dialog is still open. */}
      <AddServer me={me} isOpen={isAdding} onClose={() => setIsAdding(false)} />
    </>
  )
}

function ServerRow({
  server,
  groupName,
  showsMetrics,
  sample,
  kazeVersion,
}: {
  server: Server
  groupName: string
  showsMetrics: boolean
  sample: MetricsSample | undefined
  kazeVersion: string
}) {
  const machine = [server.hostname, server.os, server.arch]
    .filter(Boolean)
    .join(" · ")

  return (
    <TableRow>
      <TableCell className="font-medium">
        <Link
          to="/servers/$serverId"
          params={{ serverId: server.id }}
          className="inline-flex items-center underline-offset-4 hover:underline max-sm:min-h-11"
        >
          {server.name}
        </Link>
      </TableCell>
      <TableCell>
        <ServerStatus status={server.status} />
      </TableCell>
      {showsMetrics ? <MetricsCells sample={sample} /> : null}
      <TableCell className="hidden text-muted-foreground @3xl/page:table-cell">
        {groupName}
      </TableCell>
      <TableCell className="hidden max-w-xs truncate text-muted-foreground @6xl/page:table-cell">
        {machine}
      </TableCell>
      <TableCell className="hidden text-muted-foreground @xl/page:table-cell">
        {server.docker_version}
      </TableCell>
      <TableCell className="hidden @4xl/page:table-cell">
        <AgentVersion
          version={server.agent_version}
          kazeVersion={kazeVersion}
        />
      </TableCell>
      <TableCell className="hidden text-muted-foreground @xl/page:table-cell">
        {server.status === "online" ? (
          "Connected now"
        ) : server.last_seen_at ? (
          <time
            dateTime={server.last_seen_at}
            title={dateTime(server.last_seen_at)}
          >
            {timeAgo(server.last_seen_at)}
          </time>
        ) : (
          "Never connected"
        )}
      </TableCell>
    </TableRow>
  )
}

/**
 * The newest CPU, memory and disk figures of a server. Empty for a server
 * that sends none: offline, or an agent too old to measure.
 */
function MetricsCells({ sample }: { sample: MetricsSample | undefined }) {
  const cell =
    "hidden text-right tabular-nums text-muted-foreground @3xl/page:table-cell"

  if (sample === undefined) {
    return (
      <>
        <TableCell className={cell} />
        <TableCell className={cell} />
        <TableCell className={cell} />
      </>
    )
  }

  const fullest = sample.disks.reduce<
    MetricsSample["disks"][number] | undefined
  >(
    (most, disk) =>
      most === undefined ||
      share(disk.used, disk.total) > share(most.used, most.total)
        ? disk
        : most,
    undefined
  )

  return (
    <>
      <TableCell className={cell}>
        {formatPercent(sample.cpu_percent)}
      </TableCell>
      <TableCell
        className={cell}
        title={`${formatBytes(sample.mem_used)} of ${formatBytes(sample.mem_total)}`}
      >
        {formatPercent(share(sample.mem_used, sample.mem_total))}
      </TableCell>
      <TableCell
        className={cell}
        title={
          fullest
            ? `${fullest.mount}: ${formatBytes(fullest.used)} of ${formatBytes(fullest.total)}`
            : undefined
        }
      >
        {fullest ? formatPercent(share(fullest.used, fullest.total)) : ""}
      </TableCell>
    </>
  )
}
