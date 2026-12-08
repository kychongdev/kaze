import { useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"

import { can, type Server } from "@/api/client"
import { groupsQuery, meQuery, serversQuery } from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows } from "@/components/states"
import { ServerStatus } from "@/components/status"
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
import { AddServer } from "@/features/add-server"
import { dateTime, timeAgo } from "@/lib/format"
import { usePageTitle } from "@/lib/use-page-title"

const COLUMNS = 6

/**
 * Every server the user may see. The question this page answers is "which
 * server do I need, and is it reachable?", so the state comes right after
 * the name.
 */
export function ServersPage() {
  usePageTitle("Servers")

  const { data: me } = useSuspenseQuery(meQuery)
  const canView = can(me, "server.view")
  const servers = useQuery({ ...serversQuery, enabled: canView })
  const groups = useQuery({ ...groupsQuery, enabled: canView })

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
        actions={list.length > 0 ? <AddServer me={me} /> : undefined}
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
            <AddServer me={me} />
          </EmptyContent>
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead>State</TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Group
              </TableHead>
              <TableHead className="hidden @4xl/page:table-cell">
                Machine
              </TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Docker
              </TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Last seen
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {servers.isPending ? (
              <LoadingRows columns={COLUMNS} label="Loading servers" />
            ) : (
              list.map((server) => (
                <ServerRow
                  key={server.id}
                  server={server}
                  groupName={groupNames.get(server.group_id) ?? ""}
                />
              ))
            )}
          </TableBody>
        </Table>
      )}
    </>
  )
}

function ServerRow({
  server,
  groupName,
}: {
  server: Server
  groupName: string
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
      <TableCell className="hidden text-muted-foreground @3xl/page:table-cell">
        {groupName}
      </TableCell>
      <TableCell className="hidden max-w-xs truncate text-muted-foreground @4xl/page:table-cell">
        {machine}
      </TableCell>
      <TableCell className="hidden text-muted-foreground @xl/page:table-cell">
        {server.docker_version}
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
