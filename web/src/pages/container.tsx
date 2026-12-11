import { lazy, Suspense, useState, type ReactNode } from "react"
import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import { PencilIcon, Trash2Icon } from "lucide-react"
import { toast } from "sonner"

import { api, can, isStatus, messageOf, unwrap } from "@/api/client"
import {
  containerQuery,
  containersQuery,
  meQuery,
  serverQuery,
  type ContainerDetails,
} from "@/api/queries"
import { EnvironmentList } from "@/components/hidden-values"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { ServerUnreachable } from "@/components/server-unreachable"
import { LoadError } from "@/components/states"
import { ContainerState } from "@/components/status"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog"
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import { Button, buttonVariants } from "@/components/ui/button"
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { ContainerActions } from "@/features/container-actions"
import { ContainerWatch } from "@/features/container-watch"
import { LogViewer } from "@/features/log-viewer"
import { OpenPreview } from "@/features/open-preview"
import { composeProjectOf } from "@/lib/container-edit"
import { dateTime, shortId, timeAgo } from "@/lib/format"
import type { LogView } from "@/lib/log-view"
import { usePageTitle } from "@/lib/use-page-title"

// The terminal brings a large library with it. It is fetched when someone
// opens the Terminal tab, not with the first page.
const ContainerTerminal = lazy(() =>
  import("@/features/terminal").then((module) => ({
    default: module.ContainerTerminal,
  }))
)

export const CONTAINER_TABS = ["logs", "terminal", "details"] as const
export type ContainerTab = (typeof CONTAINER_TABS)[number]

