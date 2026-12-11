import { useRef, useState, type FormEvent } from "react"
import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { DownloadIcon, Trash2Icon } from "lucide-react"
import { toast } from "sonner"

import { api, ApiError, can, messageOf, unwrap } from "@/api/client"
import {
  containersQuery,
  imagesQuery,
  meQuery,
  serverQuery,
} from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { ServerUnreachable } from "@/components/server-unreachable"
import { LoadError, LoadingRows } from "@/components/states"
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
import { Button } from "@/components/ui/button"
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import {
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { readEventStream } from "@/lib/event-stream"
import { dateTime, shortId, timeAgo } from "@/lib/format"
import {
  NO_PULL,
  imageNames,
  imageRows,
  isUnused,
  nextPull,
  pullText,
  totalSize,
  unusedRows,
  type ImageRow,
  type PullProgress,
} from "@/lib/images"
import { formatBytes } from "@/lib/metrics"
import { useMountEffect } from "@/lib/use-mount-effect"
import { usePageTitle } from "@/lib/use-page-title"

/** The images on one server, which containers use them, and pulling and removing them. */
export function ImagesPage({ serverId }: { serverId: string }) {
  const { data: me } = useSuspenseQuery(meQuery)
  const server = useQuery(serverQuery(serverId))
  const groupId = server.data?.group_id
  const isOnline = server.data?.status === "online"
  const canView = server.data === undefined || can(me, "image.view", groupId)
  // Not asked for by an account that would only be refused.
  const images = useQuery({
    ...imagesQuery(serverId),
    enabled: server.data !== undefined && canView && isOnline,
  })
  const containers = useQuery({
    ...containersQuery(serverId),
    enabled:
      server.data !== undefined &&
      isOnline &&
      can(me, "container.view", groupId),
  })

  usePageTitle(server.data ? `Images · ${server.data.name}` : "Images")

  const canPull = can(me, "image.pull", groupId)
  const canRemove = can(me, "image.remove", groupId)
  const canPrune = can(me, "system.prune", groupId)
  const rows = imageRows(images.data ?? [], containers.data)
  const unused = unusedRows(rows)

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
          <BreadcrumbPage>Images</BreadcrumbPage>
        </BreadcrumbItem>
      </BreadcrumbList>
    </Breadcrumb>
  )

  if (!canView) {
    return (
      <>
        {crumbs}
        <NotAllowed>
          Your account may not see the images of the servers in this group. A
          Kaze administrator can change that.
        </NotAllowed>
      </>
    )
  }

  if (server.isError) {
    return (
      <>
        {crumbs}
        <LoadError
          title="The server could not be loaded"
          error={server.error}
          onRetry={() => void server.refetch()}
        />
      </>
    )
  }

  if (server.data && !isOnline) {
    return (
      <>
        {crumbs}
        <PageHeader title="Images" />
        <ServerUnreachable server={server.data} />
      </>
    )
  }

  return (
    <>
      {crumbs}
      <PageHeader
        title="Images"
        description="The images on this server. A container is made from an image, and an image no container uses only takes space."
        actions={
          canPrune && images.isSuccess ? (
            <RemoveUnused serverId={serverId} unused={unused} />
          ) : null
        }
      />
      <div className="flex flex-col gap-6">
        {canPull ? <PullImage serverId={serverId} /> : null}
        {images.isError ? (
          <LoadError
            title="The images could not be loaded"
            error={images.error}
            onRetry={() => void images.refetch()}
          />
        ) : images.isSuccess && rows.length === 0 ? (
          <Empty className="border">
            <EmptyHeader>
              <EmptyTitle>No images on this server</EmptyTitle>
              <EmptyDescription>
                {canPull
                  ? "Pull one by its name above. Images also arrive when a container or a Compose project is started."
                  : "Images arrive when a container or a Compose project is started."}
              </EmptyDescription>
            </EmptyHeader>
          </Empty>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Image</TableHead>
                <TableHead className="hidden @xl/page:table-cell">
                  Used by
                </TableHead>
                <TableHead className="text-right">Size</TableHead>
                <TableHead className="hidden @3xl/page:table-cell">
                  Made
                </TableHead>
                {canRemove ? (
                  <TableHead>
                    <span className="sr-only">Actions</span>
                  </TableHead>
                ) : null}
              </TableRow>
            </TableHeader>
            <TableBody>
              {images.isPending ? (
                <LoadingRows
                  columns={canRemove ? 5 : 4}
                  label="Loading images"
                />
              ) : (
                rows.map((row) => (
                  <ImageTableRow
                    key={row.image.id}
                    serverId={serverId}
                    row={row}
                    canRemove={canRemove}
                  />
                ))
              )}
            </TableBody>
          </Table>
        )}
      </div>
    </>
  )
}

