import { useState } from "react"
import { useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import {
  ChartLineIcon,
  DiscIcon,
  LayersIcon,
  SquareTerminalIcon,
} from "lucide-react"

import {
  can,
  isStatus,
  messageOf,
  type Container,
  type Server,
} from "@/api/client"
import { containersQuery, meQuery, serverQuery } from "@/api/queries"
import { PageHeader } from "@/components/page-header"
import { ServerUnreachable } from "@/components/server-unreachable"
import { LoadError, LoadingRows } from "@/components/states"
import { ContainerState, ServerStatus } from "@/components/status"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import { Button, buttonVariants } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { ContainerActions } from "@/features/container-actions"
import { OpenTerminals } from "@/features/open-terminals"
import { RebootProgress, RebootServer } from "@/features/reboot-server"
import { RepairOverSSH, RepairOverSSHButton } from "@/features/repair-agent"
import { UpgradeAgent } from "@/features/upgrade-agent"
import {
  REBOOT_LIMIT_MS,
  rebootPhase,
  seen,
  startWatch,
  timedOut,
  type RebootWatch,
} from "@/lib/reboot"
import { usePageTitle } from "@/lib/use-page-title"

/** One server: what it is, and the containers on it. */
export function ServerPage({ serverId }: { serverId: string }) {
  const { data: me } = useSuspenseQuery(meQuery)
  const server = useQuery(serverQuery(serverId))
  const [isRepairing, setIsRepairing] = useState(false)
  // A reboot asked for on this page, until it is dismissed.
  const [rebooting, setRebooting] = useState<RebootWatch | null>(null)

  usePageTitle(server.data?.name ?? "Server")

  if (server.isPending) {
    return (
      <div className="flex flex-col gap-4" role="status">
        <span className="sr-only">Loading the server</span>
        <Skeleton className="h-4 w-40" />
        <Skeleton className="h-8 w-64" />
        <Skeleton className="h-4 w-96 max-w-full" />
      </div>
    )
  }

  // A reload that fails keeps the page as it last was: replacing it would
  // close an open dialog, such as a repair under way, while Kaze restarts.
  // Only a server that is gone, or never loaded, gets the error page.
  if (
    server.data === undefined ||
    (server.isError && isStatus(server.error, 404))
  ) {
    return (
      <>
        <ServerBreadcrumb name="Server" />
        <LoadError
          title={
            isStatus(server.error, 404)
              ? "There is no such server"
              : "The server could not be loaded"
          }
          error={server.error}
          onRetry={
            isStatus(server.error, 404)
              ? undefined
              : () => void server.refetch()
          }
        />
      </>
    )
  }

  const facts = [
    server.data.hostname,
    server.data.os,
    server.data.arch,
    server.data.docker_version && `Docker ${server.data.docker_version}`,
    server.data.agent_version && `agent ${server.data.agent_version}`,
  ].filter(Boolean)

  const canRepair =
    // The development server has no agent to repair.
    server.data.agent_version !== "" &&
    can(me, "server.install_ssh", server.data.group_id)

  // Noted while rendering, from what the page polls: once the agent is on
  // a new connection, the server is back.
  if (rebooting !== null && seen(rebooting, server.data) !== rebooting) {
    setRebooting(seen(rebooting, server.data))
  }

  const rebootState = rebooting === null ? null : rebootPhase(rebooting)

  /** since is the agent's connected_since when Reboot was clicked. */
  function watchReboot(since: string | undefined) {
    const startedAt = Date.now()

    setRebooting(startWatch(startedAt, since))
    // Fires once; a later reboot has another startedAt and is not touched.
    window.setTimeout(() => {
      setRebooting((current) =>
        current?.startedAt === startedAt ? timedOut(current) : current
      )
    }, REBOOT_LIMIT_MS)
  }

  return (
    <>
      <ServerBreadcrumb name={server.data.name} />
      <PageHeader
        title={server.data.name}
        description={facts.length > 0 ? facts.join(" · ") : undefined}
        actions={
          <>
            <ServerStatus status={server.data.status} />
            {can(me, "metrics.view", server.data.group_id) ? (
              <Link
                to="/servers/$serverId/metrics"
                params={{ serverId }}
                search={{}}
                className={buttonVariants({ variant: "outline" })}
              >
                <ChartLineIcon data-icon="inline-start" />
                Metrics
              </Link>
            ) : null}
            {can(me, "compose.view", server.data.group_id) ? (
              <Link
                to="/servers/$serverId/compose"
                params={{ serverId }}
                className={buttonVariants({ variant: "outline" })}
              >
                <LayersIcon data-icon="inline-start" />
                Compose
              </Link>
            ) : null}
            {can(me, "image.view", server.data.group_id) ? (
              <Link
                to="/servers/$serverId/images"
                params={{ serverId }}
                className={buttonVariants({ variant: "outline" })}
              >
                <DiscIcon data-icon="inline-start" />
                Images
              </Link>
            ) : null}
            {server.data.status === "online" &&
            can(me, "terminal.open", server.data.group_id) ? (
              // It goes to a page, so it is a link that looks like a button.
              <Link
                to="/servers/$serverId/terminal"
                params={{ serverId }}
                className={buttonVariants({ variant: "outline" })}
              >
                <SquareTerminalIcon data-icon="inline-start" />
                Terminal
              </Link>
            ) : null}
            {/* can_reboot is false for older agents and for Kaze's own
                server. Hidden while a reboot asked for here is going on. */}
            {server.data.can_reboot &&
            (rebootState === null || rebootState === "back") &&
            can(me, "terminal.open", server.data.group_id) ? (
              <RebootServer server={server.data} onRebooting={watchReboot} />
            ) : null}
          </>
        }
      />
      {server.isError ? (
        <Alert className="mb-6">
          <AlertTitle>This page could not be brought up to date</AlertTitle>
          <AlertDescription>
            {`${messageOf(server.error)} It shows what Kaze last said and tries again by itself.`}
          </AlertDescription>
        </Alert>
      ) : null}
      {rebootState !== null ? (
        <RebootProgress
          name={server.data.name}
          phase={rebootState}
          onDismiss={() => setRebooting(null)}
        />
      ) : null}
      {server.data.status === "online" &&
      // Kaze's own host is upgraded like any other server. Only the
      // development server, which Kaze reaches without an agent, has no
      // agent version and nothing to upgrade.
      server.data.agent_version !== "" &&
      server.data.agent_version !== me.kaze_version &&
      can(me, "server.upgrade_agent", server.data.group_id) ? (
        <UpgradeAgent server={server.data} kazeVersion={me.kaze_version} />
      ) : null}
      {server.data.status === "online" &&
      server.data.keeps_terminals &&
      server.data.open_terminals > 0 ? (
        <OpenTerminals
          server={server.data}
          isEveryone={me.user.is_superadmin}
        />
      ) : null}
      {server.data.status === "online" ? (
        <Containers server={server.data} />
      ) : (
        <ServerUnreachable
          server={server.data}
          repair={
            canRepair ? (
              <RepairOverSSHButton onClick={() => setIsRepairing(true)} />
            ) : undefined
          }
        />
      )}
      {/* Outside the part for an unreachable server: a repair that works
          brings the server online, and the dialog stays to say so. */}
      {canRepair ? (
        <RepairOverSSH
          server={server.data}
          isOpen={isRepairing}
          onClose={() => setIsRepairing(false)}
        />
      ) : null}
    </>
  )
}

function ServerBreadcrumb({ name }: { name: string }) {
  return (
    <Breadcrumb className="mb-4">
      <BreadcrumbList>
        <BreadcrumbItem>
          <BreadcrumbLink render={<Link to="/servers" />}>
            Servers
          </BreadcrumbLink>
        </BreadcrumbItem>
        <BreadcrumbSeparator />
        <BreadcrumbItem>
          <BreadcrumbPage>{name}</BreadcrumbPage>
        </BreadcrumbItem>
      </BreadcrumbList>
    </Breadcrumb>
  )
}

function Containers({ server }: { server: Server }) {
  const { data: me } = useSuspenseQuery(meQuery)
  const containers = useQuery(containersQuery(server.id))
  const [filter, setFilter] = useState("")
  const [isHidingStopped, setIsHidingStopped] = useState(false)

  const canControl = can(me, "container.start_stop", server.group_id)
  const columns = canControl ? 6 : 5

  if (containers.isError) {
    return (
      <LoadError
        title="The containers could not be loaded"
        error={containers.error}
        onRetry={() => void containers.refetch()}
      />
    )
  }

  const all = containers.data ?? []
  const needle = filter.trim().toLowerCase()
  const shown = all.filter(
    (container) =>
      (!isHidingStopped || container.state === "running") &&
      (needle === "" ||
        container.name.toLowerCase().includes(needle) ||
        container.image.toLowerCase().includes(needle))
  )

  if (containers.isSuccess && all.length === 0) {
    return (
      <Empty className="border">
        <EmptyHeader>
          <EmptyTitle>No containers on this server</EmptyTitle>
          <EmptyDescription>
            Docker is running and answered, but it has no containers yet.
            Containers started on the server with Docker or Compose show up here
            by themselves.
          </EmptyDescription>
        </EmptyHeader>
      </Empty>
    )
  }

  const running = all.filter(
    (container) => container.state === "running"
  ).length

  return (
    <section aria-labelledby="containers-heading">
      <div className="mb-3 flex flex-wrap items-end justify-between gap-x-6 gap-y-3">
        <div>
          <h2
            id="containers-heading"
            className="font-heading text-lg font-semibold"
          >
            Containers
          </h2>
          {containers.isSuccess ? (
            <p className="text-sm text-muted-foreground">
              {running} running, {all.length - running} stopped
            </p>
          ) : null}
        </div>
        <div className="flex flex-wrap items-end gap-x-6 gap-y-3">
          <Field orientation="horizontal" className="w-auto">
            <Checkbox
              id="hide-stopped"
              checked={isHidingStopped}
              onCheckedChange={(checked) =>
                setIsHidingStopped(checked === true)
              }
            />
            <FieldLabel
              htmlFor="hide-stopped"
              className="font-normal tracking-normal normal-case"
            >
              Running only
            </FieldLabel>
          </Field>
          <Field className="w-56 gap-1">
            <FieldLabel htmlFor="container-filter">Filter</FieldLabel>
            <Input
              id="container-filter"
              type="search"
              placeholder="Name or image"
              value={filter}
              onChange={(event) => setFilter(event.target.value)}
            />
          </Field>
        </div>
      </div>

      {containers.isSuccess && shown.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>Nothing matches</EmptyTitle>
            <EmptyDescription>
              None of the {all.length} containers on this server fit the filter.
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Button
              variant="outline"
              onClick={() => {
                setFilter("")
                setIsHidingStopped(false)
              }}
            >
              Show all containers
            </Button>
          </EmptyContent>
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead>State</TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Image
              </TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Since
              </TableHead>
              <TableHead className="hidden @4xl/page:table-cell">
                Ports
              </TableHead>
              {canControl ? (
                <TableHead>
                  <span className="sr-only">Actions</span>
                </TableHead>
              ) : null}
            </TableRow>
          </TableHeader>
          <TableBody>
            {containers.isPending ? (
              <LoadingRows columns={columns} label="Loading containers" />
            ) : (
              shown.map((container) => (
                <ContainerRow
                  key={container.id}
                  serverId={server.id}
                  container={container}
                  canControl={canControl}
                />
              ))
            )}
          </TableBody>
        </Table>
      )}
    </section>
  )
}

