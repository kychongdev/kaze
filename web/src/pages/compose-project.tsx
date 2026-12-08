import { useState } from "react"
import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import {
  RiDeleteBinLine,
  RiDownloadCloud2Line,
  RiFileTextLine,
  RiHistoryLine,
  RiImportLine,
  RiRestartLine,
  RiStopLine,
  RiUploadCloud2Line,
} from "@remixicon/react"
import { toast } from "sonner"

import {
  api,
  can,
  isStatus,
  messageOf,
  unwrap,
  type ComposeProjectDetail,
  type ComposeVersion,
  type Server,
} from "@/api/client"
import {
  composeFilesQuery,
  composeProjectQuery,
  composeVersionsQuery,
  meQuery,
  serverQuery,
} from "@/api/queries"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows } from "@/components/states"
import { ComposeState, ContainerState, DeployResult } from "@/components/status"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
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
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import { Field, FieldLabel } from "@/components/ui/field"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { ComposeBreadcrumb } from "@/features/compose-breadcrumb"
import { ComposeEditor, type ComposeFiles } from "@/features/compose-editor"
import { ComposeOutput, useComposeRun } from "@/features/compose-run"
import { dateTime, timeAgo } from "@/lib/format"
import { usePageTitle } from "@/lib/use-page-title"

type Run = ReturnType<typeof useComposeRun>

/** One Compose project: what runs, its files, and its history. */
export function ComposeProjectPage({
  serverId,
  name,
}: {
  serverId: string
  name: string
}) {
  const server = useQuery(serverQuery(serverId))
  const project = useQuery(composeProjectQuery(serverId, name))
  const run = useComposeRun(serverId)

  usePageTitle(`${name} · Compose`)

  const breadcrumb = (
    <ComposeBreadcrumb
      serverId={serverId}
      serverName={server.data?.name}
      page={name}
    />
  )

  if (project.isPending || server.isPending) {
    return (
      <>
        {breadcrumb}
        <div className="flex flex-col gap-4" role="status">
          <span className="sr-only">Loading the project</span>
          <Skeleton className="h-8 w-64" />
          <Skeleton className="h-4 w-96 max-w-full" />
        </div>
      </>
    )
  }

  if (project.isError || server.isError) {
    const error = project.error ?? server.error

    return (
      <>
        {breadcrumb}
        <LoadError
          title={
            isStatus(error, 404)
              ? "There is no such Compose project on this server"
              : "The project could not be loaded"
          }
          error={error}
          onRetry={
            isStatus(error, 404)
              ? undefined
              : () => {
                  void project.refetch()
                  void server.refetch()
                }
          }
        />
      </>
    )
  }

  return (
    <>
      {breadcrumb}
      <Project server={server.data} project={project.data} run={run} />
    </>
  )
}

function Project({
  server,
  project,
  run,
}: {
  server: Server
  project: ComposeProjectDetail
  run: Run
}) {
  const { data: me } = useSuspenseQuery(meQuery)

  const canDeploy = can(me, "compose.deploy", server.group_id)
  const canRemove = can(me, "compose.remove", server.group_id)
  const canViewFiles = can(me, "compose.view_file", server.group_id)
  const isOnline = server.status === "online"

  const description = project.managed
    ? project.current
      ? `Version ${project.current.version}, saved ${timeAgo(project.current.created_at)}`
      : "Managed by Kaze"
    : `Started by hand${project.working_dir ? ` in ${project.working_dir}` : ""}. Kaze does not have its file.`

  return (
    <>
      <PageHeader
        title={project.name}
        description={description}
        actions={
          <>
            <ComposeState
              running={project.running}
              total={project.total}
              isKnown={project.containers_known}
            />
            {project.managed && canDeploy && isOnline ? (
              <ProjectActions
                server={server}
                name={project.name}
                run={run}
                canRemoveVolumes={canRemove}
              />
            ) : null}
            {project.managed && canRemove ? (
              <DeleteProject server={server} name={project.name} run={run} />
            ) : null}
          </>
        }
      />

      <div className="flex flex-col gap-10">
        <ComposeOutput lines={run.lines} state={run.state} />

        {!isOnline ? (
          <Alert>
            <AlertTitle>The server cannot be reached</AlertTitle>
            <AlertDescription>
              Kaze cannot deploy or change the project until the server's agent
              is connected again.
            </AlertDescription>
          </Alert>
        ) : null}

        {!project.managed ? (
          <ImportProject
            server={server}
            name={project.name}
            canImport={canDeploy}
          />
        ) : null}

        <Containers serverId={server.id} project={project} />

        {project.managed && canDeploy && isOnline ? (
          <EditAndDeploy
            serverId={server.id}
            name={project.name}
            run={run}
            canViewFiles={canViewFiles}
          />
        ) : null}

        {project.managed ? (
          <Versions
            server={server}
            name={project.name}
            currentVersion={project.current?.version}
            run={run}
            canDeploy={canDeploy && isOnline}
            canViewFiles={canViewFiles}
          />
        ) : null}
      </div>
    </>
  )
}

