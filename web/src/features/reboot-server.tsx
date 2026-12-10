import { useState } from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { RotateCcwIcon } from "lucide-react"
import { toast } from "sonner"

import { api, messageOf, unwrap, type Server } from "@/api/client"
import { serversQuery } from "@/api/queries"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import type { RebootPhase } from "@/lib/reboot"

/**
 * The button that reboots a server through its agent, and the question
 * before it does. Show it to someone who may open a terminal there, for a
 * server whose agent says it can reboot.
 */
export function RebootServer({
  server,
  onRebooting,
}: {
  server: Server
  /**
   * Runs once the reboot is under way, with the agent's connected_since
   * from when it was asked for.
   */
  onRebooting: (connectedSince: string | undefined) => void
}) {
  const queryClient = useQueryClient()
  const [isOpen, setIsOpen] = useState(false)

  const reboot = useMutation({
    // Given the connection the agent had at the click, and answers it
    // back: once the agent is on a new one, the server is back.
    mutationFn: async (connectedSince: string | undefined) => {
      await unwrap(
        api.POST("/servers/{id}/reboot", {
          params: { path: { id: server.id } },
        })
      )

      return connectedSince
    },
    onSuccess: async (connectedSince) => {
      setIsOpen(false)
      onRebooting(connectedSince)
      toast.success(`${server.name} is rebooting`)
      await queryClient.invalidateQueries({ queryKey: serversQuery.queryKey })
    },
  })

  return (
    <>
      <Button
        variant="outline"
        onClick={() => {
          reboot.reset()
          setIsOpen(true)
        }}
      >
        <RotateCcwIcon data-icon="inline-start" />
        Reboot
      </Button>

      <AlertDialog
        open={isOpen}
        onOpenChange={(open) => !reboot.isPending && setIsOpen(open)}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Reboot {server.name}?</AlertDialogTitle>
            <AlertDialogDescription>
              The server goes down and starts again, which usually takes a
              minute or two. Containers start again as their restart policies
              say: one with no restart policy stays stopped.
            </AlertDialogDescription>
            {server.open_terminals > 0 ? (
              // On its own line: these are other people's shells too.
              <p className="text-sm font-medium">
                {server.open_terminals === 1
                  ? "1 open terminal on this server will end."
                  : `${server.open_terminals} open terminals on this server will end.`}
              </p>
            ) : null}
          </AlertDialogHeader>
          {reboot.isError ? (
            <Alert variant="destructive">
              <AlertTitle>The server was not rebooted</AlertTitle>
              <AlertDescription>{messageOf(reboot.error)}</AlertDescription>
            </Alert>
          ) : null}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={reboot.isPending}>
              Not now
            </AlertDialogCancel>
            <Button
              variant="destructive"
              disabled={reboot.isPending}
              onClick={() => reboot.mutate(server.connected_since)}
            >
              {reboot.isPending ? <Spinner data-icon="inline-start" /> : null}
              Reboot
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}

/** How a reboot asked for on this page is going. */
export function RebootProgress({
  name,
  phase,
  onDismiss,
}: {
  name: string
  phase: RebootPhase
  onDismiss: () => void
}) {
  if (phase === "rebooting") {
    return (
      <Alert className="mb-6">
        <AlertTitle className="flex items-center gap-2">
          <Spinner />
          {`Rebooting ${name}…`}
        </AlertTitle>
        <AlertDescription role="status">
          Its agent connects again once the server is up. This page updates by
          itself.
        </AlertDescription>
      </Alert>
    )
  }

  return (
    <Alert
      className="mb-6"
      variant={phase === "late" ? "destructive" : "default"}
    >
      <AlertTitle>
        {phase === "back" ? `${name} is back` : `${name} has not come back`}
      </AlertTitle>
      <AlertDescription>
        <p role="status">
          {phase === "back"
            ? "It rebooted, and its agent is connected again."
            : "It is 5 minutes since the reboot and its agent has not connected again. The server may still be starting, or it may need a look in your hosting provider's console."}
        </p>
        <Button
          variant="outline"
          size="sm"
          className="mt-2"
          onClick={onDismiss}
        >
          Dismiss
        </Button>
      </AlertDescription>
    </Alert>
  )
}
