import { useState, type FormEvent } from "react"
import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { PlusIcon } from "lucide-react"
import { toast } from "sonner"

import {
  api,
  can,
  messageOf,
  unwrap,
  type AlertChannel,
  type BackupDestination,
  type BackupMode,
  type BackupPlan,
  type BackupPlanRequest,
  type BackupPlanUpdate,
  type BackupRun,
  type Me,
  type Server,
} from "@/api/client"
import {
  alertChannelsQuery,
  backupDestinationsQuery,
  backupPlansQuery,
  composeProjectsQuery,
  meQuery,
  serversQuery,
  volumesQuery,
} from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows, RefreshFailed } from "@/components/states"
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
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { Textarea } from "@/components/ui/textarea"
import { BackupDestinations } from "@/features/backup-destinations"
import { Backups, Restores, Runs } from "@/features/backup-history"
import {
  MODES,
  keepText,
  modeText,
  runOutcome,
  runText,
  whatText,
} from "@/lib/backups"
import { WEEKDAYS, clockText, minuteOf, scheduleText } from "@/lib/cleanup"
import { timeAgo, zonedDateTime } from "@/lib/format"
import { usePageTitle } from "@/lib/use-page-title"

type PlanTask =
  | { kind: "create" }
  | { kind: "edit"; plan: BackupPlan }
  | { kind: "delete"; plan: BackupPlan }

/**
 * Backups: plans that copy Docker volumes to S3-compatible storage on a
 * schedule, where they go, the backups made and the way back.
 */
export function BackupsPage() {
  usePageTitle("Backups")

  const { data: me } = useSuspenseQuery(meQuery)

  if (!can(me, "backup.view")) {
    return (
      <>
        <PageHeader title="Backups" />
        <NotAllowed>
          Your account may not see backups. Ask a superadmin if you need to.
        </NotAllowed>
      </>
    )
  }

  return (
    <>
      <PageHeader
        title="Backups"
        description="Plans copy Docker volumes to a bucket at a set time. The server sends them there itself, compressed and encrypted, and old ones are removed as the plan says."
      />
      <div className="flex flex-col gap-10">
        <Plans me={me} />
        <Backups me={me} />
        <Restores />
        <Runs />
        <BackupDestinations me={me} />
      </div>
    </>
  )
}

/* Plans */

