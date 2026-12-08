import { useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { RiAddLine } from "@remixicon/react"

import { can, type ComposeProject } from "@/api/client"
import { composeProjectsQuery, meQuery, serverQuery } from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows } from "@/components/states"
import { ComposeState } from "@/components/status"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { buttonVariants } from "@/components/ui/button"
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
import { ComposeBreadcrumb } from "@/features/compose-breadcrumb"
import { timeAgo } from "@/lib/format"
import { usePageTitle } from "@/lib/use-page-title"

/** The Compose projects of one server: which run, and which Kaze manages. */
export function ComposeProjectsPage({ serverId }: { serverId: string }) {
  const { data: me } = useSuspenseQuery(meQuery)
  const server = useQuery(serverQuery(serverId))
  // Not asked for by an account that would only be refused.
  const projects = useQuery({
    ...composeProjectsQuery(serverId),
    enabled:
      server.data !== undefined &&
      can(me, "compose.view", server.data.group_id),
  })

  usePageTitle(server.data ? `Compose · ${server.data.name}` : "Compose")

  const canView =
    server.data === undefined || can(me, "compose.view", server.data.group_id)
  const canDeploy =
    server.data !== undefined && can(me, "compose.deploy", server.data.group_id)
  const isOnline = server.data?.status === "online"

  const newProject =
    canDeploy && isOnline ? (
      <Link
        to="/servers/$serverId/new-compose-project"
        params={{ serverId }}
        className={buttonVariants()}
      >
        <RiAddLine data-icon="inline-start" />
        New project
      </Link>
    ) : null

  const all = projects.data ?? []
  const isAnyUnknown = all.some((project) => !project.containers_known)

  return (
    <>
      <ComposeBreadcrumb serverId={serverId} serverName={server.data?.name} />
      <PageHeader
        title="Compose projects"
        description="Projects Kaze deploys from its stored files, and projects that were started on the server by hand."
        actions={newProject}
      />

      {!canView ? (
        <NotAllowed>
          Your account may not see the Compose projects of the servers in this
          group. A Kaze administrator can give you a role that includes them.
        </NotAllowed>
      ) : projects.isError ? (
        <LoadError
          title="The projects could not be loaded"
          error={projects.error}
          onRetry={() => void projects.refetch()}
        />
      ) : projects.isSuccess && all.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No Compose projects on this server</EmptyTitle>
            <EmptyDescription>
              {canDeploy
                ? "Paste a Compose file to deploy the first one. Projects started on the server with docker compose show up here by themselves."
                : "Projects deployed with Kaze or started on the server with docker compose show up here."}
            </EmptyDescription>
          </EmptyHeader>
          {newProject ? <EmptyContent>{newProject}</EmptyContent> : null}
        </Empty>
      ) : (
        <div className="flex flex-col gap-4">
          {isAnyUnknown ? (
            <Alert>
              <AlertTitle>The server cannot be reached</AlertTitle>
              <AlertDescription>
                These are the projects Kaze manages. What runs on the server,
                and projects started there by hand, show once it is back online.
              </AlertDescription>
            </Alert>
          ) : null}
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Name</TableHead>
                <TableHead>State</TableHead>
                <TableHead className="hidden @xl/page:table-cell">
                  Version
                </TableHead>
                <TableHead className="hidden @3xl/page:table-cell">
                  Services
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {projects.isPending ? (
                <LoadingRows columns={4} label="Loading projects" />
              ) : (
                all.map((project) => (
                  <ProjectRow
                    key={project.name}
                    serverId={serverId}
                    project={project}
                  />
                ))
              )}
            </TableBody>
          </Table>
        </div>
      )}
    </>
  )
}

function ProjectRow({
  serverId,
  project,
}: {
  serverId: string
  project: ComposeProject
}) {
  return (
    <TableRow>
      <TableCell className="font-medium">
        <Link
          to="/servers/$serverId/compose/$name"
          params={{ serverId, name: project.name }}
          className="inline-flex items-center underline-offset-4 hover:underline max-sm:min-h-11"
        >
          {project.name}
        </Link>
      </TableCell>
      <TableCell>
        <ComposeState
          running={project.running}
          total={project.total}
          isKnown={project.containers_known}
        />
      </TableCell>
      <TableCell className="hidden text-muted-foreground @xl/page:table-cell">
        {project.current
          ? `Version ${project.current.version}, ${timeAgo(project.current.deployed_at ?? project.current.created_at)}`
          : "Started by hand"}
      </TableCell>
      <TableCell className="hidden max-w-80 truncate text-muted-foreground @3xl/page:table-cell">
        {project.services.join(", ")}
      </TableCell>
    </TableRow>
  )
}