/** One container: its log, a shell inside it, and how it is set up. */
export function ContainerPage({
  serverId,
  containerId,
  tab,
  logView,
}: {
  serverId: string
  containerId: string
  tab: ContainerTab
  logView: LogView
}) {
  const { data: me } = useSuspenseQuery(meQuery)
  const server = useQuery(serverQuery(serverId))
  // The list says whether the container is in a restart loop.
  const containers = useQuery(containersQuery(serverId))
  const container = useQuery(containerQuery(serverId, containerId))
  const navigate = useNavigate()
  // The terminals are opened only when their tab is first shown, and are
  // kept from then on. Set while rendering, as the tab comes from the
  // address and the back button as well as from a click.
  const [hasOpenedTerminal, setHasOpenedTerminal] = useState(tab === "terminal")

  if (tab === "terminal" && !hasOpenedTerminal) {
    setHasOpenedTerminal(true)
  }

  const name = (container.data?.Name ?? containerId).replace(/^\//, "")

  usePageTitle(name)

  const crumbs = (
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
            {server.data?.name ?? "Server"}
          </BreadcrumbLink>
        </BreadcrumbItem>
        <BreadcrumbSeparator />
        <BreadcrumbItem>
          <BreadcrumbPage>{name}</BreadcrumbPage>
        </BreadcrumbItem>
      </BreadcrumbList>
    </Breadcrumb>
  )

  if (container.isPending) {
    return (
      <>
        {crumbs}
        <div className="flex flex-col gap-4" role="status">
          <span className="sr-only">Loading the container</span>
          <Skeleton className="h-8 w-64" />
          <Skeleton className="h-4 w-80 max-w-full" />
          <Skeleton className="h-64 w-full" />
        </div>
      </>
    )
  }

  // A server that went away explains every failure below it, and says more
  // than "could not be loaded".
  if (server.data && server.data.status !== "online") {
    return (
      <>
        {crumbs}
        <PageHeader title={name} />
        <ServerUnreachable server={server.data} />
      </>
    )
  }

  if (container.isError) {
    const isGone = isStatus(container.error, 404)

    return (
      <>
        {crumbs}
        <LoadError
          title={
            isGone
              ? "There is no such container"
              : "The container could not be loaded"
          }
          error={container.error}
          onRetry={isGone ? undefined : () => void container.refetch()}
        />
      </>
    )
  }

  const details = container.data
  const state = details.State?.Status ?? ""
  const isRunning = details.State?.Running === true
  const groupId = server.data?.group_id
  const canControl = can(me, "container.start_stop", groupId)
  const canRemove = can(me, "container.remove", groupId)
  const canReadLogs = can(me, "container.logs", groupId)
  const canExec = can(me, "container.exec", groupId)
  const canPreview = can(me, "preview.create", groupId)
  const canEdit = can(me, "container.edit", groupId)
  const project = composeProjectOf(details)

  return (
    <>
      {crumbs}
      <PageHeader
        title={name}
        description={
          <span className="font-mono text-xs break-all">
            {details.Config?.Image}
          </span>
        }
        actions={
          <>
            <ContainerState
              state={state}
              isRestartLoop={
                containers.data?.find((item) => item.name === name)
                  ?.is_restart_loop
              }
            />
            {canControl ? (
              <ContainerActions
                serverId={serverId}
                name={name}
                state={state}
                variant="labels"
              />
            ) : null}
            {canPreview && isRunning ? (
              <OpenPreview
                serverId={serverId}
                container={name}
                ports={tcpPorts(details.Config?.ExposedPorts)}
              />
            ) : null}
            {canEdit ? (
              // A Compose container is changed in its project's files: its
              // next deploy would undo a change made to it here.
              project !== "" ? (
                <Link
                  to="/servers/$serverId/compose/$name"
                  params={{ serverId, name: project }}
                  className={buttonVariants({ variant: "outline", size: "sm" })}
                >
                  <PencilIcon data-icon="inline-start" />
                  Edit in {project}
                </Link>
              ) : (
                <Link
                  to="/servers/$serverId/containers/$containerId/edit"
                  params={{ serverId, containerId: name }}
                  className={buttonVariants({ variant: "outline", size: "sm" })}
                >
                  <PencilIcon data-icon="inline-start" />
                  Edit
                </Link>
              )
            ) : null}
            {canRemove ? (
              <RemoveContainer
                serverId={serverId}
                name={name}
                isRunning={isRunning}
              />
            ) : null}
          </>
        }
      />

      <Tabs
        value={tab}
        onValueChange={(value) =>
          void navigate({
            to: "/servers/$serverId/containers/$containerId",
            params: { serverId, containerId },
            // The log's view stays for when the Logs tab is opened again.
            search: { ...logView, tab: value as ContainerTab },
            replace: true,
          })
        }
      >
        <TabsList variant="line" className="mb-2">
          <TabsTrigger value="logs">Logs</TabsTrigger>
          <TabsTrigger value="terminal">Terminal</TabsTrigger>
          <TabsTrigger value="details">Details</TabsTrigger>
        </TabsList>

        <TabsContent value="logs">
          {canReadLogs ? (
            <LogViewer
              serverId={serverId}
              containerId={containerId}
              view={logView}
              onViewChange={(view) =>
                void navigate({
                  to: "/servers/$serverId/containers/$containerId",
                  params: { serverId, containerId },
                  search: { ...view, tab },
                  replace: true,
                })
              }
            />
          ) : (
            <NotAllowed>
              Your account may not read the logs of containers in this server's
              group. A Kaze administrator can change that.
            </NotAllowed>
          )}
        </TabsContent>

        {/* Once opened, the terminals stay connected while Logs or Details
            is shown. */}
        <TabsContent value="terminal" keepMounted={hasOpenedTerminal}>
          {!canExec ? (
            <NotAllowed>
              Your account may not open a terminal in containers in this
              server's group. A Kaze administrator can change that.
            </NotAllowed>
          ) : !isRunning ? (
            <Empty className="border">
              <EmptyHeader>
                <EmptyTitle>The container is not running</EmptyTitle>
                <EmptyDescription>
                  A shell needs a running container. Start it, and the terminal
                  opens here.
                </EmptyDescription>
              </EmptyHeader>
            </Empty>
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
              {server.data === undefined ? (
                <p
                  className="flex items-center gap-2 text-sm text-muted-foreground"
                  role="status"
                >
                  <Spinner /> Loading the terminal
                </p>
              ) : (
                <ContainerTerminal
                  serverId={serverId}
                  containerId={containerId}
                  keepsTerminals={server.data.keeps_terminals}
                  idleMinutes={server.data.terminal_idle_minutes}
                />
              )}
            </Suspense>
          )}
        </TabsContent>

        <TabsContent value="details" className="flex flex-col gap-6">
          {groupId ? (
            <ContainerWatch
              me={me}
              target={{ serverId, groupId, name, project }}
            />
          ) : null}
          <Details details={details} />
        </TabsContent>
      </Tabs>
    </>
  )
}

/** The TCP ports an image says its app listens on, smallest first. */
function tcpPorts(exposed: Record<string, unknown> | null | undefined) {
  return Object.keys(exposed ?? {})
    .filter((key) => key.endsWith("/tcp"))
    .map((key) => Number.parseInt(key, 10))
    .filter((port) => Number.isInteger(port))
    .sort((a, b) => a - b)
}

function RemoveContainer({
  serverId,
  name,
  isRunning,
}: {
  serverId: string
  name: string
  isRunning: boolean
}) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()

  const remove = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/servers/{id}/docker/containers/{cid}", {
          params: { path: { id: serverId, cid: name } },
        })
      ),
    onSuccess: async () => {
      toast.success(`${name} removed`)
      await queryClient.invalidateQueries({
        queryKey: ["servers", serverId, "containers"],
      })
      await navigate({ to: "/servers/$serverId", params: { serverId } })
    },
    onError: (error) => {
      toast.error(`${name} was not removed`, { description: messageOf(error) })
    },
  })

  return (
    <AlertDialog>
      <AlertDialogTrigger
        render={
          <Button variant="destructive" size="sm" disabled={remove.isPending} />
        }
      >
        <Trash2Icon data-icon="inline-start" />
        Remove
      </AlertDialogTrigger>
      {isRunning ? (
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{name} is running</AlertDialogTitle>
            <AlertDialogDescription>
              A running container cannot be removed. Stop it first, then remove
              it.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Close</AlertDialogCancel>
          </AlertDialogFooter>
        </AlertDialogContent>
      ) : (
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Remove {name}?</AlertDialogTitle>
            <AlertDialogDescription>
              The container is deleted from the server. Files it wrote outside a
              volume are lost. Its image and its volumes stay. This cannot be
              undone.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Keep it</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => remove.mutate()}
            >
              Remove container
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      )}
    </AlertDialog>
  )
}