function ImageTableRow({
  serverId,
  row,
  canRemove,
}: {
  serverId: string
  row: ImageRow
  canRemove: boolean
}) {
  const { image, usedBy } = row
  const names = imageNames(image)

  return (
    <TableRow>
      <TableCell className="max-w-0 min-w-48">
        <ul className="flex flex-col gap-0.5">
          {names.length === 0 ? (
            <li className="text-muted-foreground">No name</li>
          ) : (
            names.map((name) => (
              <li key={name} className="font-mono text-xs break-all">
                {name}
              </li>
            ))
          )}
        </ul>
        <span className="font-mono text-xs text-muted-foreground">
          {shortId(image.id)}
        </span>
      </TableCell>
      <TableCell className="hidden @xl/page:table-cell">
        <UsedBy serverId={serverId} row={row} />
      </TableCell>
      <TableCell className="text-right whitespace-nowrap tabular-nums">
        {formatBytes(image.size)}
      </TableCell>
      <TableCell
        className="hidden whitespace-nowrap @3xl/page:table-cell"
        title={dateTime(image.created_at)}
      >
        {timeAgo(image.created_at)}
      </TableCell>
      {canRemove ? (
        <TableCell className="text-right">
          <RemoveImage
            serverId={serverId}
            row={row}
            name={names[0] ?? shortId(image.id)}
            usedBy={usedBy}
          />
        </TableCell>
      ) : null}
    </TableRow>
  )
}

function UsedBy({ serverId, row }: { serverId: string; row: ImageRow }) {
  if (row.usedBy === undefined) {
    const count = row.image.containers

    return (
      <span className="text-muted-foreground">
        {count < 0
          ? "Unknown"
          : count === 0
            ? "No container"
            : count === 1
              ? "1 container"
              : `${count} containers`}
      </span>
    )
  }

  if (row.usedBy.length === 0) {
    return <span className="text-muted-foreground">No container</span>
  }

  return <ContainerLinks serverId={serverId} names={row.usedBy} />
}

function ContainerLinks({
  serverId,
  names,
}: {
  serverId: string
  names: string[]
}) {
  return (
    <ul className="flex flex-col gap-0.5">
      {names.map((name) => (
        <li key={name}>
          <Link
            to="/servers/$serverId/containers/$containerId"
            params={{ serverId, containerId: name }}
            search={{}}
            className="underline-offset-4 hover:underline"
          >
            {name}
          </Link>
        </li>
      ))}
    </ul>
  )
}

