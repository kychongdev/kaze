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
  type CleanupPreviews,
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
  isPreviewOld,
  minuteOf,
  planGapText,
  removesText,
  runText,
  scheduleText,
  startedText,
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

      {task?.kind === "create" || task?.kind === "edit" ? (
        <PlanForm
          key={task.kind === "edit" ? task.plan.id : "new"}
          me={me}
          plan={task.kind === "edit" ? task.plan : undefined}
          latest={
            task.kind === "edit"
              ? list.find((item) => item.id === task.plan.id)
              : undefined
          }
          timeZone={timeZone}
          groups={groups.data ?? []}
          servers={servers.data ?? []}
          channels={channels.data?.channels}
          onDone={() => setTask(null)}
        />
      ) : null}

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
  latest,
  timeZone,
  groups,
  servers,
  channels,
  onDone,
}: {
  me: Me
  /** The plan as it was when the form opened. */
  plan?: CleanupPlan
  /** The plan as Kaze has it now; undefined once it is deleted. */
  latest?: CleanupPlan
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
  const [isAskingToClose, setIsAskingToClose] = useState(false)

  // What the form holds, to tell whether it was changed since it opened.
  const filledIn = JSON.stringify([
    name,
    scope,
    frequency,
    weekday,
    clock,
    containers,
    images,
    isAllImages,
    buildCache,
    isNetworks,
    channelIds,
    isEnabled,
  ])
  const [openedWith] = useState(filledIn)
  const isChanged = filledIn !== openedWith
  const isChangedElsewhere =
    plan !== undefined &&
    (latest === undefined || latest.updated_at !== plan.updated_at)

  function close() {
    if (isChanged) {
      setIsAskingToClose(true)
    } else {
      onDone()
    }
  }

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
  const gap = isChangedElsewhere
    ? "Someone else changed this plan. Close the form and open it again."
    : planGapText({
        hasName: name.trim() !== "",
        hasTime: minute !== undefined,
        hasRemoval,
        areDaysValid: [containers, images, buildCache].every(isDaysValid),
      })
  const isComplete = gap === ""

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

      // The update names the plan as it was read, so that it does not
      // undo a change someone else made meanwhile.
      return plan
        ? unwrap(
            api.PUT("/cleanup-plans/{planId}", {
              params: { path: { planId: plan.id } },
              body: { ...body, updated_at: plan.updated_at },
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
    <>
      <Dialog open onOpenChange={(isOpen) => !isOpen && close()}>
        <DialogContent className="max-h-[90dvh] overflow-y-auto">
          <DialogHeader className="pr-10">
            <DialogTitle>{plan ? "Edit plan" : "Add a plan"}</DialogTitle>
            <DialogDescription>
              Each server the plan covers is cleaned up on its own. A server
              that is offline at the time is cleaned up once when it is back.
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

              {isChangedElsewhere ? (
                <Alert>
                  <AlertTitle>
                    {latest
                      ? "Someone else changed this plan"
                      : "This plan was deleted"}
                  </AlertTitle>
                  <AlertDescription>
                    {latest
                      ? "Saving this form would undo their change. Close it and open the plan again to see what they changed."
                      : "Someone else deleted it while this form was open. It can no longer be saved."}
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
                  A number of days of 0 removes everything of that kind. Volumes
                  are never removed, named or not.
                </FieldDescription>
                <div className="flex flex-col gap-4">
                  <RemovalField
                    id="plan-containers"
                    label="Stopped containers"
                    daysLabel="stopped for at least"
                    removal={containers}
                    onChange={setContainers}
                  >
                    <FieldDescription>
                      A container that stopped less than ten minutes ago always
                      stays, even with 0 days: Kaze may have stopped it for a
                      backup.
                    </FieldDescription>
                  </RemovalField>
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
                          Off removes only images without a name. The images of
                          the Compose projects on a server always stay.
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
                      onCheckedChange={(checked) =>
                        setIsNetworks(checked === true)
                      }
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
                  <FieldLegend variant="label">
                    Tell when a run fails
                  </FieldLegend>
                  {channels.length === 0 ? (
                    <FieldDescription>
                      There are no alert channels yet. Runs still show on this
                      page.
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

          <DialogFooter className="items-center">
            {gap ? (
              <p
                id="plan-form-gap"
                className="text-sm text-muted-foreground sm:mr-auto"
              >
                {gap}
              </p>
            ) : null}
            <Button type="button" variant="outline" onClick={close}>
              Cancel
            </Button>
            <Button
              type="submit"
              form="plan-form"
              disabled={save.isPending || !isComplete}
              aria-describedby={gap ? "plan-form-gap" : undefined}
            >
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              {plan ? "Save plan" : "Add plan"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <AlertDialog open={isAskingToClose} onOpenChange={setIsAskingToClose}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Close without saving?</AlertDialogTitle>
            <AlertDialogDescription>
              The changes made in this form are lost.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Keep editing</AlertDialogCancel>
            <AlertDialogAction variant="destructive" onClick={onDone}>
              Close without saving
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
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

  const [isOld, setIsOld] = useState(false)

  const servers = preview.data?.servers ?? []
  // A run goes only to the servers whose preview was seen.
  const answered = servers.filter((server) => !server.error)
  const leftOut = servers.filter((server) => server.error)
  const total = answered.reduce((sum, server) => sum + server.max_size, 0)

  const run = useMutation({
    mutationFn: (looked: CleanupPreviews) =>
      unwrap(
        api.POST("/cleanup-plans/{planId}/run", {
          params: { path: { planId: plan.id } },
          body: {
            plan_updated_at: looked.plan_updated_at,
            server_ids: answered.map((server) => server.server_id),
          },
        })
      ),
    onSuccess: async (started) => {
      const missed = started.left_out.length

      toast.success(startedText(plan.name, started), {
        description:
          missed > 0
            ? `${missed === 1 ? "1 server was" : `${missed} servers were`} left out: ${started.left_out
                .map(
                  (item) => `${item.server_name ?? "a server"} (${item.reason})`
                )
                .join(", ")}`
            : undefined,
      })
      onDone()
      await queryClient.invalidateQueries({ queryKey: ["cleanup", "runs"] })
    },
  })

  function refresh() {
    setIsOld(false)
    run.reset()
    void preview.refetch()
  }

  function cleanUpNow() {
    if (!preview.data) {
      return
    }

    // What the servers hold changes: an old preview is looked at again.
    if (isPreviewOld(preview.data.looked_at, Date.now())) {
      setIsOld(true)

      return
    }

    run.mutate(preview.data)
  }

  return (
    <DialogContent className="max-h-[90dvh] overflow-y-auto">
      <DialogHeader className="pr-10">
        <DialogTitle>Preview of {plan.name}</DialogTitle>
        <DialogDescription>
          What the plan would remove now. Nothing is removed until it runs.
        </DialogDescription>
      </DialogHeader>

      <div aria-live="polite" className="flex flex-col gap-4">
        {preview.isPending || preview.isRefetching ? (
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
            <div className="flex flex-wrap items-center justify-between gap-2">
              <p className="text-sm font-medium">
                {answered.length === 0
                  ? "No server answered"
                  : `Up to ${formatBytes(total)} on ${
                      answered.length === 1
                        ? "1 server"
                        : `${answered.length} servers`
                    }`}
              </p>
              <p className="flex items-center gap-2 text-sm text-muted-foreground">
                <span title={dateTime(preview.data.looked_at)}>
                  Looked at {clockOf(preview.data.looked_at)}
                </span>
                <Button variant="outline" size="sm" onClick={refresh}>
                  Refresh
                </Button>
              </p>
            </div>
            {servers.map((server) => (
              <ServerPreview key={server.server_id} preview={server} />
            ))}
            {leftOut.length > 0 && answered.length > 0 ? (
              <p className="text-sm text-muted-foreground">
                Clean up now leaves out{" "}
                {leftOut.map((server) => server.server_name).join(", ")}: the
                preview could not show what it would remove there.
              </p>
            ) : null}
          </>
        )}

        {isOld ? (
          <Alert>
            <AlertTitle>This preview is more than five minutes old</AlertTitle>
            <AlertDescription>
              What the servers hold may have changed. Refresh it, check it, then
              clean up.
            </AlertDescription>
          </Alert>
        ) : null}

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
          disabled={
            !preview.isSuccess ||
            preview.isRefetching ||
            answered.length === 0 ||
            isOld ||
            run.isPending
          }
          onClick={cleanUpNow}
        >
          {run.isPending ? <Spinner data-icon="inline-start" /> : null}
          Clean up now
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

/** "14:05" for a time today, in the browser's time zone. */
function clockOf(value: string): string {
  return new Date(value).toLocaleTimeString(undefined, {
    hour: "2-digit",
    minute: "2-digit",
  })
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

  const plans = useQuery(cleanupPlansQuery)
  const list = runs.data?.pages.flat() ?? []
  const managed = new Set(
    (plans.data?.plans ?? [])
      .filter((plan) => plan.can_manage)
      .map((plan) => plan.id)
  )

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
                list.map((run) => (
                  <RunRow
                    key={run.id}
                    run={run}
                    canCancel={
                      !run.started_at &&
                      run.plan_id !== undefined &&
                      managed.has(run.plan_id)
                    }
                  />
                ))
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

function RunRow({ run, canCancel }: { run: CleanupRun; canCancel: boolean }) {
  const queryClient = useQueryClient()
  const when = run.ended_at ?? run.started_at ?? run.requested_at
  const hasProblem = run.error !== undefined || run.failures.length > 0
  const removedKinds = [
    { label: "Containers", names: run.removed.containers },
    { label: "Images", names: run.removed.images },
    { label: "Networks", names: run.removed.networks },
  ].filter((kind) => kind.names.length > 0)

  const cancel = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/cleanup-runs/{runId}", {
          params: { path: { runId: run.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(`The run on ${run.server_name} was cancelled`)
      await queryClient.invalidateQueries({ queryKey: ["cleanup", "runs"] })
    },
    onError: (error) => {
      toast.error(`The run on ${run.server_name} was not cancelled`, {
        description: messageOf(error),
      })
    },
  })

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
        <span className="flex flex-wrap items-center gap-2">
          {isBusy(run) && run.started_at ? <Spinner /> : null}
          {runText(run)}
          {canCancel ? (
            <Button
              variant="outline"
              size="sm"
              disabled={cancel.isPending}
              onClick={() => cancel.mutate()}
            >
              Cancel
              <span className="sr-only"> the run on {run.server_name}</span>
            </Button>
          ) : null}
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
        {removedKinds.length > 0 ? (
          <details className="mt-1 text-sm">
            <summary className="cursor-pointer text-muted-foreground underline-offset-4 hover:underline">
              What it removed
            </summary>
            <dl className="mt-1 grid gap-1">
              {removedKinds.map((kind) => (
                <div key={kind.label}>
                  <dt className="text-muted-foreground">
                    {kind.label} ({kind.names.length})
                  </dt>
                  <dd className="font-mono text-xs break-all">
                    {kind.names.join(", ")}
                  </dd>
                </div>
              ))}
            </dl>
          </details>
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