function Plans({ me }: { me: Me }) {
  const plans = useQuery(backupPlansQuery)
  const destinations = useQuery(backupDestinationsQuery)
  const servers = useQuery({ ...serversQuery, retry: false })
  // Channels need alert.view; without it a plan tells nobody new.
  const channels = useQuery({ ...alertChannelsQuery, retry: false })
  const [task, setTask] = useState<PlanTask | null>(null)

  const list = plans.data?.plans ?? []
  const timeZone = plans.data?.time_zone ?? ""
  const isFormReady =
    !destinations.isPending && !servers.isPending && !channels.isPending
  const canAdd = can(me, "backup.manage")

  const addButton = canAdd ? (
    <Button disabled={!isFormReady} onClick={() => setTask({ kind: "create" })}>
      {isFormReady ? (
        <PlusIcon data-icon="inline-start" />
      ) : (
        <Spinner data-icon="inline-start" />
      )}
      Add plan
    </Button>
  ) : null

  return (
    <section aria-labelledby="plans-heading" className="flex flex-col gap-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h2 id="plans-heading" className="font-heading text-lg font-semibold">
            Plans
          </h2>
          {timeZone ? (
            <p className="text-sm text-muted-foreground">
              Times are in Kaze&apos;s time zone, {timeZone}.
            </p>
          ) : null}
        </div>
        {list.length > 0 ? addButton : null}
      </div>

      {plans.isRefetchError ? <RefreshFailed error={plans.error} /> : null}
      {plans.isError && !plans.data ? (
        <LoadError
          title="The plans could not be loaded"
          error={plans.error}
          onRetry={() => void plans.refetch()}
        />
      ) : plans.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No plans yet</EmptyTitle>
            <EmptyDescription>
              A plan backs up the volumes of a server, or of one of its Compose
              projects, every day or every week. Add a destination below first.
            </EmptyDescription>
          </EmptyHeader>
          {addButton ? <EmptyContent>{addButton}</EmptyContent> : null}
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead className="hidden @xl/page:table-cell">When</TableHead>
              <TableHead className="hidden @2xl/page:table-cell">
                Last run
              </TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Backs up
              </TableHead>
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {plans.isPending ? (
              <LoadingRows columns={5} label="Loading plans" />
            ) : (
              list.map((plan) => (
                <PlanRow
                  key={plan.id}
                  plan={plan}
                  isFormReady={isFormReady}
                  onTask={setTask}
                />
              ))
            )}
          </TableBody>
        </Table>
      )}

      <Dialog
        open={task?.kind === "create" || task?.kind === "edit"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "create" || task?.kind === "edit" ? (
          <PlanForm
            key={task.kind === "edit" ? task.plan.id : "new"}
            me={me}
            plan={
              task.kind === "edit"
                ? (list.find((item) => item.id === task.plan.id) ?? task.plan)
                : undefined
            }
            timeZone={timeZone}
            servers={servers.data ?? []}
            destinations={destinations.data ?? []}
            channels={channels.data?.channels}
            onDone={() => setTask(null)}
          />
        ) : null}
      </Dialog>

      <AlertDialog
        open={task?.kind === "delete"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "delete" ? (
          <DeletePlan plan={task.plan} onDone={() => setTask(null)} />
        ) : null}
      </AlertDialog>
    </section>
  )
}

function PlanRow({
  plan,
  isFormReady,
  onTask,
}: {
  plan: BackupPlan
  isFormReady: boolean
  onTask: (task: PlanTask) => void
}) {
  const queryClient = useQueryClient()

  const run = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/backup-plans/{planId}/run", {
          params: { path: { planId: plan.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(`${plan.name} is starting`, {
        description: "Its run shows under Runs.",
      })
      await queryClient.invalidateQueries({ queryKey: ["backups", "runs"] })
    },
    onError: (error) => {
      toast.error(`${plan.name} did not start`, {
        description: messageOf(error),
      })
    },
  })

  return (
    <TableRow>
      <TableCell className="align-top font-medium whitespace-normal">
        {plan.name}
        {plan.is_enabled ? null : (
          <span className="ml-2 text-xs font-normal text-muted-foreground">
            Off
          </span>
        )}
        <p className="font-normal text-muted-foreground">{plan.server_name}</p>
        <p className="font-normal text-muted-foreground @xl/page:hidden">
          {scheduleText(plan)}.
        </p>
        <p className="font-normal text-muted-foreground @3xl/page:hidden">
          {whatText(plan)}. {keepText(plan)}.
        </p>
        <div className="font-normal @2xl/page:hidden">
          <LastRun plan={plan} />
        </div>
      </TableCell>
      <TableCell className="hidden align-top whitespace-normal @xl/page:table-cell">
        {scheduleText(plan)}
        {plan.is_enabled ? (
          <p
            className="text-muted-foreground"
            title={zonedDateTime(plan.next_run_at)}
          >
            Next {timeAgo(plan.next_run_at)}
          </p>
        ) : null}
      </TableCell>
      <TableCell className="hidden align-top whitespace-normal @2xl/page:table-cell">
        <LastRun plan={plan} />
      </TableCell>
      <TableCell className="hidden align-top whitespace-normal @3xl/page:table-cell">
        <span className="break-all">{whatText(plan)}</span>
        <p className="text-muted-foreground">
          {modeText(plan)}. {keepText(plan)}.
        </p>
      </TableCell>
      <TableCell className="w-px py-1 align-top">
        {plan.can_manage ? (
          <div className="flex flex-col items-end gap-1 @xl/page:flex-row @xl/page:justify-end">
            <Button
              variant="ghost"
              size="sm"
              disabled={run.isPending}
              onClick={() => run.mutate()}
            >
              {run.isPending ? <Spinner data-icon="inline-start" /> : null}
              Back up now<span className="sr-only"> {plan.name}</span>
            </Button>
            <Button
              variant="ghost"
              size="sm"
              disabled={!isFormReady}
              onClick={() => onTask({ kind: "edit", plan })}
            >
              Edit<span className="sr-only"> {plan.name}</span>
            </Button>
            <Button
              variant="ghost"
              size="sm"
              onClick={() => onTask({ kind: "delete", plan })}
            >
              Delete<span className="sr-only"> {plan.name}</span>
            </Button>
          </div>
        ) : null}
      </TableCell>
    </TableRow>
  )
}