/** Pulls an image by its name and shows how far it got. */
function PullImage({ serverId }: { serverId: string }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState("")
  const [isPulling, setIsPulling] = useState(false)
  const [progress, setProgress] = useState(NO_PULL)
  const [problem, setProblem] = useState("")
  const abort = useRef<AbortController | null>(null)

  // Leaving the page stops the reading. Docker finishes the pull anyway.
  useMountEffect(() => () => abort.current?.abort())

  const pull = async (event: FormEvent) => {
    event.preventDefault()

    const image = name.trim()
    if (image === "" || isPulling) {
      return
    }

    const controller = new AbortController()
    abort.current = controller

    setIsPulling(true)
    setProblem("")
    setProgress(NO_PULL)

    let failure = ""
    let isDone = false

    try {
      await readEventStream(
        `/servers/${serverId}/docker/images/pull`,
        controller.signal,
        ({ event, data }) => {
          let payload: unknown

          try {
            payload = JSON.parse(data)
          } catch {
            return
          }

          if (event === "progress") {
            setProgress((state) => nextPull(state, payload as PullProgress))
          } else if (event === "done") {
            isDone = true
          } else if (event === "error") {
            failure =
              (payload as { detail?: string }).detail ?? "The pull failed."
          }
        },
        { method: "POST", body: { image } }
      )
    } catch (error) {
      failure =
        error instanceof ApiError
          ? messageOf(error)
          : "The connection to Kaze was lost. The pull may still finish on the server."
    }

    if (controller.signal.aborted) {
      return
    }

    setIsPulling(false)

    if (isDone) {
      toast.success(`${image} pulled`)
      setName("")
      setProgress(NO_PULL)
    } else {
      setProblem(
        failure ||
          "The answer broke off. The pull may still finish on the server."
      )
    }

    void queryClient.invalidateQueries({
      queryKey: ["servers", serverId, "images"],
    })
  }

  const status = pullText(progress)

  return (
    <form onSubmit={pull} className="flex max-w-2xl flex-col gap-2">
      <Field data-invalid={problem !== "" || undefined}>
        <FieldLabel htmlFor="pull-image">Pull an image</FieldLabel>
        <div className="flex items-end gap-2">
          <Input
            id="pull-image"
            value={name}
            onChange={(event) => setName(event.target.value)}
            aria-invalid={problem !== "" || undefined}
            disabled={isPulling}
            placeholder="nginx:1.27"
            spellCheck={false}
            autoComplete="off"
            className="font-mono"
          />
          <Button
            type="submit"
            variant="outline"
            disabled={isPulling || name.trim() === ""}
          >
            {isPulling ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <DownloadIcon data-icon="inline-start" />
            )}
            Pull
          </Button>
        </div>
        {problem !== "" ? (
          <FieldError>
            {problem}
            {isRegistryRefusal(problem) ? (
              <>
                {" "}
                <Link to="/registries" className="underline underline-offset-4">
                  Registry logins
                </Link>
              </>
            ) : null}
          </FieldError>
        ) : isPulling ? (
          <FieldDescription role="status">
            Pulling{status ? `: ${status}` : ""}
          </FieldDescription>
        ) : (
          <FieldDescription>
            A name and a tag, such as nginx:1.27 or ghcr.io/org/app:v2. The
            group&apos;s{" "}
            <Link to="/registries" className="underline underline-offset-4">
              registry login
            </Link>{" "}
            is used when it has one.
          </FieldDescription>
        )}
      </Field>
    </form>
  )
}

/**
 * Removes one image. An image a container uses is not removed: the dialog
 * names the containers instead. An image with several names loses each of
 * them, and goes with the last.
 */
