import { useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { CircleArrowUpIcon } from "lucide-react"

import {
  ApiError,
  can,
  messageOf,
  type Me,
  type Schemas,
  type Server,
} from "@/api/client"
import { serversQuery } from "@/api/queries"
import { AgentProgress } from "@/components/status"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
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
import { useMountEffect } from "@/lib/use-mount-effect"

type Progress = Schemas["AgentUpgradeProgress"]
type Totals = Schemas["AgentUpgradeTotals"]

const PERMISSION = "server.upgrade_agent"

/** The agents Kaze would upgrade: those of another version than Kaze. */
export function outdatedAgents(me: Me, servers: Server[]): Server[] {
  return servers.filter(
    (server) =>
      // The development server has no agent.
      server.agent_version !== "" &&
      server.agent_version !== me.kaze_version &&
      can(me, PERMISSION, server.group_id)
  )
}

type RunState =
  | { status: "ready" }
  | { status: "running" }
  | { status: "done"; totals: Totals }
  | { status: "failed"; message: string }
  | { status: "lost" }

/**
 * Upgrades every agent that runs another version than Kaze, a few at a
 * time, and shows how each went. The button shows only when there is one
 * to upgrade; an open dialog stays until it is closed, after the last
 * agent is upgraded too.
 */
export function UpgradeAllAgents({
  me,
  servers,
}: {
  me: Me
  servers: Server[]
}) {
  // The agents that were outdated when the dialog opened, or null when it
  // is closed. The list does not change under the user while it runs.
  const [opened, setOpened] = useState<Server[] | null>(null)
  const outdated = outdatedAgents(me, servers)

  if (outdated.length === 0 && opened === null) {
    return null
  }

  return (
    <Dialog
      open={opened !== null}
      onOpenChange={(open) => !open && setOpened(null)}
    >
      {outdated.length > 0 ? (
        <Button variant="outline" onClick={() => setOpened(outdated)}>
          <CircleArrowUpIcon data-icon="inline-start" />
          {`Upgrade agents (${outdated.length})`}
        </Button>
      ) : null}
      {opened !== null ? (
        <UpgradeDialog
          kazeVersion={me.kaze_version}
          outdated={opened}
          onClose={() => setOpened(null)}
        />
      ) : null}
    </Dialog>
  )
}

function UpgradeDialog({
  kazeVersion,
  outdated,
  onClose,
}: {
  kazeVersion: string
  outdated: Server[]
  onClose: () => void
}) {
  const queryClient = useQueryClient()
  const [state, setState] = useState<RunState>({ status: "ready" })
  // The newest word about each server, by its ID, in the order first told.
  const [told, setTold] = useState<Map<string, Progress>>(new Map())
  const abort = useRef<AbortController | null>(null)

  // Closing stops the reading. The upgrades go on at Kaze.
  useMountEffect(() => () => abort.current?.abort())

  const offline = outdated.filter((server) => server.status !== "online")

  async function start() {
    const controller = new AbortController()
    abort.current = controller
    setState({ status: "running" })
    setTold(new Map())

    let ended: RunState = { status: "lost" }

    try {
      await readEventStream(
        "/agents/upgrade",
        controller.signal,
        ({ event, data }) => {
          let payload: unknown

          try {
            payload = JSON.parse(data)
          } catch {
            return
          }

          if (event === "server") {
            const progress = payload as Progress
            setTold((current) =>
              new Map(current).set(progress.server_id, progress)
            )
          } else if (event === "done") {
            ended = { status: "done", totals: payload as Totals }
          } else if (event === "error") {
            const detail = (payload as { detail?: string }).detail
            ended = { status: "failed", message: detail ?? "It failed." }
          }
        },
        { method: "POST" }
      )
    } catch (error) {
      ended =
        error instanceof ApiError
          ? { status: "failed", message: messageOf(error) }
          : { status: "lost" }
    }

    if (controller.signal.aborted) {
      return
    }

    setState(ended)
    await queryClient.invalidateQueries({ queryKey: serversQuery.queryKey })
  }

  const rows = [...told.values()]

  return (
    <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-xl">
      <DialogHeader className="pr-10">
        <DialogTitle>Upgrade agents to {kazeVersion}</DialogTitle>
        <DialogDescription>
          {outdated.length === 1
            ? "1 agent runs another version than Kaze."
            : `${outdated.length} agents run another version than Kaze.`}{" "}
          Each one downloads Kaze&apos;s version, checks it, replaces itself and
          restarts, three at a time. Its server is offline for a few seconds:
          open terminals and log views end, containers keep running.
        </DialogDescription>
      </DialogHeader>

      {state.status === "ready" ? (
        offline.length > 0 ? (
          <p className="text-sm text-muted-foreground">
            {offline.length === 1
              ? `${offline[0].name} is not connected, so it cannot be upgraded from here. Repair it over SSH on its page.`
              : `${offline.length} of them are not connected, so they cannot be upgraded from here. Repair them over SSH on their pages.`}
          </p>
        ) : null
      ) : (
        <>
          {rows.length > 0 ? (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Server</TableHead>
                  <TableHead>State</TableHead>
                  <TableHead className="hidden sm:table-cell">From</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((progress) => (
                  <TableRow key={progress.server_id}>
                    <TableCell className="font-medium">
                      {progress.server_name}
                    </TableCell>
                    <TableCell className="whitespace-normal">
                      <AgentProgress status={progress.status} />
                      {progress.detail ? (
                        <p className="mt-1 text-xs wrap-anywhere text-muted-foreground">
                          {progress.detail}
                        </p>
                      ) : null}
                    </TableCell>
                    <TableCell className="hidden text-muted-foreground sm:table-cell">
                      {progress.from_version}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          ) : null}

          {state.status === "running" ? (
            <p
              className="flex items-center gap-2 text-sm text-muted-foreground"
              role="status"
            >
              <Spinner /> Upgrading. Closing this does not stop it.
            </p>
          ) : state.status === "done" ? (
            <p className="text-sm" role="status">
              {totalsText(state.totals)}
            </p>
          ) : state.status === "failed" ? (
            <Alert variant="destructive">
              <AlertTitle>The upgrade did not start</AlertTitle>
              <AlertDescription>{state.message}</AlertDescription>
            </Alert>
          ) : (
            <Alert>
              <AlertTitle>The connection to Kaze was lost</AlertTitle>
              <AlertDescription>
                The upgrades go on. The servers list shows each agent&apos;s
                version as it comes back.
              </AlertDescription>
            </Alert>
          )}
        </>
      )}

      <DialogFooter>
        {state.status === "ready" ? (
          <>
            <Button type="button" variant="outline" onClick={onClose}>
              Not now
            </Button>
            <Button type="button" onClick={() => void start()}>
              Upgrade agents
            </Button>
          </>
        ) : (
          <Button
            type="button"
            variant={state.status === "running" ? "outline" : "default"}
            onClick={onClose}
          >
            {state.status === "running" ? "Close" : "Done"}
          </Button>
        )}
      </DialogFooter>
    </DialogContent>
  )
}

/** How an "Upgrade all" ended, counted from Kaze's totals. */
export function totalsText(totals: Totals): string {
  const parts = [
    totals.upgraded > 0 ? `${totals.upgraded} upgraded` : "",
    totals.failed > 0 ? `${totals.failed} failed` : "",
    totals.unreachable > 0 ? `${totals.unreachable} not connected` : "",
  ].filter(Boolean)

  return parts.length === 0
    ? "Every agent already runs Kaze's version."
    : `${parts.join(", ")}.`
}