function ContainerRow({
  serverId,
  container,
  canControl,
}: {
  serverId: string
  container: Container
  canControl: boolean
}) {
  return (
    <TableRow>
      <TableCell className="font-medium">
        <Link
          to="/servers/$serverId/containers/$containerId"
          params={{ serverId, containerId: container.name }}
          search={{}}
          className="inline-flex items-center underline-offset-4 hover:underline max-sm:min-h-11"
        >
          {container.name}
        </Link>
      </TableCell>
      <TableCell>
        <ContainerState
          state={container.state}
          isRestartLoop={container.is_restart_loop}
        />
      </TableCell>
      <TableCell className="hidden max-w-64 truncate font-mono text-xs text-muted-foreground @3xl/page:table-cell">
        {container.image}
      </TableCell>
      <TableCell className="hidden text-muted-foreground @xl/page:table-cell">
        {container.status}
      </TableCell>
      <TableCell className="hidden font-mono text-xs text-muted-foreground @4xl/page:table-cell">
        {formatPorts(container)}
      </TableCell>
      {canControl ? (
        <TableCell className="w-px py-1">
          <ContainerActions
            serverId={serverId}
            name={container.name}
            state={container.state}
            variant="icons"
          />
        </TableCell>
      ) : null}
    </TableRow>
  )
}

/** "8080→80/tcp" for each published port, the way `docker ps` words it. */
function formatPorts(container: Container): string {
  const published = container.ports.filter((port) => port.host_port)
  const unique = new Set(
    published.map(
      (port) => `${port.host_port}→${port.container_port}/${port.protocol}`
    )
  )

  return [...unique].join(", ")
}