function RemoveImage({
  serverId,
  row,
  name,
  usedBy,
}: {
  serverId: string
  row: ImageRow
  name: string
  usedBy: string[] | undefined
}) {
  const queryClient = useQueryClient()
  // Docker refuses to delete an image with several names by its ID, so
  // those names are taken off one by one, and the image goes with the last.
  const names = row.image.tags.filter((tag) => tag !== "<none>:<none>")
  const tags = names.length > 1 ? names : []

  const remove = useMutation({
    mutationFn: async () => {
      if (tags.length === 0) {
        return unwrap(
          api.DELETE("/servers/{id}/docker/images/{iid}", {
            params: { path: { id: serverId, iid: row.image.id } },
          })
        )
      }

      for (const tag of tags) {
        await unwrap(
          api.DELETE("/servers/{id}/docker/images/{iid}", {
            params: {
              path: { id: serverId, iid: row.image.id },
              query: { tag },
            },
          })
        )
      }
    },
    onSuccess: () => {
      toast.success(`${name} removed`)
    },
    onError: (error) => {
      toast.error(`${name} was not removed`, {
        description: messageOf(error),
      })
    },
    onSettled: () =>
      queryClient.invalidateQueries({
        queryKey: ["servers", serverId, "images"],
      }),
  })

  const isUsed = !isUnused(row)

  return (
    <AlertDialog>
      <AlertDialogTrigger
        render={
          <Button
            variant="ghost"
            size="icon"
            aria-label={`Remove ${name}`}
            disabled={remove.isPending}
          />
        }
      >
        {remove.isPending ? <Spinner /> : <Trash2Icon />}
      </AlertDialogTrigger>
      {isUsed ? (
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{name} is in use</AlertDialogTitle>
            <AlertDialogDescription
              render={<div />}
              className="flex flex-col gap-2"
            >
              <p>
                An image cannot be removed while a container is made from it,
                running or stopped. Remove{" "}
                {usedBy && usedBy.length === 1
                  ? "this container"
                  : "these containers"}{" "}
                first:
              </p>
              {usedBy ? (
                <ContainerLinks serverId={serverId} names={usedBy} />
              ) : (
                <p>
                  {row.image.containers === 1
                    ? "1 container"
                    : `${row.image.containers} containers`}
                  , which your account may not see.
                </p>
              )}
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
              The image is deleted from the server
              {tags.length > 1 ? `, with all ${tags.length} of its names` : ""}.
              It frees up to {formatBytes(row.image.size)}. It can be pulled
              again later.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Keep it</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => remove.mutate()}
            >
              Remove image
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      )}
    </AlertDialog>
  )
}

/** Removes every image no container uses, after showing which ones. */
function RemoveUnused({
  serverId,
  unused,
}: {
  serverId: string
  unused: ImageRow[]
}) {
  const queryClient = useQueryClient()

  const prune = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/servers/{id}/docker/images/prune", {
          params: { path: { id: serverId } },
          body: { all: true },
        })
      ),
    onSuccess: (report) => {
      toast.success(
        report.images === 1
          ? `1 image removed`
          : `${report.images} images removed`,
        { description: `${formatBytes(report.space_reclaimed)} freed` }
      )
    },
    onError: (error) => {
      toast.error("The unused images were not removed", {
        description: messageOf(error),
      })
    },
    onSettled: () =>
      queryClient.invalidateQueries({
        queryKey: ["servers", serverId, "images"],
      }),
  })

  return (
    <AlertDialog>
      <AlertDialogTrigger
        render={
          <Button
            variant="destructive"
            disabled={unused.length === 0 || prune.isPending}
          />
        }
      >
        {prune.isPending ? (
          <Spinner data-icon="inline-start" />
        ) : (
          <Trash2Icon data-icon="inline-start" />
        )}
        Remove unused
      </AlertDialogTrigger>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>
            Remove {unused.length === 1 ? "1 image" : `${unused.length} images`}
            ?
          </AlertDialogTitle>
          <AlertDialogDescription
            render={<div />}
            className="flex flex-col gap-2"
          >
            <p>
              {unused.length === 1
                ? "No container uses this image, so it is deleted, even with a name."
                : "No container uses these images, so they are deleted, named ones too."}{" "}
              This frees up to {formatBytes(totalSize(unused))}: images that
              share layers free less.
            </p>
            <ul className="flex max-h-60 flex-col gap-0.5 overflow-y-auto">
              {unused.map((row) => (
                <li
                  key={row.image.id}
                  className="flex justify-between gap-4 font-mono text-xs"
                >
                  <span className="min-w-0 break-all">
                    {imageNames(row.image).join(", ") || shortId(row.image.id)}
                  </span>
                  <span className="whitespace-nowrap">
                    {formatBytes(row.image.size)}
                  </span>
                </li>
              ))}
            </ul>
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>Keep them</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            onClick={() => prune.mutate()}
          >
            Remove unused images
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

/** Whether a pull failed because the registry refused it, as Kaze words it. */
function isRegistryRefusal(problem: string): boolean {
  return / refused the (pull|registry login)/.test(problem)
}
