import { useState, type FormEvent, type ReactNode } from "react"
import {
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { PlusIcon } from "lucide-react"
import { toast } from "sonner"

import {
  api,
  can,
  messageOf,
  unwrap,
  type AlertChannel,
  type CleanupPlan,
  type CleanupPlanRequest,
  type CleanupPreview,
  type CleanupRun,
  type Group,
  type Me,
  type Server,
} from "@/api/client"
import {
  alertChannelsQuery,
  cleanupPlansQuery,
  groupsQuery,
  meQuery,
  serversQuery,
} from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows } from "@/components/states"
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
import {
  WEEKDAYS,
  clockText,
  minuteOf,
  removesText,
  runText,
  scheduleText,
} from "@/lib/cleanup"
import { dateTime, timeAgo } from "@/lib/format"
import { formatBytes } from "@/lib/metrics"
import { usePageTitle } from "@/lib/use-page-title"

const PAGE_SIZE = 50
/** How often the runs are read while one waits or runs, and otherwise. */
const RUNS_BUSY_MS = 3_000
const RUNS_IDLE_MS = 30_000

/** The value of the "applies to" select for every server. */
const EVERYWHERE = "all"

type PlanTask =
  | { kind: "create" }
  | { kind: "edit"; plan: CleanupPlan }
  | { kind: "preview"; plan: CleanupPlan }
  | { kind: "delete"; plan: CleanupPlan }

/** Whether the user may prune on every group. */
function prunesEverywhere(me: Me): boolean {
  return me.access.superadmin || me.access.all_groups.includes("system.prune")
}

/**
 * Cleanup: plans that remove what Docker leaves behind on a schedule, and
 * what each of their runs removed.
 */
export function CleanupPage() {
  usePageTitle("Cleanup")

  const { data: me } = useSuspenseQuery(meQuery)

  if (!can(me, "system.prune")) {
    return (
      <>
        <PageHeader title="Cleanup" />
        <NotAllowed>
          Your account may not clean up servers. Ask a superadmin if you need
          to.
        </NotAllowed>
      </>
    )
  }

  return (
    <>
      <PageHeader
        title="Cleanup"
        description="Plans remove what Docker leaves behind at a set time, one thing at a time so the server stays responsive. Volumes are never removed, and nothing labelled kaze.keep=true is."
      />
      <div className="flex flex-col gap-10">
        <Plans me={me} />
        <Runs />
      </div>
    </>
  )
}

/* Plans */