function ProjectActions({
  server,
  name,
  run,
  canRemoveVolumes,
}: {
  server: Server
  name: string
  run: Run
  canRemoveVolumes: boolean
}) {
  const path = `/servers/${server.id}/compose/${name}`
  const [isDownOpen, setIsDownOpen] = useState(false)
  const [isRemovingVolumes, setIsRemovingVolumes] = useState(false)

  return (
    <>
      <Button
        variant="outline"
        disabled={run.isRunning}
        onClick={() =>
          void run.run(`Pulling the images of ${name}`, `${path}/pull`, {
            method: "POST",
          })
        }
      >
        <RiDownloadCloud2Line data-icon="inline-start" />
        Pull
      </Button>
      <Button
        variant="outline"
        disabled={run.isRunning}
        onClick={() =>
          void run.run(`Restarting ${name}`, `${path}/restart`, {
            method: "POST",
          })
        }
      >
        <RiRestartLine data-icon="inline-start" />
        Restart
      </Button>
      <AlertDialog
        open={isDownOpen}
        onOpenChange={(isOpen) => {
          setIsDownOpen(isOpen)
          setIsRemovingVolumes(false)
        }}
      >
        <AlertDialogTrigger
          render={<Button variant="outline" disabled={run.isRunning} />}
        >
          <RiStopLine data-icon="inline-start" />
          Down
        </AlertDialogTrigger>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Take {name} down?</AlertDialogTitle>
            <AlertDialogDescription>
              Its containers and networks are stopped and removed. Kaze keeps
              the project and its files: deploying it brings it back.
            </AlertDialogDescription>
          </AlertDialogHeader>
          {canRemoveVolumes ? (
            <Field orientation="horizontal">
              <Checkbox
                id="down-volumes"
                checked={isRemovingVolumes}
                onCheckedChange={(checked) =>
                  setIsRemovingVolumes(checked === true)
                }
              />
              <FieldLabel
                htmlFor="down-volumes"
                className="font-normal tracking-normal normal-case"
              >
                Also remove its volumes, with the data in them
              </FieldLabel>
            </Field>
          ) : null}
          <AlertDialogFooter>
            <AlertDialogCancel>Keep it running</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => {
                setIsDownOpen(false)
                void run.run(
                  `Taking ${name} down`,
                  `${path}/down?volumes=${isRemovingVolumes}`,
                  { method: "POST" }
                )
              }}
            >
              Take it down
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}

