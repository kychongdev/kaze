import { useState, type FormEvent } from "react"
import {
  type InfiniteData,
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { toast } from "sonner"

import {
  api,
  can,
  messageOf,
  unwrap,
  type Backup,
  type BackupRestore,
  type BackupRun,
  type Me,
  type Server,
} from "@/api/client"
import { serversQuery, volumesQuery } from "@/api/queries"
import { LoadError, LoadingRows, RefreshFailed } from "@/components/states"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { restoreText, runText } from "@/lib/backups"
import { timeAgo, zonedDateTime } from "@/lib/format"
import { formatBytes } from "@/lib/metrics"

const PAGE_SIZE = 50
/** How often a list is read while something in it waits or runs, and otherwise. */
const BUSY_MS = 3_000
const IDLE_MS = 30_000

const VOLUME_NAME = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$/

function ServerName({ id, name }: { id?: string; name: string }) {
  return id ? (
    <Link
      to="/servers/$serverId"
      params={{ serverId: id }}
      className="underline-offset-4 hover:underline"
    >
      {name}
    </Link>
  ) : (
    name
  )
}

function LoadMore({
  hasNextPage,
  isFetchingNextPage,
  fetchNextPage,
  label,
}: {
  hasNextPage: boolean
  isFetchingNextPage: boolean
  fetchNextPage: () => void
  label: string
}) {
  return hasNextPage ? (
    <div>
      <Button
        variant="outline"
        disabled={isFetchingNextPage}
        onClick={fetchNextPage}
      >
        {isFetchingNextPage ? <Spinner data-icon="inline-start" /> : null}
        {label}
      </Button>
    </div>
  ) : null
}

const isBusy = (run: BackupRun) => !run.ended_at

/* Backups */

/** The backups in storage, newest first, and the way to restore one. */
export function Backups({ me }: { me: Me }) {
  const queryClient = useQueryClient()
  const backups = useInfiniteQuery({
    queryKey: ["backups", "list"],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/backups", {
          params: { query: { before_id: pageParam, limit: PAGE_SIZE } },
        })
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) =>
      page.length === PAGE_SIZE ? page[page.length - 1].id : undefined,
    // A run that is going on adds backups, so they are read as often as the
    // runs are.
    refetchInterval: () =>
      queryClient
        .getQueryData<InfiniteData<BackupRun[]>>(["backups", "runs"])
        ?.pages[0]?.some(isBusy)
        ? BUSY_MS
        : IDLE_MS,
  })
  const servers = useQuery({ ...serversQuery, retry: false })
  const [restoring, setRestoring] = useState<Backup | null>(null)

  const list = backups.data?.pages.flat() ?? []
  const canRestore = can(me, "backup.restore")

  return (
    <section aria-labelledby="backups-heading" className="flex flex-col gap-4">
      <h2 id="backups-heading" className="font-heading text-lg font-semibold">
        Backups
      </h2>

      {backups.isRefetchError && backups.data ? (
        <RefreshFailed error={backups.error} />
      ) : null}

      {backups.isError && !backups.data ? (
        <LoadError
          title="The backups could not be loaded"
          error={backups.error}
          onRetry={() => void backups.refetch()}
        />
      ) : backups.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No backups yet</EmptyTitle>
            <EmptyDescription>
              Each volume a plan copies shows up here, with the way to restore
              it.
            </EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Volume</TableHead>
                <TableHead className="hidden @xl/page:table-cell">
                  Server
                </TableHead>
                <TableHead className="hidden @xl/page:table-cell">
                  Size
                </TableHead>
                <TableHead className="hidden @xl/page:table-cell">
                  Made
                </TableHead>
                <TableHead>
                  <span className="sr-only">Actions</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {backups.isPending ? (
                <LoadingRows columns={5} label="Loading backups" />
              ) : (
                list.map((backup) => (
                  <TableRow key={backup.id}>
                    <TableCell className="align-top font-mono text-xs break-all whitespace-normal">
                      {backup.volume}
                      <p className="font-sans text-sm text-muted-foreground @xl/page:hidden">
                        {backup.server_name}, {formatBytes(backup.size)},{" "}
                        {timeAgo(backup.created_at)}
                      </p>
                    </TableCell>
                    <TableCell className="hidden align-top @xl/page:table-cell">
                      <ServerName
                        id={backup.server_id}
                        name={backup.server_name}
                      />
                    </TableCell>
                    <TableCell className="hidden align-top text-muted-foreground tabular-nums @xl/page:table-cell">
                      {formatBytes(backup.size)}
                    </TableCell>
                    <TableCell
                      className="hidden align-top text-muted-foreground @xl/page:table-cell"
                      title={zonedDateTime(backup.created_at)}
                    >
                      {timeAgo(backup.created_at)}
                    </TableCell>
                    <TableCell className="w-px py-1 align-top">
                      {canRestore ? (
                        <div className="flex justify-end">
                          <Button
                            variant="ghost"
                            size="sm"
                            disabled={servers.isPending}
                            onClick={() => setRestoring(backup)}
                          >
                            Restore
                            <span className="sr-only">
                              {" "}
                              {backup.volume} from {timeAgo(backup.created_at)}
                            </span>
                          </Button>
                        </div>
                      ) : null}
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>

          <LoadMore
            hasNextPage={backups.hasNextPage}
            isFetchingNextPage={backups.isFetchingNextPage}
            fetchNextPage={() => void backups.fetchNextPage()}
            label="Load older backups"
          />
        </>
      )}

      <Dialog
        open={restoring !== null}
        onOpenChange={(isOpen) => !isOpen && setRestoring(null)}
      >
        {restoring ? (
          <RestoreForm
            key={restoring.id}
            me={me}
            backup={restoring}
            servers={servers.data ?? []}
            serversError={servers.isError ? servers.error : undefined}
            onDone={() => setRestoring(null)}
          />
        ) : null}
      </Dialog>
    </section>
  )
}

function RestoreForm({
  me,
  backup,
  servers,
  serversError,
  onDone,
}: {
  me: Me
  backup: Backup
  servers: Server[]
  serversError: unknown
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const serverItems = servers
    .filter((server) => can(me, "backup.restore", server.group_id))
    .map((server) => ({
      value: server.id,
      label:
        server.status === "online" ? server.name : `${server.name} (offline)`,
    }))
  // Only the backup's own server is chosen for you: a restore onto another
  // server is a choice to make, not a default.
  const [serverId, setServerId] = useState(() =>
    serverItems.some((item) => item.value === backup.server_id)
      ? (backup.server_id ?? "")
      : ""
  )
  const [volume, setVolume] = useState(backup.volume)
  const [isOverwrite, setIsOverwrite] = useState(false)
  const [typed, setTyped] = useState("")

  const target = servers.find((server) => server.id === serverId)
  const serverName = target?.name ?? "the server"
  const volumes = useQuery({
    ...volumesQuery(serverId),
    enabled: target !== undefined && can(me, "volume.view", target.group_id),
    retry: false,
  })
  const existing = volumes.data?.find((item) => item.name === volume)
  const project = existing?.labels["com.docker.compose.project"]

  const isVolumeValid = VOLUME_NAME.test(volume)
  const isConfirmed = !isOverwrite || typed === volume
  const isComplete = serverId !== "" && isVolumeValid && isConfirmed

  const restore = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/backups/{backupId}/restore", {
          params: { path: { backupId: backup.id } },
          body: { server_id: serverId, volume, overwrite: isOverwrite },
        })
      ),
    onSuccess: async (started) => {
      toast.success(
        `Restoring into ${started.volume} on ${started.server_name}`
      )
      onDone()
      await queryClient.invalidateQueries({ queryKey: ["backups", "restores"] })
    },
  })

  function submit(event: FormEvent) {
    event.preventDefault()

    // Enter in a field never replaces a volume: that takes the button.
    if (isComplete && !isOverwrite) {
      restore.mutate()
    }
  }

  // A different server or volume needs the name typed again.
  function changeServer(value: string) {
    setServerId(value)
    setTyped("")
  }

  function changeVolume(value: string) {
    setVolume(value)
    setTyped("")
  }

  return (
    <DialogContent className="max-h-[90dvh] overflow-y-auto">
      <DialogHeader className="pr-10">
        <DialogTitle>Restore {backup.volume}</DialogTitle>
        <DialogDescription>
          The backup from {zonedDateTime(backup.created_at)} on{" "}
          {backup.server_name}. A volume that does not exist is made.
        </DialogDescription>
      </DialogHeader>

      <form id="restore-form" onSubmit={submit} noValidate>
        <FieldGroup className="gap-6">
          {restore.isError ? (
            <Alert variant="destructive">
              <AlertTitle>The restore did not start</AlertTitle>
              <AlertDescription>{messageOf(restore.error)}</AlertDescription>
            </Alert>
          ) : null}

          <Field>
            <FieldLabel htmlFor="restore-server">Into server</FieldLabel>
            <Select
              items={serverItems}
              value={serverId}
              onValueChange={(value) => changeServer(value as string)}
            >
              <SelectTrigger id="restore-server" className="w-full">
                <SelectValue placeholder="Choose a server" />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {serverItems.map((item) => (
                    <SelectItem key={item.value} value={item.value}>
                      {item.label}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
            {serversError ? (
              <FieldDescription className="text-destructive">
                The servers could not be loaded: {messageOf(serversError)}
              </FieldDescription>
            ) : serverItems.length === 0 ? (
              <FieldDescription>
                You may not restore onto any server.
              </FieldDescription>
            ) : serverId === "" ? (
              <FieldDescription>
                {backup.server_id
                  ? "Choose where the backup goes."
                  : `${backup.server_name} is gone. Choose where the backup goes.`}
              </FieldDescription>
            ) : null}
          </Field>

          <Field data-invalid={!isVolumeValid || undefined}>
            <FieldLabel htmlFor="restore-volume">Into volume</FieldLabel>
            <Input
              id="restore-volume"
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
              aria-invalid={!isVolumeValid || undefined}
              value={volume}
              onChange={(event) => changeVolume(event.target.value)}
            />
            <FieldDescription>
              {isVolumeValid
                ? "Another name restores next to the volume, so you can look before you replace it."
                : "Letters, digits, dots, dashes and underscores, starting with a letter or digit."}
            </FieldDescription>
            {serverId !== "" && isVolumeValid ? (
              <VolumeState
                isUnknown={!volumes.isSuccess}
                isPending={volumes.isFetching && !volumes.data}
                exists={existing !== undefined}
                project={project}
                volume={volume}
                serverName={serverName}
              />
            ) : null}
          </Field>

          <Field orientation="horizontal">
            <Checkbox
              id="restore-overwrite"
              checked={isOverwrite}
              onCheckedChange={(checked) => {
                setIsOverwrite(checked === true)
                setTyped("")
              }}
            />
            <FieldContent className="gap-0.5">
              <FieldLabel
                htmlFor="restore-overwrite"
                className="font-normal tracking-normal normal-case"
              >
                Replace the volume if it exists
              </FieldLabel>
              <FieldDescription>
                Off, a volume that exists is left alone and the restore fails.
              </FieldDescription>
            </FieldContent>
          </Field>

          {isOverwrite ? (
            <>
              <Alert variant="destructive">
                <AlertTitle>
                  Everything in {volume || "the volume"} on {serverName} is lost
                </AlertTitle>
                <AlertDescription>
                  The server first reads the whole backup to be sure it is
                  sound. Then the containers that use the volume stop, its files
                  are deleted and the backup is unpacked in their place, and the
                  containers start again. If the unpacking fails, they stay
                  stopped. This cannot be undone.
                </AlertDescription>
              </Alert>
              <Field>
                <FieldLabel htmlFor="restore-confirm">
                  Type {volume || "the volume name"} to replace it
                </FieldLabel>
                <Input
                  id="restore-confirm"
                  autoComplete="off"
                  spellCheck={false}
                  className="font-mono"
                  value={typed}
                  onChange={(event) => setTyped(event.target.value)}
                />
              </Field>
            </>
          ) : null}
        </FieldGroup>
      </form>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onDone}>
          Cancel
        </Button>
        {isOverwrite ? (
          <Button
            type="button"
            variant="destructive"
            disabled={restore.isPending || !isComplete}
            onClick={() => restore.mutate()}
          >
            {restore.isPending ? <Spinner data-icon="inline-start" /> : null}
            Replace and restore
          </Button>
        ) : (
          <Button
            type="submit"
            form="restore-form"
            disabled={restore.isPending || !isComplete}
          >
            {restore.isPending ? <Spinner data-icon="inline-start" /> : null}
            Restore
          </Button>
        )}
      </DialogFooter>
    </DialogContent>
  )
}

/** Whether the volume is on the server, as far as Kaze can tell. */
function VolumeState({
  isUnknown,
  isPending,
  exists,
  project,
  volume,
  serverName,
}: {
  isUnknown: boolean
  isPending: boolean
  exists: boolean
  project?: string
  volume: string
  serverName: string
}) {
  if (isPending) {
    return (
      <FieldDescription className="flex items-center gap-2">
        <Spinner /> Looking for {volume} on {serverName}
      </FieldDescription>
    )
  }

  if (isUnknown) {
    return (
      <FieldDescription>
        Kaze could not tell whether {volume} is on {serverName}.
      </FieldDescription>
    )
  }

  if (!exists) {
    return (
      <FieldDescription>
        {serverName} has no volume {volume}: the restore makes it.
      </FieldDescription>
    )
  }

  return (
    <FieldDescription className="text-warning">
      {serverName} has a volume {volume}
      {project ? `, used by the Compose project ${project}` : ""}. Without
      replacing, the restore fails.
    </FieldDescription>
  )
}

/* Restores */

const isRestoring = (restore: BackupRestore) => !restore.ended_at

/** The restores of the last 90 days, newest first. */
export function Restores() {
  const restores = useQuery({
    queryKey: ["backups", "restores"],
    queryFn: () =>
      unwrap(api.GET("/backup-restores", { params: { query: { limit: 20 } } })),
    refetchInterval: (query) =>
      query.state.data?.some(isRestoring) ? BUSY_MS : IDLE_MS,
  })

  const list = restores.data ?? []

  if (restores.isSuccess && list.length === 0) {
    return null
  }

  return (
    <section aria-labelledby="restores-heading" className="flex flex-col gap-4">
      <h2 id="restores-heading" className="font-heading text-lg font-semibold">
        Restores
      </h2>

      {restores.isRefetchError && restores.data ? (
        <RefreshFailed error={restores.error} />
      ) : null}

      {restores.isError && !restores.data ? (
        <LoadError
          title="The restores could not be loaded"
          error={restores.error}
          onRetry={() => void restores.refetch()}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Into</TableHead>
              <TableHead>Result</TableHead>
              <TableHead className="hidden @xl/page:table-cell">From</TableHead>
              <TableHead className="hidden @xl/page:table-cell">When</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {restores.isPending ? (
              <LoadingRows columns={4} label="Loading restores" />
            ) : (
              list.map((restore) => (
                <TableRow key={restore.id}>
                  <TableCell className="align-top whitespace-normal">
                    <span className="font-mono text-xs break-all">
                      {restore.volume}
                    </span>
                    <p className="text-muted-foreground">
                      on{" "}
                      <ServerName
                        id={restore.server_id}
                        name={restore.server_name}
                      />
                    </p>
                  </TableCell>
                  <TableCell className="align-top whitespace-normal">
                    <span className="flex items-center gap-2">
                      {isRestoring(restore) ? <Spinner /> : null}
                      {restoreText(restore)}
                    </span>
                    {restore.overwrite ? (
                      <p className="text-muted-foreground">
                        Allowed to replace the volume
                      </p>
                    ) : null}
                    {restore.error ? (
                      <p className="mt-1 break-words text-destructive">
                        {restore.error}
                      </p>
                    ) : null}
                    <p className="text-muted-foreground @xl/page:hidden">
                      {timeAgo(restore.started_at)}
                    </p>
                  </TableCell>
                  <TableCell className="hidden align-top whitespace-normal text-muted-foreground @xl/page:table-cell">
                    <span className="font-mono text-xs break-all">
                      {restore.from_volume}
                    </span>{" "}
                    on {restore.from_server}
                  </TableCell>
                  <TableCell
                    className="hidden align-top text-muted-foreground @xl/page:table-cell"
                    title={zonedDateTime(restore.started_at)}
                  >
                    {timeAgo(restore.started_at)}
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      )}
    </section>
  )
}

/* Runs */

/** Each time a plan ran, and what it stored. */
export function Runs() {
  const runs = useInfiniteQuery({
    queryKey: ["backups", "runs"],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/backup-runs", {
          params: { query: { before_id: pageParam, limit: PAGE_SIZE } },
        })
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) =>
      page.length === PAGE_SIZE ? page[page.length - 1].id : undefined,
    refetchInterval: (query) =>
      query.state.data?.pages[0]?.some(isBusy) ? BUSY_MS : IDLE_MS,
  })
  const list = runs.data?.pages.flat() ?? []

  return (
    <section aria-labelledby="runs-heading" className="flex flex-col gap-4">
      <h2 id="runs-heading" className="font-heading text-lg font-semibold">
        Runs
      </h2>

      {runs.isRefetchError && runs.data ? (
        <RefreshFailed error={runs.error} />
      ) : null}

      {runs.isError && !runs.data ? (
        <LoadError
          title="The runs could not be loaded"
          error={runs.error}
          onRetry={() => void runs.refetch()}
        />
      ) : runs.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No runs yet</EmptyTitle>
            <EmptyDescription>
              Each time a plan runs, how much it stored and anything that failed
              shows up here.
            </EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Plan</TableHead>
                <TableHead>Result</TableHead>
                <TableHead className="hidden @xl/page:table-cell">
                  Server
                </TableHead>
                <TableHead className="hidden @xl/page:table-cell">
                  When
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {runs.isPending ? (
                <LoadingRows columns={4} label="Loading runs" />
              ) : (
                list.map((run) => <RunRow key={run.id} run={run} />)
              )}
            </TableBody>
          </Table>

          <LoadMore
            hasNextPage={runs.hasNextPage}
            isFetchingNextPage={runs.isFetchingNextPage}
            fetchNextPage={() => void runs.fetchNextPage()}
            label="Load older runs"
          />
        </>
      )}
    </section>
  )
}

function RunRow({ run }: { run: BackupRun }) {
  const when = run.ended_at ?? run.started_at ?? run.requested_at
  const hasProblem = run.error !== undefined || run.failures.length > 0
  const retention = run.retention_failures

  return (
    <TableRow>
      <TableCell className="align-top font-medium whitespace-normal">
        {run.plan_name}
        {run.trigger === "manual" ? (
          <span className="font-normal text-muted-foreground"> (by hand)</span>
        ) : null}
      </TableCell>
      <TableCell className="align-top whitespace-normal">
        <span className="flex items-center gap-2">
          {isBusy(run) && run.started_at ? <Spinner /> : null}
          {runText(run)}
        </span>
        {hasProblem ? (
          <ul className="mt-1 flex flex-col gap-0.5 text-destructive">
            {run.error ? <li>{run.error}</li> : null}
            {run.failures.map((failure) => (
              <li key={failure} className="break-words">
                {failure}
              </li>
            ))}
          </ul>
        ) : null}
        {retention.length > 0 ? (
          <div className="mt-1 text-warning">
            <p>Old backups were not all deleted:</p>
            <ul className="flex flex-col gap-0.5">
              {retention.map((failure) => (
                <li key={failure} className="break-words">
                  {failure}
                </li>
              ))}
            </ul>
          </div>
        ) : null}
        <p className="text-muted-foreground @xl/page:hidden">
          {run.server_name}, {timeAgo(when)}
        </p>
      </TableCell>
      <TableCell className="hidden align-top @xl/page:table-cell">
        <ServerName id={run.server_id} name={run.server_name} />
      </TableCell>
      <TableCell
        className="hidden align-top text-muted-foreground @xl/page:table-cell"
        title={zonedDateTime(when)}
      >
        {timeAgo(when)}
      </TableCell>
    </TableRow>
  )
}
