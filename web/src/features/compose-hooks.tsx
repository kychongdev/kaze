import { useState, type FormEvent } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { PlusIcon, TerminalSquareIcon } from "lucide-react"
import { toast } from "sonner"

import {
  api,
  messageOf,
  unwrap,
  type ComposeHook,
  type ComposeRun,
} from "@/api/client"
import {
  alertChannelsQuery,
  composeHooksQuery,
  composeRunQuery,
  composeRunsQuery,
} from "@/api/queries"
import { CopyButton } from "@/components/copy-button"
import { LoadError, LoadingRows } from "@/components/states"
import { RunResult } from "@/components/status"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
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
  FieldLegend,
  FieldSet,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { dateTime, timeAgo } from "@/lib/format"

type Project = { serverId: string; name: string }

type HookTask =
  | { kind: "add" }
  | { kind: "edit"; hook: ComposeHook }
  | { kind: "rotate"; hook: ComposeHook }
  | { kind: "remove"; hook: ComposeHook }
  | { kind: "url"; hookName: string; url: string; isNew: boolean }

/**
 * The deploy hooks of a project: secret URLs that CI calls after it pushed
 * an image. A call pulls the images the Compose file names and deploys the
 * current version.
 */
export function DeployHooks({
  serverId,
  name,
  canManage,
  canSeeChannels,
}: Project & {
  /** Adding, changing and removing hooks takes compose.deploy. */
  canManage: boolean
  /** Choosing channels needs the list of them, which takes alert.view. */
  canSeeChannels: boolean
}) {
  const hooks = useQuery(composeHooksQuery(serverId, name))
  const [task, setTask] = useState<HookTask | null>(null)
  const columns = canManage ? 4 : 3
  const close = () => setTask(null)

  return (
    <section aria-labelledby="project-hooks-heading">
      <div className="mb-3 flex flex-wrap items-end justify-between gap-3">
        <div>
          <h2
            id="project-hooks-heading"
            className="font-heading text-lg font-semibold"
          >
            Deploy hooks
          </h2>
          <p className="max-w-3xl text-sm text-muted-foreground">
            A hook is a secret URL. A POST to it pulls the images the Compose
            file names and deploys the current version, so CI can call it after
            it pushed a new image.
          </p>
        </div>
        {canManage ? (
          <Button variant="outline" onClick={() => setTask({ kind: "add" })}>
            <PlusIcon data-icon="inline-start" />
            Add hook
          </Button>
        ) : null}
      </div>

      {hooks.isError ? (
        <LoadError
          title="The hooks could not be loaded"
          error={hooks.error}
          onRetry={() => void hooks.refetch()}
        />
      ) : hooks.isSuccess && hooks.data.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No hooks</EmptyTitle>
            <EmptyDescription>
              {canManage
                ? "Add a hook to let CI deploy this project."
                : "Someone allowed to deploy this project can add one."}
            </EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Tells on failure
              </TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Added
              </TableHead>
              {canManage ? (
                <TableHead>
                  <span className="sr-only">Actions</span>
                </TableHead>
              ) : null}
            </TableRow>
          </TableHeader>
          <TableBody>
            {hooks.isPending ? (
              <LoadingRows columns={columns} label="Loading hooks" />
            ) : (
              hooks.data.map((hook) => (
                <TableRow key={hook.id}>
                  <TableCell className="font-medium">
                    {hook.name}
                    {hook.enabled ? null : (
                      <span className="block text-xs font-normal text-muted-foreground">
                        Off: calls are refused
                      </span>
                    )}
                  </TableCell>
                  <TableCell className="hidden text-muted-foreground @xl/page:table-cell">
                    {hook.channels.length === 0
                      ? "Nobody"
                      : hook.channels.map((channel) => channel.name).join(", ")}
                  </TableCell>
                  <TableCell
                    className="hidden text-muted-foreground @3xl/page:table-cell"
                    title={dateTime(hook.created_at)}
                  >
                    {timeAgo(hook.created_at)}
                  </TableCell>
                  {canManage ? (
                    <TableCell className="w-px py-1">
                      <div className="flex flex-col items-end gap-1 @xl/page:flex-row @xl/page:items-center">
                        <Button
                          variant="ghost"
                          size="sm"
                          onClick={() => setTask({ kind: "edit", hook })}
                        >
                          Edit<span className="sr-only"> {hook.name}</span>
                        </Button>
                        <Button
                          variant="ghost"
                          size="sm"
                          onClick={() => setTask({ kind: "rotate", hook })}
                        >
                          New URL
                          <span className="sr-only"> for {hook.name}</span>
                        </Button>
                        <Button
                          variant="ghost"
                          size="sm"
                          onClick={() => setTask({ kind: "remove", hook })}
                        >
                          Remove<span className="sr-only"> {hook.name}</span>
                        </Button>
                      </div>
                    </TableCell>
                  ) : null}
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      )}

      <Dialog
        open={
          task?.kind === "add" || task?.kind === "edit" || task?.kind === "url"
        }
        onOpenChange={(isOpen) => !isOpen && close()}
      >
        {task?.kind === "add" || task?.kind === "edit" ? (
          <HookForm
            serverId={serverId}
            name={name}
            hook={task.kind === "edit" ? task.hook : undefined}
            canSeeChannels={canSeeChannels}
            onCreated={(hookName, url) =>
              setTask({ kind: "url", hookName, url, isNew: true })
            }
            onDone={close}
          />
        ) : null}
        {task?.kind === "url" ? (
          <HookURL
            hookName={task.hookName}
            url={task.url}
            isNew={task.isNew}
            onDone={close}
          />
        ) : null}
      </Dialog>

      <AlertDialog
        open={task?.kind === "rotate" || task?.kind === "remove"}
        onOpenChange={(isOpen) => !isOpen && close()}
      >
        {task?.kind === "rotate" ? (
          <RotateHook
            serverId={serverId}
            name={name}
            hook={task.hook}
            onRotated={(url) =>
              setTask({
                kind: "url",
                hookName: task.hook.name,
                url,
                isNew: false,
              })
            }
            onDone={close}
          />
        ) : null}
        {task?.kind === "remove" ? (
          <RemoveHook
            serverId={serverId}
            name={name}
            hook={task.hook}
            onDone={close}
          />
        ) : null}
      </AlertDialog>
    </section>
  )
}

/** Adds a hook, or changes one when `hook` is given. */
function HookForm({
  serverId,
  name,
  hook,
  canSeeChannels,
  onCreated,
  onDone,
}: Project & {
  hook?: ComposeHook
  canSeeChannels: boolean
  onCreated: (hookName: string, url: string) => void
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const channels = useQuery({
    ...alertChannelsQuery,
    enabled: canSeeChannels,
  })
  const [hookName, setHookName] = useState(hook?.name ?? "")
  const [isEnabled, setIsEnabled] = useState(hook?.enabled ?? true)
  const [channelIds, setChannelIds] = useState<string[]>(
    hook?.channels.map((channel) => channel.id) ?? []
  )

  const save = useMutation({
    mutationFn: async () => {
      const path = { id: serverId, name }
      // Without the list of channels nothing was chosen, so the hook keeps
      // the ones it has.
      const chosen = canSeeChannels ? { channel_ids: channelIds } : {}

      if (hook) {
        await unwrap(
          api.PATCH("/servers/{id}/compose/{name}/hooks/{hookId}", {
            params: { path: { ...path, hookId: hook.id } },
            body: { name: hookName.trim(), enabled: isEnabled, ...chosen },
          })
        )

        return undefined
      }

      return unwrap(
        api.POST("/servers/{id}/compose/{name}/hooks", {
          params: { path },
          body: { name: hookName.trim(), enabled: isEnabled, ...chosen },
        })
      )
    },
    onSuccess: async (created) => {
      await queryClient.invalidateQueries({
        queryKey: composeHooksQuery(serverId, name).queryKey,
      })

      if (created) {
        onCreated(created.hook.name, created.url)
      } else {
        toast.success(`${hookName.trim()} saved`)
        onDone()
      }
    },
  })

  function submit(event: FormEvent) {
    event.preventDefault()

    if (hookName.trim()) {
      save.mutate()
    }
  }

  function toggleChannel(id: string, isChosen: boolean) {
    setChannelIds((current) =>
      isChosen ? [...current, id] : current.filter((other) => other !== id)
    )
  }

  return (
    <DialogContent>
      <DialogHeader className="pr-10">
        <DialogTitle>{hook ? `Edit ${hook.name}` : "Add a hook"}</DialogTitle>
        <DialogDescription>
          {hook
            ? "The hook's URL stays the same. Use New URL to replace it."
            : "Kaze shows the hook's URL once, after you add it."}
        </DialogDescription>
      </DialogHeader>

      <form id="hook-form" onSubmit={submit} noValidate>
        <FieldGroup className="gap-6">
          {save.isError ? (
            <Alert variant="destructive">
              <AlertTitle>The hook was not saved</AlertTitle>
              <AlertDescription>{messageOf(save.error)}</AlertDescription>
            </Alert>
          ) : null}

          <Field>
            <FieldLabel htmlFor="hook-name">Name</FieldLabel>
            <Input
              id="hook-name"
              autoFocus
              autoComplete="off"
              maxLength={64}
              placeholder="GitHub Actions"
              value={hookName}
              onChange={(event) => setHookName(event.target.value)}
            />
            <FieldDescription>
              Who calls it. The audit log and the runs show this name.
            </FieldDescription>
          </Field>

          <FieldSet>
            <FieldLegend variant="label">Tell when a deploy fails</FieldLegend>
            {!canSeeChannels ? (
              <FieldDescription>
                {hook
                  ? "You may not see alert channels, so the hook keeps the ones it has."
                  : "You may not see alert channels. Someone who may can choose them later."}
              </FieldDescription>
            ) : channels.isPending ? (
              <Skeleton className="h-5 w-48" />
            ) : channels.isError ? (
              <FieldDescription>
                The alert channels could not be loaded:{" "}
                {messageOf(channels.error)}
              </FieldDescription>
            ) : channels.data.channels.length === 0 ? (
              <FieldDescription>
                There are no alert channels yet. Add one on the Alerts page to
                be told when a deploy fails.
              </FieldDescription>
            ) : (
              <FieldGroup data-slot="checkbox-group" className="gap-3">
                {channels.data.channels.map((channel) => (
                  <Field key={channel.id} orientation="horizontal">
                    <Checkbox
                      id={`hook-channel-${channel.id}`}
                      checked={channelIds.includes(channel.id)}
                      onCheckedChange={(checked) =>
                        toggleChannel(channel.id, checked === true)
                      }
                    />
                    <FieldLabel
                      htmlFor={`hook-channel-${channel.id}`}
                      className="font-normal tracking-normal normal-case"
                    >
                      {channel.name}
                    </FieldLabel>
                  </Field>
                ))}
              </FieldGroup>
            )}
          </FieldSet>

          <Field orientation="horizontal">
            <Checkbox
              id="hook-enabled"
              checked={isEnabled}
              onCheckedChange={(checked) => setIsEnabled(checked === true)}
            />
            <FieldContent className="gap-0.5">
              <FieldLabel
                htmlFor="hook-enabled"
                className="font-normal tracking-normal normal-case"
              >
                On
              </FieldLabel>
              <FieldDescription>
                A hook that is off is kept, and refuses every call.
              </FieldDescription>
            </FieldContent>
          </Field>
        </FieldGroup>
      </form>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onDone}>
          Cancel
        </Button>
        <Button
          type="submit"
          form="hook-form"
          disabled={save.isPending || !hookName.trim()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {hook ? "Save hook" : "Add hook"}
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

/** Shows a hook's URL, the one time Kaze has it. */
function HookURL({
  hookName,
  url,
  isNew,
  onDone,
}: {
  hookName: string
  url: string
  isNew: boolean
  onDone: () => void
}) {
  const command = `curl -fsS -X POST ${url}`

  return (
    <DialogContent className="sm:max-w-xl">
      <DialogHeader className="pr-10">
        <DialogTitle>
          {isNew ? `${hookName} is added` : `${hookName} has a new URL`}
        </DialogTitle>
        <DialogDescription>
          Anyone with this URL can deploy the project. Keep it in your CI's
          secrets, not in the repository. It is not shown again after you close
          this.
          {isNew ? "" : " The old URL no longer works."}
        </DialogDescription>
      </DialogHeader>

      <div className="flex flex-col gap-2">
        <div className="flex items-center justify-between gap-3">
          <span className="text-sm font-medium">Hook URL</span>
          <CopyButton text={url} label="Copy the hook URL" />
        </div>
        <code className="block bg-muted px-3 py-2 font-mono text-xs wrap-anywhere">
          {url}
        </code>
      </div>

      <div className="flex flex-col gap-2">
        <div className="flex items-center justify-between gap-3">
          <span className="text-sm font-medium">Call it from CI</span>
          <CopyButton text={command} label="Copy the command" />
        </div>
        <code className="block bg-muted px-3 py-2 font-mono text-xs wrap-anywhere">
          {command}
        </code>
        <p className="text-sm text-muted-foreground">
          Kaze answers at once and deploys in the background. The run shows
          below, under Runs.
        </p>
      </div>

      <DialogFooter>
        <Button type="button" onClick={onDone}>
          Done
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

function RotateHook({
  serverId,
  name,
  hook,
  onRotated,
  onDone,
}: Project & {
  hook: ComposeHook
  onRotated: (url: string) => void
  onDone: () => void
}) {
  const rotate = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/servers/{id}/compose/{name}/hooks/{hookId}/rotate", {
          params: { path: { id: serverId, name, hookId: hook.id } },
        })
      ),
    onSuccess: (rotated) => onRotated(rotated.url),
    onError: (error) => {
      toast.error(`${hook.name} has no new URL`, {
        description: messageOf(error),
      })
      onDone()
    },
  })

  return (
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>Give {hook.name} a new URL?</AlertDialogTitle>
        <AlertDialogDescription>
          The old URL stops working at once. CI that still calls it gets "not
          found" until you put the new URL in its secrets.
        </AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel>Keep the old URL</AlertDialogCancel>
        <AlertDialogAction
          disabled={rotate.isPending}
          onClick={() => rotate.mutate()}
        >
          New URL
        </AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  )
}

function RemoveHook({
  serverId,
  name,
  hook,
  onDone,
}: Project & { hook: ComposeHook; onDone: () => void }) {
  const queryClient = useQueryClient()

  const remove = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/servers/{id}/compose/{name}/hooks/{hookId}", {
          params: { path: { id: serverId, name, hookId: hook.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(`${hook.name} removed`)
      await queryClient.invalidateQueries({
        queryKey: composeHooksQuery(serverId, name).queryKey,
      })
      onDone()
    },
    onError: (error) => {
      toast.error(`${hook.name} was not removed`, {
        description: messageOf(error),
      })
      onDone()
    },
  })

  return (
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>Remove {hook.name}?</AlertDialogTitle>
        <AlertDialogDescription>
          Its URL stops working at once. Its runs stay in the list below, with
          its name.
        </AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel>Keep it</AlertDialogCancel>
        <AlertDialogAction
          variant="destructive"
          disabled={remove.isPending}
          onClick={() => remove.mutate()}
        >
          Remove hook
        </AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  )
}

const ACTION_LABELS: Record<ComposeRun["action"], string> = {
  deploy: "Deploy",
  rollback: "Roll back",
  pull: "Pull",
  restart: "Restart",
  down: "Down",
  hook_deploy: "Hook deploy",
}

/** Who started a run. */
function startedBy(run: ComposeRun): string {
  if (run.hook_name) {
    return `Hook: ${run.hook_name}`
  }

  return run.user_email ?? "A removed user"
}

/** How long a run took, such as "48 s" or "2 min 5 s". */
function duration(run: ComposeRun): string {
  if (!run.started_at || !run.ended_at) {
    return ""
  }

  const seconds = Math.max(
    0,
    Math.round(
      (new Date(run.ended_at).getTime() - new Date(run.started_at).getTime()) /
        1000
    )
  )

  if (seconds < 60) {
    return `${seconds} s`
  }

  const rest = seconds % 60

  return rest === 0
    ? `${Math.floor(seconds / 60)} min`
    : `${Math.floor(seconds / 60)} min ${rest} s`
}

/** What was done to a project, by people and by hooks, with its output. */
export function ProjectRuns({ serverId, name }: Project) {
  const runs = useQuery(composeRunsQuery(serverId, name))

  return (
    <section aria-labelledby="project-runs-heading">
      <div className="mb-3">
        <h2
          id="project-runs-heading"
          className="font-heading text-lg font-semibold"
        >
          Runs
        </h2>
        <p className="text-sm text-muted-foreground">
          The newest 50 deploys, pulls, restarts and downs, from the dashboard
          and from hooks. Their output is kept for 90 days.
        </p>
      </div>

      {runs.isError ? (
        <LoadError
          title="The runs could not be loaded"
          error={runs.error}
          onRetry={() => void runs.refetch()}
        />
      ) : runs.isSuccess && runs.data.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No runs yet</EmptyTitle>
            <EmptyDescription>
              The next deploy, pull, restart or down shows here.
            </EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>What</TableHead>
              <TableHead>Result</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Asked
              </TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Took
              </TableHead>
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {runs.isPending ? (
              <LoadingRows columns={5} label="Loading runs" />
            ) : (
              runs.data.map((run) => (
                <TableRow key={run.id}>
                  <TableCell className="max-w-64 font-medium">
                    {ACTION_LABELS[run.action]}
                    {run.version !== undefined ? (
                      <span className="text-muted-foreground">
                        {" "}
                        of version {run.version}
                      </span>
                    ) : null}
                    <span className="block truncate text-xs font-normal text-muted-foreground">
                      {startedBy(run)}
                    </span>
                  </TableCell>
                  <TableCell>
                    <RunResult run={run} />
                  </TableCell>
                  <TableCell
                    className="hidden text-muted-foreground @xl/page:table-cell"
                    title={dateTime(run.requested_at)}
                  >
                    {timeAgo(run.requested_at)}
                  </TableCell>
                  <TableCell className="hidden text-muted-foreground @3xl/page:table-cell">
                    {duration(run)}
                  </TableCell>
                  <TableCell className="w-px py-1">
                    <RunOutput serverId={serverId} name={name} run={run} />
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

function RunOutput({
  serverId,
  name,
  run,
}: Project & {
  run: ComposeRun
}) {
  const [isOpen, setIsOpen] = useState(false)
  const detail = useQuery({
    ...composeRunQuery(serverId, name, run.id),
    enabled: isOpen,
  })
  const shown = detail.data?.run ?? run

  return (
    <Dialog open={isOpen} onOpenChange={setIsOpen}>
      <Button
        variant="ghost"
        size="sm"
        disabled={!run.started_at}
        onClick={() => setIsOpen(true)}
      >
        <TerminalSquareIcon data-icon="inline-start" />
        Output
      </Button>
      <DialogContent className="sm:max-w-3xl">
        <DialogHeader className="pr-10">
          <DialogTitle>
            {ACTION_LABELS[shown.action]} of {name}
          </DialogTitle>
          <DialogDescription>
            {startedBy(shown)}, {dateTime(shown.requested_at)}.
          </DialogDescription>
        </DialogHeader>
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
          <RunResult run={shown} />
          {shown.error ? (
            <span className="text-sm text-muted-foreground">{shown.error}</span>
          ) : null}
        </div>
        {detail.isPending ? (
          <div role="status">
            <span className="sr-only">Loading the output</span>
            <Skeleton className="h-48 w-full" />
          </div>
        ) : detail.isError ? (
          <LoadError
            title="The output could not be loaded"
            error={detail.error}
          />
        ) : (
          <div className="flex flex-col gap-2">
            {shown.truncated ? (
              <p className="text-sm text-muted-foreground">
                The output was longer than 1 MiB. Its start was dropped.
              </p>
            ) : null}
            <div className="dark">
              <pre
                tabIndex={0}
                aria-label="Output of docker compose"
                className="max-h-[60svh] min-h-32 overflow-auto bg-background p-3 font-mono text-xs/5 break-all whitespace-pre-wrap text-foreground [color-scheme:dark]"
              >
                {detail.data.output ||
                  (shown.ended_at
                    ? "docker compose printed nothing."
                    : "Waiting for docker compose to print something.")}
              </pre>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  )
}