/**
 * How a plan's last run went and when it last stored a backup, so a plan
 * that fails every night does not look like a healthy one.
 */
function LastRun({ plan }: { plan: BackupPlan }) {
  const last = plan.last_run

  if (!last) {
    return <span className="text-muted-foreground">Not run yet</span>
  }

  const outcome = runOutcome(last)

  return (
    <>
      <span
        className={
          outcome === "failed"
            ? "text-destructive"
            : outcome === "partly"
              ? "text-warning"
              : undefined
        }
        title={last.ended_at ? zonedDateTime(last.ended_at) : undefined}
      >
        {outcomeWord(last)} {last.ended_at ? timeAgo(last.ended_at) : null}
      </span>
      <p className="text-muted-foreground">
        {plan.last_backup_at ? (
          <span title={zonedDateTime(plan.last_backup_at)}>
            Last backup {timeAgo(plan.last_backup_at)}
          </span>
        ) : (
          "No backup stored yet"
        )}
      </p>
    </>
  )
}

function outcomeWord(run: BackupRun): string {
  switch (runOutcome(run)) {
    case "failed":
      return "Failed"
    case "partly":
      return runText(run).startsWith("Did not finish")
        ? "Did not finish"
        : "Partly failed"
    default:
      return "Succeeded"
  }
}

/** A count of backups to keep, as typed: 0 to 100, as the server allows. */
const isKeepValid = (value: string) =>
  /^\d+$/.test(value) && Number(value) <= 100

/** A container name, as the server takes it. */
const containerPattern = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$/

/** The most volumes a plan backs up. */
const MAX_VOLUMES = 64