/** The facts about a container that people look up, from Docker's own description. */
function Details({ details }: { details: ContainerDetails }) {
  const command = [details.Path, ...(details.Args ?? [])]
    .filter(Boolean)
    .join(" ")
  const restart = details.HostConfig?.RestartPolicy?.Name || "no"
  const ports = Object.entries(details.NetworkSettings?.Ports ?? {}).flatMap(
    ([containerPort, bindings]) =>
      (bindings ?? []).map(
        (binding) =>
          `${binding.HostIp || "0.0.0.0"}:${binding.HostPort} → ${containerPort}`
      )
  )
  const mounts = (details.Mounts ?? []).map(
    (mount) =>
      `${mount.Name || mount.Source} → ${mount.Destination}${mount.RW === false ? " (read only)" : ""}`
  )
  const networks = Object.entries(details.NetworkSettings?.Networks ?? {}).map(
    ([network, settings]) =>
      settings.IPAddress ? `${network} (${settings.IPAddress})` : network
  )
  const environment = details.Config?.Env ?? []
  const started = details.State?.StartedAt
  const isRunning = details.State?.Running === true

  return (
    <dl className="grid grid-cols-1 gap-x-8 gap-y-5 py-2 sm:grid-cols-[12rem_1fr]">
      <Fact term="ID">
        <span className="font-mono text-xs">{shortId(details.Id)}</span>
      </Fact>
      <Fact term="Image">
        <span className="font-mono text-xs break-all">
          {details.Config?.Image}
        </span>
      </Fact>
      <Fact term="Command">
        <span className="font-mono text-xs break-all">{command}</span>
      </Fact>
      <Fact term="Created">{dateTime(details.Created)}</Fact>
      <Fact term={isRunning ? "Running since" : "Last started"}>
        {isRunning
          ? `${dateTime(started)} (${timeAgo(started)})`
          : dateTime(started)}
      </Fact>
      {!isRunning && details.State?.ExitCode !== undefined ? (
        <Fact term="Exit code">{String(details.State.ExitCode)}</Fact>
      ) : null}
      <Fact term="Restart policy">{restart}</Fact>
      <Fact term="Published ports">
        <ValueList
          values={ports}
          empty="None. Nothing outside the server can reach it."
        />
      </Fact>
      <Fact term="Mounts">
        <ValueList
          values={mounts}
          empty="None. Everything it writes is lost when it is removed."
        />
      </Fact>
      <Fact term="Networks">
        <ValueList values={networks} empty="None" />
      </Fact>
      <Fact term="Environment">
        <EnvironmentList entries={environment} />
      </Fact>
    </dl>
  )
}

function Fact({ term, children }: { term: string; children: ReactNode }) {
  return (
    <>
      <dt className="text-sm text-muted-foreground">{term}</dt>
      <dd className="min-w-0 text-sm">{children}</dd>
    </>
  )
}

function ValueList({ values, empty }: { values: string[]; empty: string }) {
  if (values.length === 0) {
    return <span className="text-muted-foreground">{empty}</span>
  }

  return (
    <ul className="flex flex-col gap-1">
      {values.map((value) => (
        <li key={value} className="font-mono text-xs break-all">
          {value}
        </li>
      ))}
    </ul>
  )
}
