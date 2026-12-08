import { useMutation, useQueryClient } from "@tanstack/react-query"
import { RiPlayLine, RiRestartLine, RiStopLine } from "@remixicon/react"
import { toast } from "sonner"

import { api, messageOf, unwrap } from "@/api/client"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip"

type Action = "start" | "stop" | "restart"

const DONE: Record<Action, string> = {
  start: "started",
  stop: "stopped",
  restart: "restarted",
}

const LABEL: Record<Action, string> = {
  start: "Start",
  stop: "Stop",
  restart: "Restart",
}

const ICON = {
  start: RiPlayLine,
  stop: RiStopLine,
  restart: RiRestartLine,
}

/** Runs start, stop and restart for one container and reports the outcome. */
export function useContainerAction(serverId: string, containerName: string) {
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: (action: Action) =>
      unwrap(
        api.POST(`/servers/{id}/docker/containers/{cid}/${action}`, {
          params: { path: { id: serverId, cid: containerName } },
        })
      ),
    onSuccess: (_, action) => {
      toast.success(`${containerName} ${DONE[action]}`)
    },
    onError: (error, action) => {
      toast.error(`${containerName} was not ${DONE[action]}`, {
        description: messageOf(error),
      })
    },
    onSettled: () =>
      queryClient.invalidateQueries({
        queryKey: ["servers", serverId, "containers"],
      }),
  })
}

/**
 * The start, stop and restart buttons of one container. Only the actions
 * that make sense in its current state are shown.
 */
export function ContainerActions({
  serverId,
  name,
  state,
  variant,
}: {
  serverId: string
  name: string
  state: string
  /** "icons" for a table row, "labels" for a page header. */
  variant: "icons" | "labels"
}) {
  const run = useContainerAction(serverId, name)
  const isRunning =
    state === "running" || state === "restarting" || state === "paused"
  const actions: Action[] = isRunning ? ["restart", "stop"] : ["start"]

  return (
    <div className="flex items-center gap-1">
      {actions.map((action) => {
        const Icon = ICON[action]
        const isBusy = run.isPending && run.variables === action

        if (variant === "labels") {
          return (
            <Button
              key={action}
              variant="outline"
              size="sm"
              className="max-sm:h-11"
              disabled={run.isPending}
              onClick={() => run.mutate(action)}
            >
              {isBusy ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <Icon data-icon="inline-start" />
              )}
              {LABEL[action]}
            </Button>
          )
        }

        return (
          <Tooltip key={action}>
            <TooltipTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon-sm"
                  className="max-sm:size-11"
                  aria-label={`${LABEL[action]} ${name}`}
                  disabled={run.isPending}
                  onClick={() => run.mutate(action)}
                />
              }
            >
              {isBusy ? <Spinner /> : <Icon />}
            </TooltipTrigger>
            <TooltipContent>{LABEL[action]}</TooltipContent>
          </Tooltip>
        )
      })}
    </div>
  )
}
