import { useState } from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { CircleArrowUpIcon } from "lucide-react"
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

/**
 * Says that a server's agent is not the version of Kaze, and upgrades it.
 * Show it only to someone who may upgrade the agent of an online server.
 */
export function UpgradeAgent({
  server,
  kazeVersion,
}: {
  server: Server
  kazeVersion: string
}) {
  const queryClient = useQueryClient()
  const [isOpen, setIsOpen] = useState(false)

  const upgrade = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/servers/{id}/upgrade-agent", {
          params: { path: { id: server.id } },
        })
      ),
    onSuccess: async (result) => {
      setIsOpen(false)
      toast.success(
        `${server.name} is restarting with agent ${result.version}`,
        {
          description: "It is back online in a few seconds.",
        }
      )
      await queryClient.invalidateQueries({ queryKey: serversQuery.queryKey })
    },
    onError: (error) => {
      setIsOpen(false)
      toast.error(`The agent of ${server.name} was not upgraded`, {
        description: messageOf(error),
      })
    },
  })

  return (
    <>
      <Alert className="mb-6">
        <CircleArrowUpIcon />
        {/* "Not the same", not "older": Kaze cannot tell which of two
            builds is newer, and after Kaze was put back to an earlier
            build the agent is the newer one. */}
        <AlertTitle>The agent is not the same version as Kaze</AlertTitle>
        <AlertDescription>
          <p>
            {`This server runs agent ${server.agent_version || "of an unknown version"}; Kaze is ${kazeVersion}. Upgrading gives the agent Kaze's version.`}
          </p>
          {/* Under the text, not beside it: a phone has no room beside. */}
          <Button
            variant="outline"
            size="sm"
            className="mt-2"
            onClick={() => setIsOpen(true)}
          >
            Upgrade agent
          </Button>
        </AlertDescription>
      </Alert>

      <AlertDialog
        open={isOpen}
        // It stays open while the agent works, so the result is not missed.
        onOpenChange={(open) => !upgrade.isPending && setIsOpen(open)}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              Upgrade the agent of {server.name}?
            </AlertDialogTitle>
            <AlertDialogDescription>
              The agent downloads version {kazeVersion} from Kaze, checks it,
              replaces itself and restarts. The server is offline for a few
              seconds: open terminals and log views end, containers keep
              running. An agent that runs a Compose deploy says so and waits.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={upgrade.isPending}>
              Not now
            </AlertDialogCancel>
            <Button
              disabled={upgrade.isPending}
              onClick={() => upgrade.mutate()}
            >
              {upgrade.isPending ? <Spinner data-icon="inline-start" /> : null}
              {upgrade.isPending ? "Upgrading…" : "Upgrade agent"}
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}
