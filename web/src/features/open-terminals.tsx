import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { toast } from "sonner"

import {
  api,
  messageOf,
  unwrap,
  type OpenTerminal,
  type Server,
} from "@/api/client"
import { meQuery, terminalsQuery } from "@/api/queries"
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
import { Button } from "@/components/ui/button"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { dateTime, timeAgo } from "@/lib/format"

// As the names in the other tables: a link is the heavier text.
const LINK =
  "inline-flex items-center font-medium underline-offset-4 hover:underline max-sm:min-h-11"

/**
 * The open terminals on a server: the reader's own, each with a link to the
 * page it is on, or for superadmins everyone's. Whose they are and where,
 * never what is in them. Any that is listed can be ended here.
 */
export function OpenTerminals({
  server,
  isEveryone,
}: {
  server: Server
  /** Everyone's, for superadmins. Otherwise only the reader's own. */
  isEveryone: boolean
}) {
  const { data: me } = useSuspenseQuery(meQuery)
  const terminals = useQuery({
    ...terminalsQuery(server.id, isEveryone),
    refetchInterval: 15_000,
  })

  if (terminals.isError) {
    return (
      <LoadError
        title="The open terminals could not be loaded"
        error={terminals.error}
        onRetry={() => void terminals.refetch()}
      />
    )
  }

  // The page only knows that someone has a terminal open here. Most readers
  // have none of their own, and for them nothing may flash by.
  if (terminals.isPending ? !isEveryone : terminals.data.length === 0) {
    return null
  }

  const columns = isEveryone ? 6 : 5

  return (
    <section aria-labelledby="open-terminals-heading" className="mb-8">
      <h2
        id="open-terminals-heading"
        className="font-heading text-lg font-semibold"
      >
        {isEveryone ? "Open terminals" : "Your open terminals"}
      </h2>
      <p className="mb-3 text-sm text-muted-foreground">
        {isEveryone
          ? "Shells that are open on this server, including ones nobody is connected to right now. You see whose they are, not what is in them. Yours are links to the page they are on."
          : "Your shells that are open on this server. Each one runs until you end it or it is idle too long, and links to the page it is on."}
      </p>
      <Table>
        <TableHeader>
          <TableRow>
            {isEveryone ? <TableHead>Owner</TableHead> : null}
            <TableHead>Where</TableHead>
            <TableHead className="hidden @xl/page:table-cell">Opened</TableHead>
            <TableHead className="hidden @3xl/page:table-cell">
              Last activity
            </TableHead>
            <TableHead className="hidden @xl/page:table-cell">
              Connected
            </TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {terminals.isPending ? (
            <LoadingRows columns={columns} label="Loading the open terminals" />
          ) : (
            terminals.data.map((terminal) => {
              const isOwn = !isEveryone || terminal.user_email === me.user.email

              return (
                <TableRow key={terminal.id}>
                  {isEveryone ? (
                    <TableCell className="font-medium">
                      {terminal.user_email || "A deleted user"}
                    </TableCell>
                  ) : null}
                  <TableCell>
                    <Where
                      serverId={server.id}
                      terminal={terminal}
                      isLinked={isOwn}
                    />
                  </TableCell>
                  <TableCell
                    className="hidden @xl/page:table-cell"
                    title={dateTime(terminal.started_at)}
                  >
                    {timeAgo(terminal.started_at)}
                  </TableCell>
                  <TableCell
                    className="hidden @3xl/page:table-cell"
                    title={dateTime(terminal.last_activity_at)}
                  >
                    {timeAgo(terminal.last_activity_at)}
                  </TableCell>
                  <TableCell className="hidden @xl/page:table-cell">
                    {terminal.is_attached ? "Yes" : "No"}
                  </TableCell>
                  <TableCell className="text-right">
                    <EndTerminal
                      server={server}
                      terminal={terminal}
                      isOwn={isOwn}
                    />
                  </TableCell>
                </TableRow>
              )
            })
          )}
        </TableBody>
      </Table>
    </section>
  )
}

/**
 * Where a terminal is. The reader's own is a link to the page whose tabs
 * reconnect to it; on that page nobody sees another person's terminal, so
 * theirs is only named.
 */
function Where({
  serverId,
  terminal,
  isLinked,
}: {
  serverId: string
  terminal: OpenTerminal
  isLinked: boolean
}) {
  if (terminal.kind === "host") {
    return isLinked ? (
      <Link
        to="/servers/$serverId/terminal"
        params={{ serverId }}
        className={LINK}
      >
        On the server
      </Link>
    ) : (
      "On the server"
    )
  }

  return (
    <>
      In{" "}
      {isLinked ? (
        <Link
          to="/servers/$serverId/containers/$containerId"
          params={{ serverId, containerId: terminal.container_id }}
          search={{ tab: "terminal" }}
          className={`${LINK} font-mono break-all`}
        >
          {terminal.container_id}
        </Link>
      ) : (
        <span className="font-mono break-all">{terminal.container_id}</span>
      )}
    </>
  )
}

function EndTerminal({
  server,
  terminal,
  isOwn,
}: {
  server: Server
  terminal: OpenTerminal
  isOwn: boolean
}) {
  const queryClient = useQueryClient()
  const owner = terminal.user_email || "a deleted user"
  const place =
    terminal.kind === "host" ? "on the server" : `in ${terminal.container_id}`
  const which = isOwn ? `your terminal ${place}` : `the terminal of ${owner}`

  const end = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/servers/{id}/terminals/{tid}", {
          params: { path: { id: server.id, tid: terminal.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(
        isOwn
          ? `Your terminal ${place} has ended`
          : `The terminal of ${owner} has ended`
      )
      await queryClient.invalidateQueries({
        queryKey: ["servers", server.id],
      })
    },
    onError: (error) => {
      toast.error("The terminal was not ended", {
        description: messageOf(error),
      })
    },
  })

  return (
    <AlertDialog>
      <AlertDialogTrigger
        render={<Button variant="ghost" size="sm" disabled={end.isPending} />}
      >
        End
        <span className="sr-only">
          {" "}
          {which}, opened {timeAgo(terminal.started_at)}
        </span>
      </AlertDialogTrigger>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>End {which}?</AlertDialogTitle>
          <AlertDialogDescription>
            {isOwn
              ? "Its shell and whatever runs in it stop at once. A window that has it open says it was ended."
              : `Its shell and whatever runs in it stop at once. If ${owner} has it open, their window says it was ended. The audit log records that you ended it.`}
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>Keep it open</AlertDialogCancel>
          <AlertDialogAction variant="destructive" onClick={() => end.mutate()}>
            End terminal
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
