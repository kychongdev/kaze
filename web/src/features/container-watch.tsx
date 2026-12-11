import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { toast } from "sonner"

import { api, can, messageOf, unwrap, type Me } from "@/api/client"
import { alertExclusionsQuery, alertRulesQuery } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldLabel,
} from "@/components/ui/field"
import { Spinner } from "@/components/ui/spinner"
import { watchStateOf, watchText, type WatchTarget } from "@/lib/alerts"

/**
 * Whether container alert rules watch a container, or the containers of a
 * Compose project, with a switch to leave it alone. Every container is
 * watched until someone switches it off here. Shown only to those who may
 * see alerts for the server's group.
 */
export function ContainerWatch({
  me,
  target,
}: {
  me: Me
  target: WatchTarget
}) {
  const queryClient = useQueryClient()
  const canView = can(me, "alert.view", target.groupId)
  const canManage = can(me, "alert.manage", target.groupId)

  const rules = useQuery({ ...alertRulesQuery, enabled: canView })
  const exclusions = useQuery({
    ...alertExclusionsQuery(target.serverId),
    enabled: canView,
  })

  const what = target.name === undefined ? "project" : "container"

  const change = useMutation({
    mutationFn: (isWatched: boolean) =>
      unwrap(
        api.PUT("/servers/{id}/alert-exclusions", {
          params: { path: { id: target.serverId } },
          body:
            target.name === undefined
              ? { project: target.project, is_watched: isWatched }
              : { container_name: target.name, is_watched: isWatched },
        })
      ),
    onSuccess: (saved, isWatched) => {
      queryClient.setQueryData(
        alertExclusionsQuery(target.serverId).queryKey,
        saved
      )
      toast.success(
        isWatched
          ? `Alerts watch this ${what} again`
          : `Alerts leave this ${what} alone`
      )
    },
    onError: (error) => toast.error(messageOf(error)),
  })

  if (!canView) {
    return null
  }

  const id = `watch-${what}`

  if (rules.isError || exclusions.isError) {
    return (
      <p className="flex flex-wrap items-center gap-2 text-sm text-muted-foreground">
        Whether alerts watch this {what} could not be loaded.
        <Button
          variant="outline"
          size="sm"
          onClick={() => {
            void rules.refetch()
            void exclusions.refetch()
          }}
        >
          Try again
        </Button>
      </p>
    )
  }

  if (!rules.data || !exclusions.data) {
    return (
      <p className="flex items-center gap-2 text-sm text-muted-foreground">
        <Spinner />
        Loading alerts
      </p>
    )
  }

  const state = watchStateOf(target, rules.data, exclusions.data)

  return (
    <Field orientation="horizontal">
      <Checkbox
        id={id}
        checked={state.isWatched}
        disabled={!canManage || state.isOffByProject || change.isPending}
        onCheckedChange={(checked) => change.mutate(checked === true)}
      />
      <FieldContent className="gap-0.5">
        <FieldLabel
          htmlFor={id}
          className="font-normal tracking-normal normal-case"
        >
          Watch for container alerts
        </FieldLabel>
        <FieldDescription>
          {watchText(state, what)}{" "}
          {canManage
            ? null
            : "Only someone who may manage alerts for this server can change it. "}
          {state.isWatched ? (
            <Link
              to="/alerts"
              search={{ tab: "rules" }}
              className="underline underline-offset-4"
            >
              See the rules
            </Link>
          ) : null}
        </FieldDescription>
      </FieldContent>
    </Field>
  )
}
