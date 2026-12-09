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
 * How long an agent gets to come back with its new version. A restart
 * takes a few seconds; after this the banner stops saying "restarting".
 */
const RESTART_LIMIT_MS = 60_000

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
  // The version the agent was just told to run. Kaze answers before the
  // agent restarts, so for a few seconds the server still reports the old
  // version; until it reports this one the banner says "restarting" and
  // offers no second upgrade.
  const [upgradedTo, setUpgradedTo] = useState<string | null>(null)
  // Why the last attempt failed, kept in the banner: a toast is gone
  // before a long reason is read.
  const [failure, setFailure] = useState<string | null>(null)
  // Set when the agent had RESTART_LIMIT_MS and still reports another
  // version: it did not take the upgrade, and "restarting" would stay for
  // good with no way to try again.
  const [isOverdue, setIsOverdue] = useState(false)
  const isWaiting = upgradedTo !== null && server.agent_version !== upgradedTo
  const isRestarting = isWaiting && !isOverdue
  const didNotRestart = isWaiting && isOverdue

  const upgrade = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/servers/{id}/upgrade-agent", {
          params: { path: { id: server.id } },
        })
      ),
    onSuccess: async (result) => {
      setIsOpen(false)
      setFailure(null)
      setIsOverdue(false)
      setUpgradedTo(result.version)
      // Started here, by the click that asked for the upgrade. When the new
      // version shows first, the page takes this banner away and the timer
      // changes nothing. No second timer can run beside it: there is no
      // button to upgrade again until this one has fired.
      window.setTimeout(() => setIsOverdue(true), RESTART_LIMIT_MS)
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
      // This attempt's reason replaces what was said about an earlier one.
      setUpgradedTo(null)
      setFailure(messageOf(error))
      toast.error(`The agent of ${server.name} was not upgraded`)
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
          {failure !== null && !isRestarting ? (
            <p className="mt-1 text-destructive">
              {`The last attempt failed: ${failure}`}
            </p>
          ) : null}
          {didNotRestart ? (
            <p className="mt-1 text-destructive">
              {`The agent was told to restart with ${upgradedTo} and still reports another version after a minute. It may not have taken the upgrade.`}
            </p>
          ) : null}
          {/* Under the text, not beside it: a phone has no room beside. */}
          {isRestarting ? (
            <p className="mt-2 flex items-center gap-2" role="status">
              <Spinner />
              {`Restarting with agent ${upgradedTo}`}
            </p>
          ) : (
            <Button
              variant="outline"
              size="sm"
              className="mt-2"
              onClick={() => setIsOpen(true)}
            >
              {failure === null && !didNotRestart
                ? "Upgrade agent"
                : "Try again"}
            </Button>
          )}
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
            {server.open_terminals > 0 ? (
              // Said on its own line: these are other people's shells too.
              <p className="text-sm font-medium">
                {server.open_terminals === 1
                  ? "1 open terminal on this server will end."
                  : `${server.open_terminals} open terminals on this server will end.`}
              </p>
            ) : null}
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
