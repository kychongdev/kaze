import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"

import {
  api,
  messageOf,
  unwrap,
  type OpenTerminal,
  type Server,
} from "@/api/client"
import { terminalsQuery } from "@/api/queries"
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

/**
 * Everyone's open terminals on a server, for superadmins: whose they are
 * and where, never what is in them. Any of them can be ended here.
 */
export function OpenTerminals({ server }: { server: Server }) {
  const terminals = useQuery({
    ...terminalsQuery(server.id, true),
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

  if (terminals.isSuccess && terminals.data.length === 0) {
    return null
  }

  return (
    <section aria-labelledby="open-terminals-heading" className="mb-8">
      <h2
        id="open-terminals-heading"
        className="font-heading text-lg font-semibold"
      >
        Open terminals
      </h2>
      <p className="mb-3 text-sm text-muted-foreground">
        Shells that are open on this server, including ones nobody is connected
        to right now. You see whose they are, not what is in them.
      </p>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Owner</TableHead>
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
            <LoadingRows columns={6} label="Loading the open terminals" />
          ) : (
            terminals.data.map((terminal) => (
              <TableRow key={terminal.id}>
                <TableCell className="font-medium">
                  {terminal.user_email || "A deleted user"}
                </TableCell>
                <TableCell>
                  {terminal.kind === "host" ? (
                    "On the server"
                  ) : (
                    <>
                      In{" "}
                      <span className="font-mono">{terminal.container_id}</span>
                    </>
                  )}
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
                  <EndTerminal server={server} terminal={terminal} />
                </TableCell>
              </TableRow>
            ))
          )}
        </TableBody>
      </Table>
    </section>
  )
}

function EndTerminal({
  server,
  terminal,
}: {
  server: Server
  terminal: OpenTerminal
}) {
  const queryClient = useQueryClient()
  const owner = terminal.user_email || "a deleted user"

  const end = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/servers/{id}/terminals/{tid}", {
          params: { path: { id: server.id, tid: terminal.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(`The terminal of ${owner} has ended`)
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
        <span className="sr-only"> the terminal of {owner}</span>
      </AlertDialogTrigger>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>End the terminal of {owner}?</AlertDialogTitle>
          <AlertDialogDescription>
            Its shell and whatever runs in it stop at once. If {owner} has it
            open, their window says it was ended. The audit log records that you
            ended it.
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