function Plans({ me }: { me: Me }) {
  const plans = useQuery(cleanupPlansQuery)
  const groups = useQuery(groupsQuery)
  const servers = useQuery({ ...serversQuery, retry: false })
  // Channels need alert.view; without it a plan tells nobody new.
  const channels = useQuery({ ...alertChannelsQuery, retry: false })
  const [task, setTask] = useState<PlanTask | null>(null)

  const list = plans.data?.plans ?? []
  const timeZone = plans.data?.time_zone ?? ""
  const isFormReady =
    !groups.isPending && !servers.isPending && !channels.isPending

  const scopeOf = (plan: CleanupPlan) => {
    if (plan.server_id) {
      return (
        servers.data?.find((item) => item.id === plan.server_id)?.name ??
        "One server"
      )
    }

    if (plan.group_id) {
      const group = groups.data?.find((item) => item.id === plan.group_id)

      return group ? `Servers in ${group.name}` : "One group"
    }

    return "Every server"
  }

  const addButton = (
    <Button disabled={!isFormReady} onClick={() => setTask({ kind: "create" })}>
      {isFormReady ? (
        <PlusIcon data-icon="inline-start" />
      ) : (
        <Spinner data-icon="inline-start" />
      )}
      Add plan
    </Button>
  )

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

      {plans.isError ? (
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
              A plan removes old images, stopped containers and build cache
              every day or every week, before they fill a disk. Preview shows
              what it would remove first.
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>{addButton}</EmptyContent>
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead className="hidden @xl/page:table-cell">When</TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Removes
              </TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Applies to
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
                <TableRow key={plan.id}>
                  <TableCell className="align-top font-medium whitespace-normal">
                    {plan.name}
                    {plan.is_enabled ? null : (
                      <span className="ml-2 text-xs font-normal text-muted-foreground">
                        Off
                      </span>
                    )}
                    <p className="font-normal text-muted-foreground @xl/page:hidden">
                      {scheduleText(plan)}. {scopeOf(plan)}.
                    </p>
                    <p className="font-normal text-muted-foreground @3xl/page:hidden">
                      {removesText(plan)}.
                    </p>
                  </TableCell>
                  <TableCell className="hidden align-top whitespace-normal @xl/page:table-cell">
                    {scheduleText(plan)}
                    {plan.is_enabled ? (
                      <p
                        className="text-muted-foreground"
                        title={dateTime(plan.next_run_at)}
                      >
                        Next {timeAgo(plan.next_run_at)}
                      </p>
                    ) : null}
                  </TableCell>
                  <TableCell className="hidden align-top whitespace-normal text-muted-foreground @3xl/page:table-cell">
                    {removesText(plan)}
                  </TableCell>
                  <TableCell className="hidden align-top text-muted-foreground @xl/page:table-cell">
                    {scopeOf(plan)}
                  </TableCell>
                  <TableCell className="w-px py-1 align-top">
                    {plan.can_manage ? (
                      <div className="flex justify-end gap-1">
                        <Button
                          variant="ghost"
                          size="sm"
                          onClick={() => setTask({ kind: "preview", plan })}
                        >
                          Preview<span className="sr-only"> {plan.name}</span>
                        </Button>
                        <Button
                          variant="ghost"
                          size="sm"
                          disabled={!isFormReady}
                          onClick={() => setTask({ kind: "edit", plan })}
                        >
                          Edit<span className="sr-only"> {plan.name}</span>
                        </Button>
                        <Button
                          variant="ghost"
                          size="sm"
                          onClick={() => setTask({ kind: "delete", plan })}
                        >
                          Delete<span className="sr-only"> {plan.name}</span>
                        </Button>
                      </div>
                    ) : null}
                  </TableCell>
                </TableRow>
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
            plan={task.kind === "edit" ? task.plan : undefined}
            timeZone={timeZone}
            groups={groups.data ?? []}
            servers={servers.data ?? []}
            channels={channels.data?.channels}
            onDone={() => setTask(null)}
          />
        ) : null}
      </Dialog>

      <Dialog
        open={task?.kind === "preview"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "preview" ? (
          <PreviewPlan plan={task.plan} onDone={() => setTask(null)} />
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

function scopeValue(plan?: CleanupPlan): string {
  if (plan?.server_id) {
    return `server:${plan.server_id}`
  }

  if (plan?.group_id) {
    return `group:${plan.group_id}`
  }

  return EVERYWHERE
}

/** A kind of thing a plan removes, and after how many days. */
type Removal = { isOn: boolean; days: string }

function removalOf(days: number | undefined, fallback: string): Removal {
  return days === undefined
    ? { isOn: false, days: fallback }
    : { isOn: true, days: String(days) }
}

const isDaysValid = (removal: Removal) =>
  !removal.isOn ||
  (removal.days !== "" &&
    Number.isInteger(Number(removal.days)) &&
    Number(removal.days) >= 0 &&
    Number(removal.days) <= 3650)

const daysOf = (removal: Removal) =>
  removal.isOn ? Number(removal.days) : undefined

function PlanForm({
  me,
  plan,
  timeZone,
  groups,
  servers,
  channels,
  onDone,
}: {
  me: Me
  plan?: CleanupPlan
  timeZone: string
  groups: Group[]
  servers: Server[]
  /** Undefined when the user may not see the channels. */
  channels: AlertChannel[] | undefined
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const [name, setName] = useState(plan?.name ?? "")
  const [scope, setScope] = useState(() => {
    const value = scopeValue(plan)

    // A new plan starts where the user may make one.
    if (!plan && !prunesEverywhere(me)) {
      const group = groups.find((item) => can(me, "system.prune", item.id))

      return group ? `group:${group.id}` : value
    }

    return value
  })
  const [frequency, setFrequency] = useState(plan?.frequency ?? "weekly")
  const [weekday, setWeekday] = useState(String(plan?.weekday ?? 0))
  const [clock, setClock] = useState(clockText(plan?.minute_of_day ?? 3 * 60))
  const [containers, setContainers] = useState(() =>
    removalOf(plan ? plan.container_days : 7, "7")
  )
  const [images, setImages] = useState(() =>
    removalOf(plan ? plan.image_days : 14, "14")
  )
  const [isAllImages, setIsAllImages] = useState(plan?.all_images ?? true)
  const [buildCache, setBuildCache] = useState(() =>
    removalOf(plan ? plan.build_cache_days : 7, "7")
  )
  const [isNetworks, setIsNetworks] = useState(plan?.networks ?? false)
  const [channelIds, setChannelIds] = useState<string[]>(
    plan?.channel_ids ?? []
  )
  const [isEnabled, setIsEnabled] = useState(plan?.is_enabled ?? true)

  const scopeItems = [
    ...(prunesEverywhere(me) || scope === EVERYWHERE
      ? [{ value: EVERYWHERE, label: "Every server" }]
      : []),
    ...groups
      .filter((group) => can(me, "system.prune", group.id))
      .map((group) => ({
        value: `group:${group.id}`,
        label: `Servers in ${group.name}`,
      })),
    ...servers
      .filter((server) => can(me, "system.prune", server.group_id))
      .map((server) => ({ value: `server:${server.id}`, label: server.name })),
  ]
  const frequencyItems = [
    { value: "daily", label: "Every day" },
    { value: "weekly", label: "Once a week" },
  ]
  const weekdayItems = WEEKDAYS.map((label, index) => ({
    value: String(index),
    label,
  }))

  const minute = minuteOf(clock)
  const hasRemoval =
    containers.isOn || images.isOn || buildCache.isOn || isNetworks
  const isComplete =
    name.trim() !== "" &&
    minute !== undefined &&
    hasRemoval &&
    [containers, images, buildCache].every(isDaysValid)

  const save = useMutation({
    mutationFn: () => {
      const [scopeKind, scopeId] = scope.split(":")
      const body: CleanupPlanRequest = {
        name: name.trim(),
        group_id: scopeKind === "group" ? scopeId : undefined,
        server_id: scopeKind === "server" ? scopeId : undefined,
        frequency: frequency === "daily" ? "daily" : "weekly",
        weekday: frequency === "weekly" ? Number(weekday) : undefined,
        minute_of_day: minute ?? 0,
        container_days: daysOf(containers),
        image_days: daysOf(images),
        all_images: images.isOn && isAllImages,
        build_cache_days: daysOf(buildCache),
        networks: isNetworks,
        is_enabled: isEnabled,
        channel_ids: channelIds,
      }

      return plan
        ? unwrap(
            api.PUT("/cleanup-plans/{planId}", {
              params: { path: { planId: plan.id } },
              body,
            })
          )
        : unwrap(api.POST("/cleanup-plans", { body }))
    },
    onSuccess: async (saved) => {
      toast.success(plan ? `${saved.name} saved` : `${saved.name} created`)
      await queryClient.invalidateQueries({ queryKey: ["cleanup"] })
      onDone()
    },
  })

  function submit(event: FormEvent) {
    event.preventDefault()

    if (isComplete) {
      save.mutate()
    }
  }

  function toggleChannel(id: string, isOn: boolean) {
    setChannelIds((current) =>
      isOn ? [...current, id] : current.filter((item) => item !== id)
    )
  }

  return (
    <DialogContent className="max-h-[90dvh] overflow-y-auto">
      <DialogHeader className="pr-10">
        <DialogTitle>{plan ? "Edit plan" : "Add a plan"}</DialogTitle>
        <DialogDescription>
          Each server the plan covers is cleaned up on its own. A server that is
          offline at the time is cleaned up once when it is back.
        </DialogDescription>
      </DialogHeader>

      <form id="plan-form" onSubmit={submit} noValidate>
        <FieldGroup className="gap-6">
          {save.isError ? (
            <Alert variant="destructive">
              <AlertTitle>The plan was not saved</AlertTitle>
              <AlertDescription>{messageOf(save.error)}</AlertDescription>
            </Alert>
          ) : null}

          <Field>
            <FieldLabel htmlFor="plan-name">Name</FieldLabel>
            <Input
              id="plan-name"
              autoFocus
              autoComplete="off"
              maxLength={64}
              placeholder="Weekly cleanup"
              value={name}
              onChange={(event) => setName(event.target.value)}
            />
          </Field>

          <Field>
            <FieldLabel htmlFor="plan-scope">Applies to</FieldLabel>
            <Select
              items={scopeItems}
              value={scope}
              onValueChange={(value) => setScope(value as string)}
            >
              <SelectTrigger id="plan-scope" className="w-full">
                <SelectValue placeholder="Choose servers" />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {scopeItems.map((item) => (
                    <SelectItem key={item.value} value={item.value}>
                      {item.label}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
            <FieldDescription>
              A plan for a group also covers servers added to it later.
            </FieldDescription>
          </Field>

          <div className="grid gap-6 sm:grid-cols-3">
            <Field>
              <FieldLabel htmlFor="plan-frequency">Runs</FieldLabel>
              <Select
                items={frequencyItems}
                value={frequency}
                onValueChange={(value) =>
                  setFrequency(value === "daily" ? "daily" : "weekly")
                }
              >
                <SelectTrigger id="plan-frequency" className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    {frequencyItems.map((item) => (
                      <SelectItem key={item.value} value={item.value}>
                        {item.label}
                      </SelectItem>
                    ))}
                  </SelectGroup>
                </SelectContent>
              </Select>
            </Field>
            {frequency === "weekly" ? (
              <Field>
                <FieldLabel htmlFor="plan-weekday">On</FieldLabel>
                <Select
                  items={weekdayItems}
                  value={weekday}
                  onValueChange={(value) => setWeekday(value as string)}
                >
                  <SelectTrigger id="plan-weekday" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      {weekdayItems.map((item) => (
                        <SelectItem key={item.value} value={item.value}>
                          {item.label}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
              </Field>
            ) : null}
            <Field>
              <FieldLabel htmlFor="plan-time">At</FieldLabel>
              <Input
                id="plan-time"
                type="time"
                className="appearance-none bg-background [&::-webkit-calendar-picker-indicator]:hidden [&::-webkit-calendar-picker-indicator]:appearance-none"
                value={clock}
                aria-invalid={minute === undefined || undefined}
                onChange={(event) => setClock(event.target.value)}
              />
              {timeZone ? (
                <FieldDescription>{timeZone}</FieldDescription>
              ) : null}
            </Field>
          </div>

          <FieldSet>
            <FieldLegend variant="label">Removes</FieldLegend>
            <FieldDescription>
              A number of days of 0 removes everything of that kind.
            </FieldDescription>
            <div className="flex flex-col gap-4">
              <RemovalField
                id="plan-containers"
                label="Stopped containers"
                daysLabel="stopped for at least"
                removal={containers}
                onChange={setContainers}
              />
              <RemovalField
                id="plan-images"
                label="Images no container uses"
                daysLabel="made at least"
                daysSuffix="days ago"
                removal={images}
                onChange={setImages}
              >
                <Field orientation="horizontal">
                  <Checkbox
                    id="plan-all-images"
                    checked={isAllImages}
                    disabled={!images.isOn}
                    onCheckedChange={(checked) =>
                      setIsAllImages(checked === true)
                    }
                  />
                  <FieldContent className="gap-0.5">
                    <FieldLabel
                      htmlFor="plan-all-images"
                      className="font-normal tracking-normal normal-case"
                    >
                      Tagged ones too
                    </FieldLabel>
                    <FieldDescription>
                      Off removes only images without a name. The images of the
                      Compose projects on a server always stay.
                    </FieldDescription>
                  </FieldContent>
                </Field>
              </RemovalField>
              <RemovalField
                id="plan-build-cache"
                label="Build cache"
                daysLabel="unused for at least"
                removal={buildCache}
                onChange={setBuildCache}
              />
              <Field orientation="horizontal">
                <Checkbox
                  id="plan-networks"
                  checked={isNetworks}
                  onCheckedChange={(checked) => setIsNetworks(checked === true)}
                />
                <FieldLabel
                  htmlFor="plan-networks"
                  className="font-normal tracking-normal normal-case"
                >
                  Networks no container uses
                </FieldLabel>
              </Field>
            </div>
            {hasRemoval ? null : (
              <p role="alert" className="text-sm text-destructive">
                Choose at least one thing to remove.
              </p>
            )}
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
                          toggleChannel(channel.id, checked === true)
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
        <Button
          type="submit"
          form="plan-form"
          disabled={save.isPending || !isComplete}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {plan ? "Save plan" : "Add plan"}
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

/** One kind a plan may remove: a box to tick, and its number of days. */
function RemovalField({
  id,
  label,
  daysLabel,
  daysSuffix = "days",
  removal,
  onChange,
  children,
}: {
  id: string
  label: string
  daysLabel: string
  daysSuffix?: string
  removal: Removal
  onChange: (removal: Removal) => void
  children?: ReactNode
}) {
  return (
    <div className="flex flex-col gap-2">
      <Field orientation="horizontal">
        <Checkbox
          id={id}
          checked={removal.isOn}
          onCheckedChange={(checked) =>
            onChange({ ...removal, isOn: checked === true })
          }
        />
        <FieldLabel
          htmlFor={id}
          className="font-normal tracking-normal normal-case"
        >
          {label}
        </FieldLabel>
      </Field>
      {removal.isOn ? (
        <div className="flex flex-col gap-2 pl-7">
          <div className="flex flex-wrap items-center gap-2 text-sm text-muted-foreground">
            <span>{daysLabel}</span>
            <Input
              id={`${id}-days`}
              type="number"
              inputMode="numeric"
              min={0}
              max={3650}
              aria-label={`${label}: days`}
              aria-invalid={!isDaysValid(removal) || undefined}
              className="w-20"
              value={removal.days}
              onChange={(event) =>
                onChange({ ...removal, days: event.target.value })
              }
            />
            <span>{daysSuffix}</span>
          </div>
          {children}
        </div>
      ) : null}
    </div>
  )
}

/** What a plan would remove now, and the way to run it at once. */
function PreviewPlan({
  plan,
  onDone,
}: {
  plan: CleanupPlan
  onDone: () => void
}) {
  const queryClient = useQueryClient()

  const preview = useQuery({
    queryKey: ["cleanup", "preview", plan.id],
    queryFn: () =>
      unwrap(
        api.POST("/cleanup-plans/{planId}/preview", {
          params: { path: { planId: plan.id } },
        })
      ),
    gcTime: 0,
    staleTime: Infinity,
    retry: false,
  })

  const run = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/cleanup-plans/{planId}/run", {
          params: { path: { planId: plan.id } },
        })
      ),
    onSuccess: async (runs) => {
      toast.success(
        runs.length === 0
          ? `${plan.name} already waits to run on its servers`
          : runs.length === 1
            ? `${plan.name} is running on ${runs[0].server_name}`
            : `${plan.name} is running on ${runs.length} servers`
      )
      onDone()
      await queryClient.invalidateQueries({ queryKey: ["cleanup", "runs"] })
    },
  })

  const servers = preview.data ?? []
  const total = servers.reduce((sum, server) => sum + server.max_size, 0)

  return (
    <DialogContent className="max-h-[90dvh] overflow-y-auto">
      <DialogHeader className="pr-10">
        <DialogTitle>Preview of {plan.name}</DialogTitle>
        <DialogDescription>
          What the plan would remove now. Nothing is removed until it runs.
        </DialogDescription>
      </DialogHeader>

      <div aria-live="polite" className="flex flex-col gap-4">
        {preview.isPending ? (
          <p className="flex items-center gap-2 text-sm text-muted-foreground">
            <Spinner /> Looking at the servers
          </p>
        ) : preview.isError ? (
          <LoadError
            title="The servers could not be looked at"
            error={preview.error}
            onRetry={() => void preview.refetch()}
          />
        ) : servers.length === 0 ? (
          <p className="text-sm text-muted-foreground">
            The plan covers no servers yet.
          </p>
        ) : (
          <>
            {servers.length > 1 ? (
              <p className="text-sm font-medium">
                Up to {formatBytes(total)} on {servers.length} servers
              </p>
            ) : null}
            {servers.map((server) => (
              <ServerPreview key={server.server_id} preview={server} />
            ))}
          </>
        )}

        {run.isError ? (
          <Alert variant="destructive">
            <AlertTitle>The plan did not start</AlertTitle>
            <AlertDescription>{messageOf(run.error)}</AlertDescription>
          </Alert>
        ) : null}
      </div>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onDone}>
          Close
        </Button>
        <Button
          disabled={!preview.isSuccess || servers.length === 0 || run.isPending}
          onClick={() => run.mutate()}
        >
          {run.isPending ? <Spinner data-icon="inline-start" /> : null}
          Clean up now
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

function ServerPreview({ preview }: { preview: CleanupPreview }) {
  const kinds = [
    { label: "Containers", items: preview.containers },
    { label: "Images", items: preview.images },
    { label: "Networks", items: preview.networks },
  ].filter((kind) => kind.items.length > 0)
  const isEmpty = kinds.length === 0 && preview.build_cache_records === 0

  return (
    <section className="flex flex-col gap-2 border-t pt-3">
      <h3 className="flex flex-wrap items-baseline justify-between gap-x-4 text-sm font-medium">
        {preview.server_name}
        {preview.error || isEmpty ? null : (
          <span className="font-normal text-muted-foreground">
            Up to {formatBytes(preview.max_size)}
          </span>
        )}
      </h3>
      {preview.error ? (
        <p className="text-sm text-muted-foreground">{preview.error}</p>
      ) : isEmpty ? (
        <p className="text-sm text-muted-foreground">Nothing to remove.</p>
      ) : (
        <dl className="grid gap-2 text-sm">
          {kinds.map((kind) => (
            <div key={kind.label}>
              <dt className="text-muted-foreground">
                {kind.label} ({kind.items.length})
              </dt>
              <dd className="font-mono text-xs break-all">
                {kind.items
                  .map((item) =>
                    item.size
                      ? `${item.name} (${formatBytes(item.size)})`
                      : item.name
                  )
                  .join(", ")}
              </dd>
            </div>
          ))}
          {preview.build_cache_records > 0 ? (
            <div>
              <dt className="text-muted-foreground">Build cache</dt>
              <dd>
                {preview.build_cache_records === 1
                  ? "1 entry"
                  : `${preview.build_cache_records} entries`}
                , {formatBytes(preview.build_cache_size)}
              </dd>
            </div>
          ) : null}
        </dl>
      )}
    </section>
  )
}

function DeletePlan({
  plan,
  onDone,
}: {
  plan: CleanupPlan
  onDone: () => void
}) {
  const queryClient = useQueryClient()

  const remove = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/cleanup-plans/{planId}", {
          params: { path: { planId: plan.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(`${plan.name} deleted`)
      onDone()
      await queryClient.invalidateQueries({ queryKey: ["cleanup"] })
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
          Runs waiting for a server that is offline are dropped. The runs that
          happened stay in the list.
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

/* Runs */

const isBusy = (run: CleanupRun) => !run.ended_at

function Runs() {
  const runs = useInfiniteQuery({
    queryKey: ["cleanup", "runs"],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/cleanup-runs", {
          params: { query: { before_id: pageParam, limit: PAGE_SIZE } },
        })
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) =>
      page.length === PAGE_SIZE ? page[page.length - 1].id : undefined,
    refetchInterval: (query) =>
      query.state.data?.pages[0]?.some(isBusy) ? RUNS_BUSY_MS : RUNS_IDLE_MS,
  })

  const list = runs.data?.pages.flat() ?? []

  return (
    <section aria-labelledby="runs-heading" className="flex flex-col gap-4">
      <h2 id="runs-heading" className="font-heading text-lg font-semibold">
        Runs
      </h2>

      {runs.isError ? (
        <LoadError
          title="The runs could not be loaded"
          error={runs.error}
          onRetry={() => void runs.refetch()}
        />
      ) : runs.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No runs yet</EmptyTitle>
            <EmptyDescription>
              Each time a plan runs on a server, what it removed and how much
              space it freed shows up here.
            </EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Server</TableHead>
                <TableHead>Result</TableHead>
                <TableHead className="hidden @xl/page:table-cell">
                  Plan
                </TableHead>
                <TableHead className="hidden @xl/page:table-cell">
                  When
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {runs.isPending ? (
                <LoadingRows columns={4} label="Loading runs" />
              ) : (
                list.map((run) => <RunRow key={run.id} run={run} />)
              )}
            </TableBody>
          </Table>

          {runs.hasNextPage ? (
            <div>
              <Button
                variant="outline"
                disabled={runs.isFetchingNextPage}
                onClick={() => void runs.fetchNextPage()}
              >
                {runs.isFetchingNextPage ? (
                  <Spinner data-icon="inline-start" />
                ) : null}
                Load older runs
              </Button>
            </div>
          ) : null}
        </>
      )}
    </section>
  )
}

function RunRow({ run }: { run: CleanupRun }) {
  const when = run.ended_at ?? run.started_at ?? run.requested_at
  const hasProblem = run.error !== undefined || run.failures.length > 0

  return (
    <TableRow>
      <TableCell className="align-top font-medium">
        {run.server_id ? (
          <Link
            to="/servers/$serverId"
            params={{ serverId: run.server_id }}
            className="underline-offset-4 hover:underline"
          >
            {run.server_name}
          </Link>
        ) : (
          run.server_name
        )}
      </TableCell>
      <TableCell className="align-top whitespace-normal">
        <span className="flex items-center gap-2">
          {isBusy(run) && run.started_at ? <Spinner /> : null}
          {run.error ? "Did not finish" : runText(run)}
        </span>
        {hasProblem ? (
          <ul className="mt-1 flex flex-col gap-0.5 text-destructive">
            {run.error ? <li>{run.error}</li> : null}
            {run.failures.map((failure) => (
              <li key={failure} className="break-words">
                {failure}
              </li>
            ))}
          </ul>
        ) : null}
        <p className="text-muted-foreground @xl/page:hidden">
          {run.plan_name}, {timeAgo(when)}
        </p>
      </TableCell>
      <TableCell className="hidden align-top text-muted-foreground @xl/page:table-cell">
        {run.plan_name}
        {run.trigger === "manual" ? " (by hand)" : ""}
      </TableCell>
      <TableCell
        className="hidden align-top text-muted-foreground @xl/page:table-cell"
        title={dateTime(when)}
      >
        {timeAgo(when)}
      </TableCell>
    </TableRow>
  )
}