function DeleteProject({
  server,
  name,
  run,
}: {
  server: Server
  name: string
  run: Run
}) {
  const navigate = useNavigate()
  const [isRemovingVolumes, setIsRemovingVolumes] = useState(false)
  const isOnline = server.status === "online"
  // A project on a server that cannot be reached can only be forgotten.
  const [isForgetting, setIsForgetting] = useState(!isOnline)
  const [isOpen, setIsOpen] = useState(false)

  const remove = async () => {
    // Closed, so what docker compose prints is not hidden behind it.
    setIsOpen(false)
    // Leaving before the data is refreshed, so this page does not ask for
    // the project it just deleted.
    await run.run(
      `Deleting ${name}`,
      `/servers/${server.id}/compose/${name}?volumes=${isRemovingVolumes}&forget=${isForgetting}`,
      { method: "DELETE" },
      async () => {
        toast.success(`${name} was deleted`)
        await navigate({
          to: "/servers/$serverId/compose",
          params: { serverId: server.id },
        })
      }
    )
  }

  return (
    <AlertDialog
      open={isOpen}
      onOpenChange={(isOpening) => {
        setIsOpen(isOpening)
        setIsRemovingVolumes(false)
        setIsForgetting(!isOnline)
      }}
    >
      <AlertDialogTrigger
        render={<Button variant="destructive" disabled={run.isRunning} />}
      >
        <RiDeleteBinLine data-icon="inline-start" />
        Delete
      </AlertDialogTrigger>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Delete {name}?</AlertDialogTitle>
          <AlertDialogDescription>
            {isForgetting
              ? "Kaze forgets the project and every stored version. Nothing on the server changes: its containers keep running. This cannot be undone."
              : "The project is taken down, the files Kaze wrote on the server are removed, and Kaze forgets every stored version. Other files in the project's folder stay. This cannot be undone."}
          </AlertDialogDescription>
        </AlertDialogHeader>
        <div className="flex flex-col gap-3">
          {!isForgetting ? (
            <Field orientation="horizontal">
              <Checkbox
                id="delete-volumes"
                checked={isRemovingVolumes}
                onCheckedChange={(checked) =>
                  setIsRemovingVolumes(checked === true)
                }
              />
              <FieldLabel
                htmlFor="delete-volumes"
                className="font-normal tracking-normal normal-case"
              >
                Also remove its volumes, with the data in them
              </FieldLabel>
            </Field>
          ) : null}
          <Field orientation="horizontal">
            <Checkbox
              id="delete-forget"
              checked={isForgetting}
              disabled={!isOnline}
              onCheckedChange={(checked) => setIsForgetting(checked === true)}
            />
            <FieldLabel
              htmlFor="delete-forget"
              className="font-normal tracking-normal normal-case"
            >
              Only forget it in Kaze; leave the server as it is
            </FieldLabel>
          </Field>
        </div>
        <AlertDialogFooter>
          <AlertDialogCancel>Keep it</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            onClick={() => void remove()}
          >
            Delete project
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

function Containers({
  serverId,
  project,
}: {
  serverId: string
  project: ComposeProjectDetail
}) {
  return (
    <section aria-labelledby="project-containers-heading">
      <h2
        id="project-containers-heading"
        className="mb-3 font-heading text-lg font-semibold"
      >
        Containers
      </h2>
      {!project.containers_known ? (
        <p className="text-sm text-muted-foreground">
          Unknown while the server cannot be reached.
        </p>
      ) : project.containers.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No containers</EmptyTitle>
            <EmptyDescription>
              The project is down. Deploying it starts its containers again.
            </EmptyDescription>
          </EmptyHeader>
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
            </TableRow>
          </TableHeader>
          <TableBody>
            {project.containers.map((container) => (
              <TableRow key={container.id}>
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
                  <ContainerState state={container.state} />
                </TableCell>
                <TableCell className="hidden max-w-64 truncate font-mono text-xs text-muted-foreground @3xl/page:table-cell">
                  {container.image}
                </TableCell>
                <TableCell className="hidden text-muted-foreground @xl/page:table-cell">
                  {container.status}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </section>
  )
}

function EditAndDeploy({
  serverId,
  name,
  run,
  canViewFiles,
}: {
  serverId: string
  name: string
  run: Run
  canViewFiles: boolean
}) {
  const current = useQuery({
    ...composeFilesQuery(serverId, name, 0),
    enabled: canViewFiles,
  })
  const [draft, setDraft] = useState<ComposeFiles | null>(null)

  const loaded: ComposeFiles | undefined = current.data
    ? { compose: current.data.compose, env: current.data.env }
    : undefined
  const files = draft ?? loaded ?? { compose: "", env: "" }
  const isChanged =
    draft !== null &&
    (loaded === undefined ||
      draft.compose !== loaded.compose ||
      draft.env !== loaded.env)

  const deploy = async () => {
    const ended = await run.run(
      `Deploying ${name}`,
      `/servers/${serverId}/compose/${name}`,
      { method: "PUT", body: files }
    )

    // The deployed files are the current version now.
    if (ended.status === "done") {
      setDraft(null)
    }
  }

  return (
    <section
      aria-labelledby="project-files-heading"
      className="flex max-w-3xl flex-col gap-4"
    >
      <div>
        <h2
          id="project-files-heading"
          className="font-heading text-lg font-semibold"
        >
          Files
        </h2>
        <p className="text-sm text-muted-foreground">
          Deploying saves the files as a new version and runs docker compose up.
          Containers whose settings did not change keep running.
        </p>
      </div>
      {!canViewFiles ? (
        <Alert>
          <AlertTitle>The current files are hidden from you</AlertTitle>
          <AlertDescription>
            Your account may deploy but not read the stored files. What you
            deploy here replaces them whole.
          </AlertDescription>
        </Alert>
      ) : current.isError ? (
        <LoadError
          title="The current files could not be loaded"
          error={current.error}
          onRetry={() => void current.refetch()}
        />
      ) : null}
      {canViewFiles && current.isPending ? (
        <div role="status" className="flex flex-col gap-2">
          <span className="sr-only">Loading the files</span>
          <Skeleton className="h-64 w-full" />
        </div>
      ) : (
        <ComposeEditor
          files={files}
          onChange={setDraft}
          isDisabled={run.isRunning}
          idPrefix="project"
        />
      )}
      <div className="flex flex-wrap items-center gap-3">
        <Button
          disabled={run.isRunning || files.compose.trim() === ""}
          onClick={() => void deploy()}
        >
          {run.isRunning ? (
            <Spinner data-icon="inline-start" />
          ) : (
            <RiUploadCloud2Line data-icon="inline-start" />
          )}
          Deploy
        </Button>
        {isChanged ? (
          <Button
            variant="ghost"
            disabled={run.isRunning}
            onClick={() => setDraft(null)}
          >
            Undo changes
          </Button>
        ) : null}
      </div>
    </section>
  )
}

function Versions({
  server,
  name,
  currentVersion,
  run,
  canDeploy,
  canViewFiles,
}: {
  server: Server
  name: string
  currentVersion?: number
  run: Run
  canDeploy: boolean
  canViewFiles: boolean
}) {
  const versions = useQuery(composeVersionsQuery(server.id, name))
  const hasActions = canDeploy || canViewFiles
  const columns = hasActions ? 5 : 4

  return (
    <section aria-labelledby="project-versions-heading">
      <div className="mb-3">
        <h2
          id="project-versions-heading"
          className="font-heading text-lg font-semibold"
        >
          Versions
        </h2>
        <p className="text-sm text-muted-foreground">
          The newest 20 are kept. Rolling back deploys a copy of an earlier
          version as a new one.
        </p>
      </div>
      {versions.isError ? (
        <LoadError
          title="The versions could not be loaded"
          error={versions.error}
          onRetry={() => void versions.refetch()}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Version</TableHead>
              <TableHead>Result</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Saved
              </TableHead>
              <TableHead className="hidden @3xl/page:table-cell">By</TableHead>
              {hasActions ? (
                <TableHead>
                  <span className="sr-only">Actions</span>
                </TableHead>
              ) : null}
            </TableRow>
          </TableHeader>
          <TableBody>
            {versions.isPending ? (
              <LoadingRows columns={columns} label="Loading versions" />
            ) : (
              versions.data.map((version) => (
                <TableRow key={version.version}>
                  <TableCell className="font-medium whitespace-nowrap">
                    {version.version}
                    {version.version === currentVersion ? (
                      <span className="text-muted-foreground"> (current)</span>
                    ) : null}
                    <span className="block text-xs font-normal text-muted-foreground">
                      {originOf(version)}
                    </span>
                  </TableCell>
                  <TableCell>
                    <DeployResult
                      exitCode={version.exit_code}
                      source={version.source}
                    />
                  </TableCell>
                  <TableCell
                    className="hidden text-muted-foreground @xl/page:table-cell"
                    title={dateTime(version.created_at)}
                  >
                    {timeAgo(version.created_at)}
                  </TableCell>
                  <TableCell className="hidden max-w-56 truncate text-muted-foreground @3xl/page:table-cell">
                    {version.created_by_email ?? "A removed user"}
                  </TableCell>
                  {hasActions ? (
                    <TableCell className="w-px py-1">
                      <div className="flex flex-col items-end gap-1 @xl/page:flex-row @xl/page:items-center">
                        {canViewFiles ? (
                          <ViewFiles
                            serverId={server.id}
                            name={name}
                            version={version.version}
                          />
                        ) : null}
                        {canDeploy && version.version !== currentVersion ? (
                          <Rollback
                            serverId={server.id}
                            name={name}
                            version={version.version}
                            run={run}
                          />
                        ) : null}
                      </div>
                    </TableCell>
                  ) : null}
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      )}
    </section>
  )
}

function originOf(version: ComposeVersion): string {
  switch (version.source) {
    case "rollback":
      return `Rolled back to ${version.restored_from ?? "an earlier version"}`
    case "import":
      return "Imported"
    default:
      return "Deployed"
  }
}

function ViewFiles({
  serverId,
  name,
  version,
}: {
  serverId: string
  name: string
  version: number
}) {
  const [isOpen, setIsOpen] = useState(false)
  const files = useQuery({
    ...composeFilesQuery(serverId, name, version),
    enabled: isOpen,
  })

  return (
    <Dialog open={isOpen} onOpenChange={setIsOpen}>
      <DialogTrigger render={<Button variant="ghost" size="sm" />}>
        <RiFileTextLine data-icon="inline-start" />
        Files
      </DialogTrigger>
      <DialogContent className="sm:max-w-3xl">
        <DialogHeader>
          <DialogTitle>
            {name}, version {version}
          </DialogTitle>
          <DialogDescription>
            The files as they were saved. The .env file may hold secrets.
          </DialogDescription>
        </DialogHeader>
        {files.isPending ? (
          <div role="status">
            <span className="sr-only">Loading the files</span>
            <Skeleton className="h-48 w-full" />
          </div>
        ) : files.isError ? (
          <LoadError
            title="The files could not be loaded"
            error={files.error}
          />
        ) : (
          <div className="flex max-h-[70svh] flex-col gap-4 overflow-auto">
            <FileBlock title="compose.yaml" content={files.data.compose} />
            <FileBlock
              title=".env"
              content={files.data.env}
              empty="This version has no .env file."
            />
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}

function FileBlock({
  title,
  content,
  empty,
}: {
  title: string
  content: string
  empty?: string
}) {
  return (
    <div className="flex flex-col gap-1">
      <h3 className="text-xs font-medium tracking-wide uppercase">{title}</h3>
      {content === "" && empty ? (
        <p className="text-sm text-muted-foreground">{empty}</p>
      ) : (
        <pre className="overflow-auto bg-muted p-3 font-mono text-xs/5">
          {content}
        </pre>
      )}
    </div>
  )
}

function Rollback({
  serverId,
  name,
  version,
  run,
}: {
  serverId: string
  name: string
  version: number
  run: Run
}) {
  const [isOpen, setIsOpen] = useState(false)

  return (
    <AlertDialog open={isOpen} onOpenChange={setIsOpen}>
      <AlertDialogTrigger
        render={<Button variant="ghost" size="sm" disabled={run.isRunning} />}
      >
        <RiHistoryLine data-icon="inline-start" />
        Roll back
      </AlertDialogTrigger>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Roll back to version {version}?</AlertDialogTitle>
          <AlertDialogDescription>
            Kaze saves a copy of version {version} as a new version and deploys
            it. Containers whose settings change are replaced.
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>Keep the current one</AlertDialogCancel>
          <AlertDialogAction
            onClick={() => {
              setIsOpen(false)
              void run.run(
                `Rolling ${name} back to version ${version}`,
                `/servers/${serverId}/compose/${name}/rollback`,
                { method: "POST", body: { version } }
              )
            }}
          >
            Roll back
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

function ImportProject({
  server,
  name,
  canImport,
}: {
  server: Server
  name: string
  canImport: boolean
}) {
  const queryClient = useQueryClient()
  const [files, setFiles] = useState<ComposeFiles>({ compose: "", env: "" })

  const importFiles = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/servers/{id}/compose/{name}/import", {
          params: { path: { id: server.id, name } },
          body: { compose: files.compose, env: files.env },
        })
      ),
    onSuccess: () => {
      toast.success(`Kaze manages ${name} now`)
      void queryClient.invalidateQueries({
        queryKey: ["servers", server.id, "compose"],
      })
    },
    onError: (error) => {
      toast.error(`${name} was not imported`, {
        description: messageOf(error),
      })
    },
  })

  return (
    <section
      aria-labelledby="project-import-heading"
      className="flex max-w-3xl flex-col gap-4"
    >
      <div>
        <h2
          id="project-import-heading"
          className="font-heading text-lg font-semibold"
        >
          Import
        </h2>
        <p className="text-sm text-muted-foreground">
          This project was started on the server by hand, so Kaze shows it but
          cannot change it.{" "}
          {canImport
            ? "Paste its files to let Kaze manage it. Nothing is deployed until you deploy it."
            : "Someone allowed to deploy Compose projects can import its files."}
        </p>
      </div>
      {canImport ? (
        <>
          <Alert>
            <AlertTitle>Relative paths will point somewhere else</AlertTitle>
            <AlertDescription>
              From its next deploy the project runs in Kaze's own folder on the
              server, not in its current folder. A bind mount such as ./data
              would then start empty: change it to a full path first.
            </AlertDescription>
          </Alert>
          <ComposeEditor
            files={files}
            onChange={setFiles}
            isDisabled={importFiles.isPending}
            idPrefix="import"
          />
          <div>
            <Button
              disabled={importFiles.isPending || files.compose.trim() === ""}
              onClick={() => importFiles.mutate()}
            >
              {importFiles.isPending ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <RiImportLine data-icon="inline-start" />
              )}
              Import files
            </Button>
          </div>
        </>
      ) : null}
    </section>
  )
}