function PlanForm({
  me,
  plan,
  timeZone,
  servers,
  destinations,
  channels,
  onDone,
}: {
  me: Me
  plan?: BackupPlan
  timeZone: string
  servers: Server[]
  destinations: BackupDestination[]
  /** Undefined when the user may not see the channels. */
  channels: AlertChannel[] | undefined
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  // The plan as it was when the form opened: saving sends when that was,
  // and Kaze refuses it when someone changed the plan since.
  const [read] = useState(plan)
  const isChangedElsewhere =
    read !== undefined &&
    plan !== undefined &&
    plan.updated_at !== read.updated_at
  const serverItems = servers
    .filter((server) => can(me, "backup.manage", server.group_id))
    .map((server) => ({ value: server.id, label: server.name }))
  const [name, setName] = useState(plan?.name ?? "")
  const [serverId, setServerId] = useState(
    plan?.server_id ?? serverItems[0]?.value ?? ""
  )
  const server = servers.find((item) => item.id === serverId)
  const destinationItems = destinations
    .filter((destination) => destination.group_id === server?.group_id)
    .map((destination) => ({ value: destination.id, label: destination.name }))
  const [destinationId, setDestinationId] = useState(
    plan?.destination_id ?? destinationItems[0]?.value ?? ""
  )
  const [what, setWhat] = useState<"volumes" | "project">(
    plan?.project ? "project" : "volumes"
  )
  const [volumes, setVolumes] = useState<string[]>(plan?.volumes ?? [])
  const [project, setProject] = useState(plan?.project ?? "")
  const [mode, setMode] = useState<BackupMode>(plan?.mode ?? "stop")
  const [commandContainer, setCommandContainer] = useState(
    plan?.command_container ?? ""
  )
  const [command, setCommand] = useState(plan?.command ?? "")
  const [frequency, setFrequency] = useState(plan?.frequency ?? "daily")
  const [weekday, setWeekday] = useState(String(plan?.weekday ?? 0))
  const [clock, setClock] = useState(clockText(plan?.minute_of_day ?? 2 * 60))
  const [keepDaily, setKeepDaily] = useState(String(plan?.keep_daily ?? 7))
  const [keepWeekly, setKeepWeekly] = useState(String(plan?.keep_weekly ?? 4))
  const [keepMonthly, setKeepMonthly] = useState(
    String(plan?.keep_monthly ?? 6)
  )
  const [channelIds, setChannelIds] = useState<string[]>(
    plan?.channel_ids ?? []
  )
  const [isEnabled, setIsEnabled] = useState(plan?.is_enabled ?? true)

  const isOnline = server?.status === "online"
  const serverVolumes = useQuery({
    ...volumesQuery(serverId),
    enabled: isOnline && what === "volumes",
    retry: false,
  })
  const projects = useQuery({
    ...composeProjectsQuery(serverId),
    enabled: what === "project",
    retry: false,
  })

  // The volumes to choose from: the server's, and those the plan already
  // names, in case the server is offline or a volume is gone.
  const volumeNames = [
    ...new Set([
      ...(serverVolumes.data ?? []).map((volume) => volume.name),
      ...volumes,
    ]),
  ].toSorted()
  const projectItems = [
    ...new Set([
      ...(projects.data ?? []).map((item) => item.name),
      ...(project ? [project] : []),
    ]),
  ]
    .toSorted()
    .map((value) => ({ value, label: value }))
  const frequencyItems = [
    { value: "daily", label: "Every day" },
    { value: "weekly", label: "Once a week" },
  ]
  const weekdayItems = WEEKDAYS.map((label, index) => ({
    value: String(index),
    label,
  }))
  const whatItems = [
    { value: "volumes", label: "Volumes I choose" },
    { value: "project", label: "The volumes of a Compose project" },
  ]
  const modeItems = MODES.map((item) => ({
    value: item.value,
    label: item.label,
  }))

  const minute = minuteOf(clock)
  const keeps = [keepDaily, keepWeekly, keepMonthly]
  const mayRunCommand = server
    ? can(me, "container.exec", server.group_id)
    : false

  // Why each part cannot be saved, in the server's words; "" when it can.
  const problems = {
    "plan-name":
      name.trim() === "" ? "Enter a name of at most 64 characters." : "",
    "plan-server": serverId === "" ? "Choose the server to back up." : "",
    "plan-destination": !destinationItems.some(
      (item) => item.value === destinationId
    )
      ? "Choose where the backups go."
      : "",
    "plan-what":
      what === "volumes"
        ? volumes.length === 0
          ? "Choose the volumes to back up, or a Compose project."
          : volumes.length > MAX_VOLUMES
            ? `A plan backs up at most ${MAX_VOLUMES} volumes.`
            : ""
        : project === ""
          ? "Enter the name of the Compose project."
          : "",
    "plan-mode":
      mode === "command" && !mayRunCommand
        ? "A plan that runs a command needs the right to open a shell in the server's containers."
        : "",
    "plan-command-container":
      mode === "command" && !containerPattern.test(commandContainer.trim())
        ? "Enter the container the command runs in."
        : "",
    "plan-command":
      mode === "command" && command.trim() === ""
        ? "Enter the command to run, of at most 4096 characters."
        : "",
    "plan-time": minute === undefined ? "Enter a time such as 02:30." : "",
    "plan-keep-daily": !keeps.every(isKeepValid)
      ? "A plan keeps at most 100 backups of each kind."
      : keeps.every((keep) => Number(keep) === 0)
        ? "Keep at least one backup."
        : "",
  }
  type ProblemId = keyof typeof problems

  // A reason shows once its field was left, or after a try to save.
  const [touched, setTouched] = useState<ReadonlySet<string>>(new Set())
  const [hasTried, setHasTried] = useState(false)
  const problemOf = (id: ProblemId) =>
    hasTried || touched.has(id) ? problems[id] : ""
  const firstProblem = (Object.keys(problems) as ProblemId[]).find(
    (id) => problems[id] !== ""
  )

  function markTouched(id: string) {
    const key = id.startsWith("plan-keep-") ? "plan-keep-daily" : id

    if (key in problems && !touched.has(key)) {
      setTouched(new Set(touched).add(key))
    }
  }

  const save = useMutation({
    mutationFn: () => {
      const body: BackupPlanRequest = {
        name: name.trim(),
        server_id: serverId,
        destination_id: destinationId,
        project: what === "project" ? project : undefined,
        volumes: what === "volumes" ? volumes : undefined,
        mode,
        command_container:
          mode === "command" ? commandContainer.trim() : undefined,
        command: mode === "command" ? command : undefined,
        frequency: frequency === "weekly" ? "weekly" : "daily",
        weekday: frequency === "weekly" ? Number(weekday) : undefined,
        minute_of_day: minute ?? 0,
        keep_daily: Number(keepDaily),
        keep_weekly: Number(keepWeekly),
        keep_monthly: Number(keepMonthly),
        is_enabled: isEnabled,
        channel_ids: channelIds,
      }

      if (!read) {
        return unwrap(api.POST("/backup-plans", { body }))
      }

      const update: BackupPlanUpdate = { ...body, updated_at: read.updated_at }

      return unwrap(
        api.PUT("/backup-plans/{planId}", {
          params: { path: { planId: read.id } },
          body: update,
        })
      )
    },
    onSuccess: async (saved) => {
      toast.success(plan ? `${saved.name} saved` : `${saved.name} created`)
      await queryClient.invalidateQueries({ queryKey: ["backups", "plans"] })
      onDone()
    },
  })

  function submit(event: FormEvent) {
    event.preventDefault()

    if (firstProblem === undefined) {
      save.mutate()

      return
    }

    setHasTried(true)
    document.getElementById(firstProblem)?.focus()
  }

  function chooseServer(id: string) {
    setServerId(id)
    setVolumes([])
    setProject("")

    const group = servers.find((item) => item.id === id)?.group_id
    const first = destinations.find(
      (destination) => destination.group_id === group
    )
    setDestinationId(first?.id ?? "")
  }

  function toggle(list: string[], value: string, isOn: boolean) {
    return isOn ? [...list, value] : list.filter((item) => item !== value)
  }

  return (
    <DialogContent className="max-h-[90dvh] overflow-y-auto">
      <DialogHeader className="pr-10">
        <DialogTitle>{plan ? "Edit plan" : "Add a plan"}</DialogTitle>
        <DialogDescription>
          A server that is offline at the time is backed up once when it is
          back.
        </DialogDescription>
      </DialogHeader>

      <form
        id="plan-form"
        onSubmit={submit}
        onBlur={(event) => markTouched(event.target.id)}
        noValidate
      >
        <FieldGroup className="gap-6">
          {save.isError ? (
            <Alert
              key={save.submittedAt}
              ref={(node) => node?.scrollIntoView({ block: "nearest" })}
              variant="destructive"
            >
              <AlertTitle>The plan was not saved</AlertTitle>
              <AlertDescription>{messageOf(save.error)}</AlertDescription>
            </Alert>
          ) : null}
          {isChangedElsewhere ? (
            <Alert>
              <AlertTitle>Someone changed this plan</AlertTitle>
              <AlertDescription>
                It changed since you opened the form, so saving is refused.
                Close the form and open it again to see their change.
              </AlertDescription>
            </Alert>
          ) : null}

          <Field>
            <FieldLabel htmlFor="plan-name">Name</FieldLabel>
            <Input
              id="plan-name"
              autoFocus
              autoComplete="off"
              maxLength={64}
              placeholder="Nightly shop backup"
              value={name}
              aria-invalid={problemOf("plan-name") !== "" || undefined}
              onChange={(event) => setName(event.target.value)}
            />
            <FieldError>{problemOf("plan-name")}</FieldError>
          </Field>

          <div className="grid gap-6 sm:grid-cols-2">
            <ChoiceField
              id="plan-server"
              label="Server"
              placeholder="Choose a server"
              items={serverItems}
              value={serverId}
              onChange={chooseServer}
              problem={problemOf("plan-server")}
            />
            <ChoiceField
              id="plan-destination"
              label="Destination"
              placeholder="Choose a destination"
              items={destinationItems}
              value={destinationId}
              onChange={setDestinationId}
              problem={problemOf("plan-destination")}
              description={
                server && destinationItems.length === 0
                  ? "The server's group has no destination yet. Add one below the plans first."
                  : undefined
              }
            />
          </div>

          <FieldSet>
            <FieldLegend variant="label">Backs up</FieldLegend>
            <ChoiceField
              id="plan-what"
              label="What"
              isLabelHidden
              items={whatItems}
              value={what}
              onChange={(value) =>
                setWhat(value === "project" ? "project" : "volumes")
              }
            />

            {what === "project" ? (
              <ChoiceField
                id="plan-project"
                label="Project"
                placeholder={
                  projects.isFetching
                    ? "Looking at the server"
                    : "Choose a project"
                }
                items={projectItems}
                value={project}
                onChange={setProject}
                description={
                  projects.isError
                    ? "The server could not be asked for its projects."
                    : "Volumes the project adds later are backed up too."
                }
              />
            ) : (
              <VolumeChoice
                names={volumeNames}
                chosen={volumes}
                isLoading={serverVolumes.isFetching}
                problem={
                  !isOnline && server
                    ? "The server is offline, so its volumes cannot be listed."
                    : serverVolumes.isError
                      ? messageOf(serverVolumes.error)
                      : undefined
                }
                onToggle={(value, isOn) =>
                  setVolumes((current) => toggle(current, value, isOn))
                }
              />
            )}
            <FieldError>{problemOf("plan-what")}</FieldError>
          </FieldSet>

          <Field>
            <FieldLabel htmlFor="plan-mode">While copying</FieldLabel>
            <Select
              items={modeItems}
              value={mode}
              onValueChange={(value) => setMode(value as BackupMode)}
            >
              <SelectTrigger id="plan-mode" className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {modeItems.map((item) => (
                    <SelectItem key={item.value} value={item.value}>
                      {item.label}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
            <FieldDescription>
              {MODES.find((item) => item.value === mode)?.help}
            </FieldDescription>
            <FieldError>{problemOf("plan-mode")}</FieldError>
          </Field>

          {mode === "command" ? (
            <>
              <Field>
                <FieldLabel htmlFor="plan-command-container">
                  In container
                </FieldLabel>
                <Input
                  id="plan-command-container"
                  autoComplete="off"
                  spellCheck={false}
                  className="font-mono"
                  placeholder="shop-db-1"
                  value={commandContainer}
                  aria-invalid={
                    problemOf("plan-command-container") !== "" || undefined
                  }
                  onChange={(event) => setCommandContainer(event.target.value)}
                />
                <FieldError>{problemOf("plan-command-container")}</FieldError>
              </Field>
              <Field>
                <FieldLabel htmlFor="plan-command">Command</FieldLabel>
                <Textarea
                  id="plan-command"
                  spellCheck={false}
                  className="font-mono text-xs"
                  maxLength={4096}
                  placeholder="pg_dumpall -U postgres > /var/lib/postgresql/data/dump.sql"
                  value={command}
                  aria-invalid={problemOf("plan-command") !== "" || undefined}
                  onChange={(event) => setCommand(event.target.value)}
                />
                <FieldDescription>
                  Run with sh -c. The backup stops if it fails. Its output is
                  shown in the run to those who may manage the plan, and left
                  out of notifications, since it may hold a password.
                </FieldDescription>
                <FieldError>{problemOf("plan-command")}</FieldError>
              </Field>
            </>
          ) : null}

          <div className="grid gap-6 sm:grid-cols-3">
            <ChoiceField
              id="plan-frequency"
              label="Runs"
              items={frequencyItems}
              value={frequency}
              onChange={(value) =>
                setFrequency(value === "weekly" ? "weekly" : "daily")
              }
            />
            {frequency === "weekly" ? (
              <ChoiceField
                id="plan-weekday"
                label="On"
                items={weekdayItems}
                value={weekday}
                onChange={setWeekday}
              />
            ) : null}
            <Field>
              <FieldLabel htmlFor="plan-time">At</FieldLabel>
              <Input
                id="plan-time"
                type="time"
                className="appearance-none bg-background [&::-webkit-calendar-picker-indicator]:hidden [&::-webkit-calendar-picker-indicator]:appearance-none"
                value={clock}
                aria-invalid={problemOf("plan-time") !== "" || undefined}
                onChange={(event) => setClock(event.target.value)}
              />
              {timeZone ? (
                <FieldDescription>{timeZone}</FieldDescription>
              ) : null}
            </Field>
          </div>

          <FieldSet>
            <FieldLegend variant="label">Keeps</FieldLegend>
            <FieldDescription>
              The newest backup of each day, week and month, this many of each.
              The newest backup is always kept.
            </FieldDescription>
            <div className="grid grid-cols-3 gap-4">
              <KeepField
                id="plan-keep-daily"
                label="Daily"
                value={keepDaily}
                onChange={setKeepDaily}
              />
              <KeepField
                id="plan-keep-weekly"
                label="Weekly"
                value={keepWeekly}
                onChange={setKeepWeekly}
              />
              <KeepField
                id="plan-keep-monthly"
                label="Monthly"
                value={keepMonthly}
                onChange={setKeepMonthly}
              />
            </div>
            <FieldError>{problemOf("plan-keep-daily")}</FieldError>
          </FieldSet>

          {channels ? (
            <FieldSet>
              <FieldLegend variant="label">Tell when a run fails</FieldLegend>
              {channels.length === 0 ? (
                <FieldDescription>
                  There are no alert channels yet. Runs still show on this page.
                </FieldDescription>
              ) : (
                <FieldGroup data-slot="checkbox-group" className="gap-3">
                  {channels.map((channel) => (
                    <Field key={channel.id} orientation="horizontal">
                      <Checkbox
                        id={`plan-channel-${channel.id}`}
                        checked={channelIds.includes(channel.id)}
                        onCheckedChange={(checked) =>
                          setChannelIds((current) =>
                            toggle(current, channel.id, checked === true)
                          )
                        }
                      />
                      <FieldLabel
                        htmlFor={`plan-channel-${channel.id}`}
                        className="font-normal tracking-normal normal-case"
                      >
                        {channel.name}
                      </FieldLabel>
                    </Field>
                  ))}
                </FieldGroup>
              )}
            </FieldSet>
          ) : null}

          <Field orientation="horizontal">
            <Checkbox
              id="plan-enabled"
              checked={isEnabled}
              onCheckedChange={(checked) => setIsEnabled(checked === true)}
            />
            <FieldContent className="gap-0.5">
              <FieldLabel
                htmlFor="plan-enabled"
                className="font-normal tracking-normal normal-case"
              >
                On
              </FieldLabel>
              <FieldDescription>
                A plan that is off is kept, and runs only when asked to.
              </FieldDescription>
            </FieldContent>
          </Field>
        </FieldGroup>
      </form>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onDone}>
          Cancel
        </Button>
        <Button type="submit" form="plan-form" disabled={save.isPending}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {plan ? "Save plan" : "Add plan"}
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

/** A labelled select of a few choices. */
function ChoiceField({
  id,
  label,
  isLabelHidden = false,
  placeholder,
  items,
  value,
  onChange,
  description,
  problem,
}: {
  id: string
  label: string
  isLabelHidden?: boolean
  placeholder?: string
  items: { value: string; label: string }[]
  value: string
  onChange: (value: string) => void
  description?: string
  /** Why the choice cannot be saved; "" when it can. */
  problem?: string
}) {
  return (
    <Field>
      <FieldLabel
        htmlFor={id}
        className={isLabelHidden ? "sr-only" : undefined}
      >
        {label}
      </FieldLabel>
      <Select
        items={items}
        value={value}
        onValueChange={(next) => onChange(next as string)}
      >
        <SelectTrigger
          id={id}
          className="w-full"
          aria-invalid={problem ? true : undefined}
        >
          <SelectValue placeholder={placeholder} />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            {items.map((item) => (
              <SelectItem key={item.value} value={item.value}>
                {item.label}
              </SelectItem>
            ))}
          </SelectGroup>
        </SelectContent>
      </Select>
      {description ? <FieldDescription>{description}</FieldDescription> : null}
      <FieldError>{problem}</FieldError>
    </Field>
  )
}

function VolumeChoice({
  names,
  chosen,
  isLoading,
  problem,
  onToggle,
}: {
  names: string[]
  chosen: string[]
  isLoading: boolean
  problem?: string
  onToggle: (name: string, isOn: boolean) => void
}) {
  return (
    <div className="flex flex-col gap-3">
      {problem ? (
        <p className="text-sm text-muted-foreground">{problem}</p>
      ) : null}
      {isLoading && names.length === 0 ? (
        <p className="flex items-center gap-2 text-sm text-muted-foreground">
          <Spinner /> Looking at the server
        </p>
      ) : !problem && names.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          The server has no volumes.
        </p>
      ) : (
        <FieldGroup
          data-slot="checkbox-group"
          className="max-h-56 gap-3 overflow-y-auto"
        >
          {names.map((name) => (
            <Field key={name} orientation="horizontal">
              <Checkbox
                id={`plan-volume-${name}`}
                checked={chosen.includes(name)}
                onCheckedChange={(checked) => onToggle(name, checked === true)}
              />
              <FieldLabel
                htmlFor={`plan-volume-${name}`}
                className="font-mono text-xs font-normal tracking-normal break-all normal-case"
              >
                {name}
              </FieldLabel>
            </Field>
          ))}
        </FieldGroup>
      )}
    </div>
  )
}

function KeepField({
  id,
  label,
  value,
  onChange,
}: {
  id: string
  label: string
  value: string
  onChange: (value: string) => void
}) {
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <Input
        id={id}
        type="number"
        inputMode="numeric"
        min={0}
        max={100}
        aria-invalid={!isKeepValid(value) || undefined}
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />
    </Field>
  )
}

function DeletePlan({
  plan,
  onDone,
}: {
  plan: BackupPlan
  onDone: () => void
}) {
  const queryClient = useQueryClient()

  const remove = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/backup-plans/{planId}", {
          params: { path: { planId: plan.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(`${plan.name} deleted`)
      onDone()
      await queryClient.invalidateQueries({ queryKey: ["backups"] })
    },
    onError: (error) => {
      toast.error(`${plan.name} was not deleted`, {
        description: messageOf(error),
      })
      onDone()
    },
  })

  return (
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>Delete {plan.name}?</AlertDialogTitle>
        <AlertDialogDescription>
          No more backups are made. The backups it made stay in the bucket and
          in the list, and can still be restored, but are no longer removed when
          they get old.
        </AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel>Keep it</AlertDialogCancel>
        <AlertDialogAction
          variant="destructive"
          disabled={remove.isPending}
          onClick={() => remove.mutate()}
        >
          Delete plan
        </AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  )
}
