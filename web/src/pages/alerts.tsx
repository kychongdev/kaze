import { useRef, useState, type FormEvent } from "react"
import {
  keepPreviousData,
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import { PlusIcon } from "lucide-react"
import { toast } from "sonner"

import {
  api,
  can,
  messageOf,
  unwrap,
  type AlertChannel,
  type AlertChannelKind,
  type AlertEvent,
  type AlertRule,
  type AlertRuleKind,
  type Group,
  type Me,
  type Server,
  type UptimeCheck,
} from "@/api/client"
import {
  alertChannelsQuery,
  alertRulesQuery,
  groupsQuery,
  meQuery,
  serversQuery,
  uptimeChecksQuery,
} from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows } from "@/components/states"
import { AlertState } from "@/components/status"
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
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"
import { isContainerKind, isUsageKind, measuredText } from "@/lib/alerts"
import { dateTime, timeAgo } from "@/lib/format"
import { usePageTitle } from "@/lib/use-page-title"

export const ALERT_TABS = ["alerts", "rules", "channels"] as const
export type AlertTab = (typeof ALERT_TABS)[number]

/** How many alerts one "load older" adds. */
const PAGE_SIZE = 50

/** How often the list of alerts is fetched again: alerts are checked every 15 seconds. */
const EVENTS_REFRESH_MS = 15_000

const RULE_KINDS: { value: AlertRuleKind; label: string }[] = [
  { value: "offline", label: "Server offline" },
  { value: "cpu", label: "CPU use" },
  { value: "memory", label: "Memory use" },
  { value: "disk", label: "Disk use" },
  { value: "check_down", label: "Uptime check down" },
  { value: "cert_expiring", label: "Certificate runs out" },
  { value: "container_down", label: "Container crashed" },
  { value: "container_restarting", label: "Container keeps restarting" },
  { value: "container_unhealthy", label: "Container unhealthy" },
  { value: "container_memory", label: "Container memory use" },
  { value: "container_cpu", label: "Container CPU use" },
]

/** How long a new rule of a kind waits, in minutes, before it fires. */
const DEFAULT_MINUTES: Partial<Record<AlertRuleKind, string>> = {
  container_down: "1",
  container_restarting: "10",
  container_unhealthy: "2",
  container_memory: "5",
  container_cpu: "5",
}

/** Which containers of one server a container rule covers. */
type ContainerTarget = "all" | "container" | "project"

const CONTAINER_TARGETS: { value: ContainerTarget; label: string }[] = [
  { value: "all", label: "Every container" },
  { value: "container", label: "One container" },
  { value: "project", label: "One Compose project" },
]

/** A new rule the form starts from, such as the suggestion of an empty list. */
interface RulePreset {
  name: string
  kind: AlertRuleKind
}

const CRASH_PRESET: RulePreset = {
  name: "Container crashed",
  kind: "container_down",
}

/** Whether rules of a kind watch uptime checks rather than servers. */
function isCheckKind(kind: AlertRuleKind): boolean {
  return kind === "check_down" || kind === "cert_expiring"
}

const CHANNEL_KINDS: { value: AlertChannelKind; label: string }[] = [
  { value: "webhook", label: "Webhook" },
  { value: "slack", label: "Slack" },
  { value: "discord", label: "Discord" },
  { value: "telegram", label: "Telegram" },
  { value: "email", label: "Email" },
]

function kindLabel(kind: AlertChannelKind): string {
  return CHANNEL_KINDS.find((item) => item.value === kind)?.label ?? kind
}

/** "5 minutes", "1 hour", "at once". */
function durationWords(seconds: number): string {
  if (seconds <= 0) {
    return "at once"
  }

  const plural = (count: number, unit: string) =>
    `${count} ${unit}${count === 1 ? "" : "s"}`

  if (seconds % 3600 === 0) {
    return plural(seconds / 3600, "hour")
  }

  if (seconds % 60 === 0) {
    return plural(seconds / 60, "minute")
  }

  return plural(seconds, "second")
}

/** "CPU above 90% for 5 minutes". */
function conditionOf(rule: AlertRule): string {
  const span =
    rule.duration_seconds > 0
      ? ` for ${durationWords(rule.duration_seconds)}`
      : ""

  switch (rule.kind) {
    case "container_down":
      return `Crashed and not running${span}`
    case "container_restarting":
      return `Restarted by itself ${rule.threshold_count} times within ${durationWords(rule.duration_seconds)}`
    case "container_unhealthy":
      return `Unhealthy${span}`
    case "container_memory":
      return `Memory above ${rule.threshold_pct}% of its limit${span}`
    case "container_cpu":
      return `CPU above ${rule.threshold_pct}%${span}`
    case "check_down":
      return `Down${span}`
    case "cert_expiring":
      return `Certificate runs out within ${rule.threshold_days} days`
    case "offline":
      return `Offline${span}`
    case "cpu":
      return `CPU above ${rule.threshold_pct}%${span}`
    case "memory":
      return `Memory above ${rule.threshold_pct}%${span}`
    default:
      return `A disk above ${rule.threshold_pct}%${span}`
  }
}

/** Whether the user may manage rules for every server. */
function managesAll(me: Me): boolean {
  return me.access.superadmin || me.access.all_groups.includes("alert.manage")
}

/**
 * Alerts: what fired, the rules that decide it, and the channels that are
 * told.
 */
export function AlertsPage({ tab }: { tab: AlertTab }) {
  usePageTitle("Alerts")

  const navigate = useNavigate()
  const { data: me } = useSuspenseQuery(meQuery)

  if (!can(me, "alert.view")) {
    return (
      <>
        <PageHeader title="Alerts" />
        <NotAllowed>
          Your account may not see alerts. Ask a superadmin if you need them.
        </NotAllowed>
      </>
    )
  }

  return (
    <>
      <PageHeader
        title="Alerts"
        description="Kaze checks every server every 15 seconds and tells your channels when a rule holds, and again when it stops."
      />

      <Tabs
        value={tab}
        onValueChange={(value) =>
          void navigate({
            to: "/alerts",
            search: { tab: value as AlertTab },
            replace: true,
          })
        }
      >
        <TabsList variant="line" className="mb-2">
          <TabsTrigger value="alerts">Alerts</TabsTrigger>
          <TabsTrigger value="rules">Rules</TabsTrigger>
          <TabsTrigger value="channels">Channels</TabsTrigger>
        </TabsList>

        <TabsContent value="alerts">
          <EventsList />
        </TabsContent>
        <TabsContent value="rules">
          <Rules me={me} />
        </TabsContent>
        <TabsContent value="channels">
          <Channels />
        </TabsContent>
      </Tabs>
    </>
  )
}

/* Alerts that fired */

function EventsList() {
  const [isOpenOnly, setIsOpenOnly] = useState(false)

  const events = useInfiniteQuery({
    queryKey: ["alerts", "events", { isOpenOnly }],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/alert-events", {
          params: {
            query: {
              open: isOpenOnly || undefined,
              before_id: pageParam,
              limit: PAGE_SIZE,
            },
          },
        })
      ),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) =>
      page.length === PAGE_SIZE ? page[page.length - 1].id : undefined,
    refetchInterval: EVENTS_REFRESH_MS,
  })

  const list = events.data?.pages.flat() ?? []

  return (
    <div className="flex flex-col gap-4">
      <Field orientation="horizontal" className="w-fit">
        <Checkbox
          id="alerts-open-only"
          checked={isOpenOnly}
          onCheckedChange={(checked) => setIsOpenOnly(checked === true)}
        />
        <FieldLabel
          htmlFor="alerts-open-only"
          className="font-normal tracking-normal normal-case"
        >
          Only alerts that still hold
        </FieldLabel>
      </Field>

      {events.isError ? (
        <LoadError
          title="The alerts could not be loaded"
          error={events.error}
          onRetry={() => void events.refetch()}
        />
      ) : events.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>
              {isOpenOnly ? "Nothing is wrong right now" : "No alerts yet"}
            </EmptyTitle>
            <EmptyDescription>
              {isOpenOnly
                ? "Every alert that fired has recovered."
                : "An alert shows up here when one of the rules holds for one of your servers."}
            </EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>State</TableHead>
                <TableHead>What</TableHead>
                <TableHead className="hidden @xl/page:table-cell">
                  What happened
                </TableHead>
                <TableHead className="hidden @3xl/page:table-cell">
                  Rule
                </TableHead>
                <TableHead>Started</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {events.isPending ? (
                <LoadingRows columns={5} label="Loading alerts" />
              ) : (
                list.map((event) => <EventRow key={event.id} event={event} />)
              )}
            </TableBody>
          </Table>

          <div className="flex flex-wrap items-center gap-4 text-sm text-muted-foreground">
            {events.hasNextPage ? (
              <Button
                variant="outline"
                disabled={events.isFetchingNextPage}
                onClick={() => void events.fetchNextPage()}
              >
                {events.isFetchingNextPage ? (
                  <Spinner data-icon="inline-start" />
                ) : null}
                Load older alerts
              </Button>
            ) : null}
            {events.isFetchNextPageError ? (
              <p role="alert" className="text-destructive">
                The older alerts could not be loaded. Try again.
              </p>
            ) : null}
          </div>
        </>
      )}
    </div>
  )
}

function EventRow({ event }: { event: AlertEvent }) {
  const message = event.message.charAt(0).toUpperCase() + event.message.slice(1)

  return (
    <TableRow>
      <TableCell className="align-top">
        <AlertState event={event} />
      </TableCell>
      <TableCell className="align-top font-medium whitespace-normal">
        {event.container_name && event.server_id ? (
          <>
            <Link
              to="/servers/$serverId/containers/$containerId"
              params={{
                serverId: event.server_id,
                containerId: event.container_name,
              }}
              search={{}}
              className="underline-offset-4 hover:underline"
            >
              {event.container_name}
            </Link>
            <span className="font-normal text-muted-foreground">
              {" "}
              on {event.server_name}
            </span>
          </>
        ) : event.check_id ? (
          <Link
            to="/uptime/$checkId"
            params={{ checkId: event.check_id }}
            className="underline-offset-4 hover:underline"
          >
            {event.check_name}
          </Link>
        ) : event.server_id ? (
          <Link
            to="/servers/$serverId"
            params={{ serverId: event.server_id }}
            className="underline-offset-4 hover:underline"
          >
            {event.server_name}
          </Link>
        ) : (
          (event.server_name ?? event.check_name)
        )}
        {/* On a narrow page the message goes under the server. */}
        <div className="mt-1 font-normal whitespace-normal text-muted-foreground @xl/page:hidden">
          <p>{message}</p>
          <EventNotes event={event} />
        </div>
      </TableCell>
      <TableCell className="hidden align-top whitespace-normal @xl/page:table-cell">
        {message}
        <EventNotes event={event} />
      </TableCell>
      <TableCell className="hidden align-top text-muted-foreground @3xl/page:table-cell">
        {event.rule_name}
      </TableCell>
      <TableCell className="align-top text-muted-foreground">
        <time dateTime={event.started_at} title={dateTime(event.started_at)}>
          {timeAgo(event.started_at)}
        </time>
        {event.resolved_at ? (
          <p className="text-xs">
            {lastedWords(event.started_at, event.resolved_at)}
          </p>
        ) : null}
      </TableCell>
    </TableRow>
  )
}

/** What else is worth knowing about an alert. */
function EventNotes({ event }: { event: AlertEvent }) {
  return (
    <>
      {event.resolution === "rule_changed" ? (
        <p className="text-muted-foreground">
          Closed because its rule was changed or deleted.
        </p>
      ) : null}
      {event.delivery_error ? (
        <p className="text-destructive">
          Not every channel was told: {event.delivery_error}
        </p>
      ) : null}
    </>
  )
}

/** "for 5 minutes", "for less than a minute". */
function lastedWords(from: string, to: string): string {
  const minutes = Math.round((Date.parse(to) - Date.parse(from)) / 60_000)

  return minutes < 1
    ? "for less than a minute"
    : `for ${durationWords(minutes * 60)}`
}

/* Rules */

type RuleTask =
  | { kind: "create"; preset?: RulePreset }
  | { kind: "edit"; rule: AlertRule }
  | { kind: "delete"; rule: AlertRule }

function Rules({ me }: { me: Me }) {
  const rules = useQuery(alertRulesQuery)
  const channels = useQuery(alertChannelsQuery)
  const groups = useQuery(groupsQuery)
  // Someone who may not see servers or checks still sees the rules,
  // without names.
  const servers = useQuery({ ...serversQuery, retry: false })
  const checks = useQuery({ ...uptimeChecksQuery, retry: false })
  const [task, setTask] = useState<RuleTask | null>(null)

  const list = rules.data ?? []
  const canManage = can(me, "alert.manage")

  const scopeOf = (rule: AlertRule) => {
    if (rule.server_id) {
      const server = servers.data?.find((item) => item.id === rule.server_id)
      const serverName = server ? server.name : "One server"

      if (rule.container_name) {
        return `${rule.container_name} on ${serverName}`
      }

      if (rule.project) {
        return `Project ${rule.project} on ${serverName}`
      }

      return serverName
    }

    if (rule.check_id) {
      const check = checks.data?.find((item) => item.id === rule.check_id)

      return check ? check.name : "One check"
    }

    const things = isCheckKind(rule.kind) ? "Checks" : "Servers"

    if (rule.group_id) {
      const group = groups.data?.find((item) => item.id === rule.group_id)

      return group ? `${things} in ${group.name}` : "One group"
    }

    return isCheckKind(rule.kind) ? "Every check" : "Every server"
  }

  const channelNames = (rule: AlertRule) =>
    rule.channel_ids
      .map((id) => channels.data?.channels.find((item) => item.id === id)?.name)
      .filter(Boolean)
      .join(", ")

  // The form starts from the groups and channels: where a new rule may go,
  // and which channel to preselect. Opened before they arrive it would
  // start from nothing, such as "Every server" for a group manager.
  const isFormReady =
    !groups.isPending && !channels.isPending && !checks.isPending
  // The suggestion says what the person can make: a rule for every server,
  // or for the servers of the first group they manage alerts for.
  const presetGroup = groups.data?.find((group) =>
    can(me, "alert.manage", group.id)
  )
  const presetLabel =
    managesAll(me) || !presetGroup
      ? "Tell me when a container crashes on any server"
      : `Tell me when a container crashes on a server in ${presetGroup.name}`

  const addButton = canManage ? (
    <Button disabled={!isFormReady} onClick={() => setTask({ kind: "create" })}>
      {isFormReady ? (
        <PlusIcon data-icon="inline-start" />
      ) : (
        <Spinner data-icon="inline-start" />
      )}
      Add rule
    </Button>
  ) : null

  return (
    <div className="flex flex-col gap-4">
      {list.length > 0 && addButton ? (
        <div className="flex justify-end">{addButton}</div>
      ) : null}

      {rules.isError ? (
        <LoadError
          title="The rules could not be loaded"
          error={rules.error}
          onRetry={() => void rules.refetch()}
        />
      ) : rules.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No rules yet</EmptyTitle>
            <EmptyDescription>
              A rule says what counts as a problem, such as a server that is
              offline for 2 minutes or a disk above 90%, and which channels are
              told.
            </EmptyDescription>
          </EmptyHeader>
          {addButton ? (
            <EmptyContent className="flex flex-col items-center gap-3">
              {addButton}
              <Button
                variant="outline"
                disabled={!isFormReady}
                className="h-auto py-2 whitespace-normal"
                onClick={() =>
                  setTask({ kind: "create", preset: CRASH_PRESET })
                }
              >
                {presetLabel}
              </Button>
            </EmptyContent>
          ) : null}
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead className="hidden @xl/page:table-cell">When</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Applies to
              </TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Tells
              </TableHead>
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rules.isPending ? (
              <LoadingRows columns={5} label="Loading rules" />
            ) : (
              list.map((rule) => (
                <TableRow key={rule.id}>
                  <TableCell className="font-medium whitespace-normal">
                    {rule.name}
                    {rule.is_enabled ? null : (
                      <span className="ml-2 text-xs font-normal text-muted-foreground">
                        Off
                      </span>
                    )}
                    <p className="font-normal text-muted-foreground @xl/page:hidden">
                      {conditionOf(rule)}. {scopeOf(rule)}.
                    </p>
                  </TableCell>
                  <TableCell className="hidden whitespace-normal @xl/page:table-cell">
                    {conditionOf(rule)}
                  </TableCell>
                  <TableCell className="hidden text-muted-foreground @xl/page:table-cell">
                    {scopeOf(rule)}
                  </TableCell>
                  <TableCell className="hidden whitespace-normal text-muted-foreground @3xl/page:table-cell">
                    {/* "Nobody" only once the channels are known. */}
                    {channels.isPending ? (
                      <span className="sr-only">Loading</span>
                    ) : (
                      channelNames(rule) || "Nobody"
                    )}
                  </TableCell>
                  <TableCell className="w-px py-1">
                    {rule.can_manage ? (
                      <div className="flex justify-end gap-1">
                        <Button
                          variant="ghost"
                          size="sm"
                          disabled={!isFormReady}
                          onClick={() => setTask({ kind: "edit", rule })}
                        >
                          Edit<span className="sr-only"> {rule.name}</span>
                        </Button>
                        <Button
                          variant="ghost"
                          size="sm"
                          onClick={() => setTask({ kind: "delete", rule })}
                        >
                          Delete<span className="sr-only"> {rule.name}</span>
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
          <RuleForm
            key={task.kind === "edit" ? task.rule.id : "new"}
            me={me}
            rule={task.kind === "edit" ? task.rule : undefined}
            preset={task.kind === "create" ? task.preset : undefined}
            groups={groups.data ?? []}
            servers={servers.data ?? []}
            checks={checks.data ?? []}
            channels={channels.data?.channels ?? []}
            onDone={() => setTask(null)}
          />
        ) : null}
      </Dialog>

      <AlertDialog
        open={task?.kind === "delete"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "delete" ? (
          <DeleteRule rule={task.rule} onDone={() => setTask(null)} />
        ) : null}
      </AlertDialog>
    </div>
  )
}

/** The value of the "applies to" select: every server, a group or a server. */
const EVERYWHERE = "all"

function scopeValue(rule?: AlertRule): string {
  if (rule?.server_id) {
    return `server:${rule.server_id}`
  }

  if (rule?.check_id) {
    return `check:${rule.check_id}`
  }

  if (rule?.group_id) {
    return `group:${rule.group_id}`
  }

  return EVERYWHERE
}

function RuleForm({
  me,
  rule,
  preset,
  groups,
  servers,
  checks,
  channels,
  onDone,
}: {
  me: Me
  rule?: AlertRule
  preset?: RulePreset
  groups: Group[]
  servers: Server[]
  checks: UptimeCheck[]
  channels: AlertChannel[]
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const [name, setName] = useState(rule?.name ?? preset?.name ?? "")
  const [kind, setKind] = useState<AlertRuleKind>(
    rule?.kind ?? preset?.kind ?? "offline"
  )
  const [count, setCount] = useState(String(rule?.threshold_count ?? 3))
  const [target, setTarget] = useState<ContainerTarget>(
    rule?.container_name ? "container" : rule?.project ? "project" : "all"
  )
  const [targetName, setTargetName] = useState(
    rule?.container_name ?? rule?.project ?? ""
  )
  // The name the count is asked for: it follows the typed one once typing
  // pauses, so the count is not asked for at every key.
  const [countedName, setCountedName] = useState(targetName.trim())
  const countTimer = useRef<ReturnType<typeof setTimeout>>(undefined)

  function changeTargetName(next: string) {
    setTargetName(next)
    clearTimeout(countTimer.current)
    countTimer.current = setTimeout(() => setCountedName(next.trim()), 400)
  }
  const [threshold, setThreshold] = useState(
    rule?.threshold_pct === undefined ? "90" : String(rule.threshold_pct)
  )
  const [days, setDays] = useState(String(rule?.threshold_days ?? 14))
  const [minutes, setMinutes] = useState(
    rule
      ? String(rule.duration_seconds / 60)
      : ((preset && DEFAULT_MINUTES[preset.kind]) ?? "2")
  )
  const [scope, setScope] = useState(() => {
    const value = scopeValue(rule)

    // A new rule starts where the user may make one.
    if (!rule && value === EVERYWHERE && !managesAll(me)) {
      const group = groups.find((item) => can(me, "alert.manage", item.id))

      return group ? `group:${group.id}` : value
    }

    return value
  })
  const [channelIds, setChannelIds] = useState<string[]>(
    rule?.channel_ids ?? (channels.length === 1 ? [channels[0].id] : [])
  )
  const [isEnabled, setIsEnabled] = useState(rule?.is_enabled ?? true)

  const isMetric =
    kind === "cpu" || kind === "memory" || kind === "disk" || isUsageKind(kind)
  const isCheck = isCheckKind(kind)
  const isContainer = isContainerKind(kind)
  // A container or a project is named on one server.
  const isOneServer = scope.startsWith("server:")
  const isNamed = isContainer && isOneServer && target !== "all"
  const allowedGroups = groups.filter((group) =>
    can(me, "alert.manage", group.id)
  )
  const things = isCheck ? "check" : "server"
  const scopeItems = [
    ...(managesAll(me) || scope === EVERYWHERE
      ? [{ value: EVERYWHERE, label: `Every ${things}` }]
      : []),
    ...allowedGroups.map((group) => ({
      value: `group:${group.id}`,
      label: `${isCheck ? "Checks" : "Servers"} in ${group.name}`,
    })),
    ...(isCheck
      ? checks
          .filter((check) => can(me, "alert.manage", check.group_id))
          .map((check) => ({ value: `check:${check.id}`, label: check.name }))
      : servers
          .filter((server) => can(me, "alert.manage", server.group_id))
          .map((server) => ({
            value: `server:${server.id}`,
            label: server.name,
          }))),
  ]

  // A server rule cannot cover a check, nor the other way round: a scope of
  // the other family goes back to the first one allowed.
  function changeKind(next: AlertRuleKind) {
    setKind(next)

    if (isCheckKind(next) !== isCheck && /^(server|check):/.test(scope)) {
      const group = allowedGroups[0]

      setScope(managesAll(me) || !group ? EVERYWHERE : `group:${group.id}`)
    }

    if (isCheckKind(next) && !isCheck) {
      setMinutes("0")
    }

    const minutesOf = DEFAULT_MINUTES[next]
    if (!rule && minutesOf) {
      setMinutes(minutesOf)
    }
  }

  const save = useMutation({
    mutationFn: () => {
      const [scopeKind, scopeId] = scope.split(":")
      const body = {
        name: name.trim(),
        kind,
        threshold_pct: isMetric ? Number(threshold) : undefined,
        threshold_days: kind === "cert_expiring" ? Number(days) : undefined,
        threshold_count:
          kind === "container_restarting" ? Number(count) : undefined,
        container_name:
          isNamed && target === "container" ? targetName.trim() : undefined,
        project:
          isNamed && target === "project" ? targetName.trim() : undefined,
        duration_seconds:
          kind === "cert_expiring" ? 0 : Math.round(Number(minutes) * 60),
        group_id: scopeKind === "group" ? scopeId : undefined,
        server_id: scopeKind === "server" ? scopeId : undefined,
        check_id: scopeKind === "check" ? scopeId : undefined,
        is_enabled: isEnabled,
        channel_ids: channelIds,
      }

      return rule
        ? unwrap(
            api.PUT("/alert-rules/{ruleId}", {
              params: { path: { ruleId: rule.id } },
              body,
            })
          )
        : unwrap(api.POST("/alert-rules", { body }))
    },
    onSuccess: async (saved) => {
      toast.success(rule ? `${saved.name} saved` : `${saved.name} created`)
      await queryClient.invalidateQueries({ queryKey: ["alerts"] })
      onDone()
    },
  })

  // The same limits the server keeps, so the button says it before a
  // round trip does.
  const minMinutes =
    kind === "offline" || kind === "container_restarting" ? 1 : 0
  const isMinutesValid =
    kind === "cert_expiring" ||
    (minutes !== "" && Number(minutes) >= minMinutes && Number(minutes) <= 1440)
  // 100% of a container's CPU is one core: it may use several.
  const maxThreshold = kind === "container_cpu" ? 6400 : 100
  const isThresholdValid =
    !isMetric ||
    (threshold !== "" &&
      Number(threshold) > 0 &&
      Number(threshold) <= maxThreshold)
  const isDaysValid =
    kind !== "cert_expiring" ||
    (/^\d+$/.test(days) && Number(days) >= 1 && Number(days) <= 365)
  const isCountValid =
    kind !== "container_restarting" ||
    (/^\d+$/.test(count) && Number(count) >= 2 && Number(count) <= 100)
  const isTargetValid =
    !isNamed || (targetName.trim() !== "" && targetName.length <= 255)
  const isComplete =
    name.trim() !== "" &&
    isMinutesValid &&
    isThresholdValid &&
    isDaysValid &&
    isCountValid &&
    isTargetValid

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
        <DialogTitle>{rule ? "Edit rule" : "Add a rule"}</DialogTitle>
        <DialogDescription>
          {rule
            ? "Alerts this rule has open now are closed when it is saved, without a message. If the problem is still there, it fires again."
            : "The rule fires for each server, container or check it applies to on its own."}
        </DialogDescription>
      </DialogHeader>

      <form id="rule-form" onSubmit={submit} noValidate>
        <FieldGroup className="gap-6">
          {save.isError ? (
            <Alert variant="destructive">
              <AlertTitle>The rule was not saved</AlertTitle>
              <AlertDescription>{messageOf(save.error)}</AlertDescription>
            </Alert>
          ) : null}

          <Field>
            <FieldLabel htmlFor="rule-name">Name</FieldLabel>
            <Input
              id="rule-name"
              autoFocus
              autoComplete="off"
              maxLength={100}
              placeholder="Production down"
              value={name}
              onChange={(event) => setName(event.target.value)}
            />
          </Field>

          <Field>
            <FieldLabel htmlFor="rule-kind">What to watch</FieldLabel>
            <Select
              items={RULE_KINDS}
              value={kind}
              disabled={rule !== undefined}
              onValueChange={(value) => changeKind(value as AlertRuleKind)}
            >
              <SelectTrigger id="rule-kind" className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {RULE_KINDS.map((item) => (
                    <SelectItem key={item.value} value={item.value}>
                      {item.label}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
            {rule ? (
              <FieldDescription>
                This cannot change. Add a new rule to watch something else.
              </FieldDescription>
            ) : null}
          </Field>

          <div className="grid gap-6 sm:grid-cols-2">
            {isMetric ? (
              <Field>
                <FieldLabel htmlFor="rule-threshold">Above (%)</FieldLabel>
                <Input
                  id="rule-threshold"
                  type="number"
                  inputMode="decimal"
                  min={1}
                  max={maxThreshold}
                  value={threshold}
                  aria-invalid={!isThresholdValid || undefined}
                  onChange={(event) => setThreshold(event.target.value)}
                />
                <FieldDescription>
                  From 1 to {maxThreshold}.
                  {kind === "disk" ? " The fullest disk counts." : ""}
                  {kind === "container_memory"
                    ? " Of its memory limit, or of the server's memory when it has none."
                    : ""}
                  {kind === "container_cpu"
                    ? " 100 is one core, so 200 is two, or 100 is its CPU limit when it has one."
                    : ""}
                </FieldDescription>
              </Field>
            ) : null}
            {kind === "container_restarting" ? (
              <Field>
                <FieldLabel htmlFor="rule-count">Restarts</FieldLabel>
                <Input
                  id="rule-count"
                  type="number"
                  inputMode="numeric"
                  min={2}
                  max={100}
                  value={count}
                  aria-invalid={!isCountValid || undefined}
                  onChange={(event) => setCount(event.target.value)}
                />
                <FieldDescription>
                  From 2 to 100. Only restarts nobody asked for count.
                </FieldDescription>
              </Field>
            ) : null}
            {kind === "cert_expiring" ? (
              <Field>
                <FieldLabel htmlFor="rule-days">Within (days)</FieldLabel>
                <Input
                  id="rule-days"
                  type="number"
                  inputMode="numeric"
                  min={1}
                  max={365}
                  value={days}
                  aria-invalid={!isDaysValid || undefined}
                  onChange={(event) => setDays(event.target.value)}
                />
                <FieldDescription>
                  From 1 to 365. Checks of https addresses read the certificate
                  at every call.
                </FieldDescription>
              </Field>
            ) : (
              <Field>
                <FieldLabel htmlFor="rule-minutes">
                  {kind === "container_restarting"
                    ? "Within (minutes)"
                    : "For (minutes)"}
                </FieldLabel>
                <Input
                  id="rule-minutes"
                  type="number"
                  inputMode="decimal"
                  min={minMinutes}
                  max={1440}
                  value={minutes}
                  aria-invalid={!isMinutesValid || undefined}
                  onChange={(event) => setMinutes(event.target.value)}
                />
                <FieldDescription>
                  {kind === "offline"
                    ? "From 1 to 1440 (a day). A restart should not wake anyone."
                    : kind === "container_down"
                      ? "How long it stays down. A stop that someone asked for, and an exit with code 0, never count. A crash that its restart policy undoes at once is caught by a restart rule, not this one."
                      : kind === "container_restarting"
                        ? "The restarts are counted over this time. From 1 to 1440."
                        : kind === "check_down"
                          ? "0 tells at once. The check itself already waits for failures in a row."
                          : "0 fires at the first check that sees it. At most 1440 (a day)."}
                </FieldDescription>
              </Field>
            )}
          </div>

          <Field>
            <FieldLabel htmlFor="rule-scope">Applies to</FieldLabel>
            <Select
              items={scopeItems}
              value={scope}
              onValueChange={(value) => setScope(value as string)}
            >
              <SelectTrigger id="rule-scope" className="w-full">
                <SelectValue placeholder={`Choose ${things}s`} />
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
              A rule for a group also covers {things}s added to it later.
            </FieldDescription>
          </Field>

          {isContainer && isOneServer ? (
            <div className="grid gap-6 sm:grid-cols-2">
              <Field>
                <FieldLabel htmlFor="rule-target">Containers</FieldLabel>
                <Select
                  items={CONTAINER_TARGETS}
                  value={target}
                  onValueChange={(value) => {
                    setTarget(value as ContainerTarget)
                    changeTargetName("")
                  }}
                >
                  <SelectTrigger id="rule-target" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      {CONTAINER_TARGETS.map((item) => (
                        <SelectItem key={item.value} value={item.value}>
                          {item.label}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
              </Field>
              {target !== "all" ? (
                <Field>
                  <FieldLabel htmlFor="rule-target-name">
                    {target === "container" ? "Container name" : "Project name"}
                  </FieldLabel>
                  <Input
                    id="rule-target-name"
                    autoComplete="off"
                    maxLength={255}
                    placeholder={target === "container" ? "web" : "shop"}
                    value={targetName}
                    aria-invalid={!isTargetValid || undefined}
                    onChange={(event) => changeTargetName(event.target.value)}
                  />
                </Field>
              ) : null}
            </div>
          ) : null}

          {isContainer && !isOneServer ? (
            <FieldDescription>
              To name one container or Compose project, choose its server under
              Applies to.
            </FieldDescription>
          ) : null}

          {isContainer ? (
            <MeasuredCount
              scope={scope}
              isReading={isUsageKind(kind)}
              containerName={
                isNamed && target === "container" ? countedName : undefined
              }
              project={
                isNamed && target === "project" ? countedName : undefined
              }
            />
          ) : null}

          {isContainer ? (
            <FieldDescription>
              Every container is watched unless it is switched off on its own
              page or its Compose project&apos;s page.
            </FieldDescription>
          ) : null}

          <FieldSet>
            <FieldLegend variant="label">Tell</FieldLegend>
            {channels.length === 0 ? (
              <FieldDescription>
                There are no channels yet. The rule still shows its alerts on
                this page; add a channel to be told.
              </FieldDescription>
            ) : (
              <FieldGroup data-slot="checkbox-group" className="gap-3">
                {channels.map((channel) => (
                  <Field key={channel.id} orientation="horizontal">
                    <Checkbox
                      id={`rule-channel-${channel.id}`}
                      checked={channelIds.includes(channel.id)}
                      onCheckedChange={(checked) =>
                        toggleChannel(channel.id, checked === true)
                      }
                    />
                    <FieldLabel
                      htmlFor={`rule-channel-${channel.id}`}
                      className="font-normal tracking-normal normal-case"
                    >
                      {channel.name}
                      <span className="text-muted-foreground">
                        {kindLabel(channel.kind)}
                      </span>
                    </FieldLabel>
                  </Field>
                ))}
              </FieldGroup>
            )}
          </FieldSet>

          <Field orientation="horizontal">
            <Checkbox
              id="rule-enabled"
              checked={isEnabled}
              onCheckedChange={(checked) => setIsEnabled(checked === true)}
            />
            <FieldContent className="gap-0.5">
              <FieldLabel
                htmlFor="rule-enabled"
                className="font-normal tracking-normal normal-case"
              >
                On
              </FieldLabel>
              <FieldDescription>
                A rule that is off is kept but not checked.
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
          form="rule-form"
          disabled={save.isPending || !isComplete}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {rule ? "Save rule" : "Add rule"}
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

/** How many running containers a container rule with these settings covers now. */
function MeasuredCount({
  scope,
  isReading,
  containerName,
  project,
}: {
  scope: string
  isReading: boolean
  containerName?: string
  project?: string
}) {
  const [scopeKind, scopeId] = scope.split(":")
  const query = {
    server_id: scopeKind === "server" ? scopeId : undefined,
    group_id: scopeKind === "group" ? scopeId : undefined,
    container_name: containerName || undefined,
    project: project || undefined,
  }

  const count = useQuery({
    queryKey: ["alerts", "container-count", query],
    queryFn: () =>
      unwrap(api.GET("/alert-rules/container-count", { params: { query } })),
    // The last count stays while the next one loads.
    placeholderData: keepPreviousData,
  })

  if (count.isError) {
    return (
      <p className="text-sm text-muted-foreground">
        How many containers the rule covers could not be read.
      </p>
    )
  }

  if (!count.data) {
    return null
  }

  return (
    <p className="text-sm text-muted-foreground">
      {measuredText(
        count.data.containers,
        count.data.servers_unknown,
        isReading
      )}
    </p>
  )
}

function DeleteRule({ rule, onDone }: { rule: AlertRule; onDone: () => void }) {
  const queryClient = useQueryClient()

  const remove = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/alert-rules/{ruleId}", {
          params: { path: { ruleId: rule.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(`${rule.name} deleted`)
      onDone()
      await queryClient.invalidateQueries({ queryKey: ["alerts"] })
    },
    onError: (error) => {
      toast.error(`${rule.name} was not deleted`, {
        description: messageOf(error),
      })
      onDone()
    },
  })

  return (
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>Delete {rule.name}?</AlertDialogTitle>
        <AlertDialogDescription>
          Its open alerts are closed without a message. The alerts it fired stay
          in the list.
        </AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel>Keep it</AlertDialogCancel>
        <AlertDialogAction
          variant="destructive"
          disabled={remove.isPending}
          onClick={() => remove.mutate()}
        >
          Delete rule
        </AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  )
}

/* Channels */

type ChannelTask =
  | { kind: "create" }
  | { kind: "edit"; channel: AlertChannel }
  | { kind: "delete"; channel: AlertChannel }

function Channels() {
  const channels = useQuery(alertChannelsQuery)
  const [task, setTask] = useState<ChannelTask | null>(null)

  const list = channels.data?.channels ?? []
  const canManage = channels.data?.can_manage ?? false
  const isEmailEnabled = channels.data?.email_enabled ?? false

  const addButton = canManage ? (
    <Button onClick={() => setTask({ kind: "create" })}>
      <PlusIcon data-icon="inline-start" />
      Add channel
    </Button>
  ) : null

  return (
    <div className="flex flex-col gap-4">
      {list.length > 0 && addButton ? (
        <div className="flex justify-end">{addButton}</div>
      ) : null}

      {channels.isError ? (
        <LoadError
          title="The channels could not be loaded"
          error={channels.error}
          onRetry={() => void channels.refetch()}
        />
      ) : channels.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No channels yet</EmptyTitle>
            <EmptyDescription>
              A channel is where alerts are sent: a Slack or Discord webhook, a
              Telegram chat, email, or any address that takes JSON.
              {canManage
                ? ""
                : " Channels are managed by people who manage alerts for every group."}
            </EmptyDescription>
          </EmptyHeader>
          {addButton ? <EmptyContent>{addButton}</EmptyContent> : null}
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead>Kind</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Sends to
              </TableHead>
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {channels.isPending ? (
              <LoadingRows columns={4} label="Loading channels" />
            ) : (
              list.map((channel) => (
                <TableRow key={channel.id}>
                  <TableCell className="font-medium">{channel.name}</TableCell>
                  <TableCell className="text-muted-foreground">
                    {kindLabel(channel.kind)}
                  </TableCell>
                  <TableCell className="hidden max-w-xs truncate text-muted-foreground @xl/page:table-cell">
                    {channel.target}
                  </TableCell>
                  <TableCell className="w-px py-1">
                    {canManage ? (
                      <div className="flex flex-col items-end gap-1 @xl/page:flex-row @xl/page:items-center @xl/page:justify-end">
                        <TestChannelButton channel={channel} />
                        {/* Kaze cannot check an email channel without a
                            mail server, so every change to one is refused. */}
                        <Button
                          variant="ghost"
                          size="sm"
                          disabled={channel.kind === "email" && !isEmailEnabled}
                          title={
                            channel.kind === "email" && !isEmailEnabled
                              ? "Email is off, so email channels cannot be changed"
                              : undefined
                          }
                          onClick={() => setTask({ kind: "edit", channel })}
                        >
                          Edit<span className="sr-only"> {channel.name}</span>
                        </Button>
                        <Button
                          variant="ghost"
                          size="sm"
                          onClick={() => setTask({ kind: "delete", channel })}
                        >
                          Delete
                          <span className="sr-only"> {channel.name}</span>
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

      {canManage && !isEmailEnabled ? (
        <p className="text-sm text-muted-foreground">
          Email is off: Kaze was started without a mail server, so email
          channels send nothing and cannot be changed. Set KAZE_SMTP_HOST and
          KAZE_SMTP_FROM to send alerts by email.
        </p>
      ) : null}

      <Dialog
        open={task?.kind === "create" || task?.kind === "edit"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "create" || task?.kind === "edit" ? (
          <ChannelForm
            key={task.kind === "edit" ? task.channel.id : "new"}
            channel={task.kind === "edit" ? task.channel : undefined}
            isEmailEnabled={isEmailEnabled}
            onDone={() => setTask(null)}
          />
        ) : null}
      </Dialog>

      <AlertDialog
        open={task?.kind === "delete"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "delete" ? (
          <DeleteChannel channel={task.channel} onDone={() => setTask(null)} />
        ) : null}
      </AlertDialog>
    </div>
  )
}

/** Addresses typed one per line, or separated by commas. */
function addressesOf(text: string): string[] {
  return text
    .split(/[\n,]/)
    .map((address) => address.trim())
    .filter(Boolean)
}

/**
 * Sends a test message to one channel. Each row has its own request, so
 * testing one channel never re-enables the button of another that is still
 * sending.
 */
function TestChannelButton({ channel }: { channel: AlertChannel }) {
  const test = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/alert-channels/{channelId}/test", {
          params: { path: { channelId: channel.id } },
        })
      ),
    onSuccess: () => toast.success(`A test message went to ${channel.name}`),
    onError: (error) =>
      toast.error(`${channel.name} did not get the test`, {
        description: messageOf(error),
      }),
  })

  return (
    <Button
      variant="ghost"
      size="sm"
      disabled={test.isPending}
      onClick={() => test.mutate()}
    >
      {test.isPending ? <Spinner data-icon="inline-start" /> : null}
      Test<span className="sr-only"> {channel.name}</span>
    </Button>
  )
}

function ChannelForm({
  channel,
  isEmailEnabled,
  onDone,
}: {
  channel?: AlertChannel
  isEmailEnabled: boolean
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const kinds = CHANNEL_KINDS.filter(
    (item) =>
      item.value !== "email" || isEmailEnabled || channel?.kind === "email"
  )

  const [name, setName] = useState(channel?.name ?? "")
  const [kind, setKind] = useState<AlertChannelKind>(channel?.kind ?? "webhook")
  const [url, setURL] = useState("")
  const [botToken, setBotToken] = useState("")
  const [chatId, setChatId] = useState(
    channel?.kind === "telegram" ? channel.target.replace(/^chat /, "") : ""
  )
  const [addresses, setAddresses] = useState(
    channel?.kind === "email" ? channel.target.split(", ").join("\n") : ""
  )

  const isWebhook = kind === "webhook" || kind === "slack" || kind === "discord"

  const save = useMutation({
    mutationFn: () => {
      if (channel) {
        // Empty secret fields keep what is stored.
        return unwrap(
          api.PATCH("/alert-channels/{channelId}", {
            params: { path: { channelId: channel.id } },
            body: {
              name: name.trim(),
              url: isWebhook && url.trim() ? url.trim() : undefined,
              bot_token:
                kind === "telegram" && botToken.trim()
                  ? botToken.trim()
                  : undefined,
              chat_id: kind === "telegram" ? chatId.trim() : undefined,
              addresses: kind === "email" ? addressesOf(addresses) : undefined,
            },
          })
        )
      }

      return unwrap(
        api.POST("/alert-channels", {
          body: {
            name: name.trim(),
            kind,
            url: isWebhook ? url.trim() : undefined,
            bot_token: kind === "telegram" ? botToken.trim() : undefined,
            chat_id: kind === "telegram" ? chatId.trim() : undefined,
            addresses: kind === "email" ? addressesOf(addresses) : undefined,
          },
        })
      )
    },
    onSuccess: async (saved) => {
      toast.success(
        channel ? `${saved.name} saved` : `${saved.name} added. Try Test.`
      )
      await queryClient.invalidateQueries({ queryKey: ["alerts"] })
      onDone()
    },
  })

  const isComplete =
    name.trim() !== "" &&
    (channel !== undefined ||
      (isWebhook && url.trim() !== "") ||
      (kind === "telegram" && botToken.trim() !== "" && chatId.trim() !== "") ||
      (kind === "email" && addressesOf(addresses).length > 0))

  function submit(event: FormEvent) {
    event.preventDefault()

    if (isComplete) {
      save.mutate()
    }
  }

  const keepNote = channel ? " Leave it empty to keep the one stored." : ""

  return (
    <DialogContent className="max-h-[90dvh] overflow-y-auto">
      <DialogHeader className="pr-10">
        <DialogTitle>{channel ? "Edit channel" : "Add a channel"}</DialogTitle>
        <DialogDescription>
          Webhook addresses and bot tokens are stored encrypted and never shown
          again.
        </DialogDescription>
      </DialogHeader>

      <form id="channel-form" onSubmit={submit} noValidate>
        <FieldGroup className="gap-6">
          {save.isError ? (
            <Alert variant="destructive">
              <AlertTitle>The channel was not saved</AlertTitle>
              <AlertDescription>{messageOf(save.error)}</AlertDescription>
            </Alert>
          ) : null}

          <Field>
            <FieldLabel htmlFor="channel-name">Name</FieldLabel>
            <Input
              id="channel-name"
              autoFocus
              autoComplete="off"
              maxLength={64}
              placeholder="Ops on call"
              value={name}
              onChange={(event) => setName(event.target.value)}
            />
          </Field>

          <Field>
            <FieldLabel htmlFor="channel-kind">Kind</FieldLabel>
            <Select
              items={kinds}
              value={kind}
              disabled={channel !== undefined}
              onValueChange={(value) => setKind(value as AlertChannelKind)}
            >
              <SelectTrigger id="channel-kind" className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {kinds.map((item) => (
                    <SelectItem key={item.value} value={item.value}>
                      {item.label}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
          </Field>

          {isWebhook ? (
            <Field>
              <FieldLabel htmlFor="channel-url">Webhook address</FieldLabel>
              <Input
                id="channel-url"
                type="url"
                autoComplete="off"
                spellCheck={false}
                placeholder={
                  channel
                    ? `Stored, sends to ${channel.target}`
                    : "https://hooks.example.com/…"
                }
                value={url}
                onChange={(event) => setURL(event.target.value)}
              />
              <FieldDescription>
                {kind === "webhook"
                  ? "Kaze posts JSON with the event, rule, server and message."
                  : kind === "slack"
                    ? "A Slack incoming webhook. Mattermost's works too."
                    : "From the channel's settings in Discord: Integrations, Webhooks."}
                {keepNote}
              </FieldDescription>
            </Field>
          ) : null}

          {kind === "telegram" ? (
            <>
              <Field>
                <FieldLabel htmlFor="channel-token">Bot token</FieldLabel>
                <Input
                  id="channel-token"
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  placeholder={channel ? "Stored" : "123456789:AA…"}
                  value={botToken}
                  onChange={(event) => setBotToken(event.target.value)}
                />
                <FieldDescription>From @BotFather.{keepNote}</FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor="channel-chat">Chat ID</FieldLabel>
                <Input
                  id="channel-chat"
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="-1001234567890"
                  value={chatId}
                  onChange={(event) => setChatId(event.target.value)}
                />
                <FieldDescription>
                  A number, or a channel name such as @ops_alerts. Add the bot
                  to the chat first.
                </FieldDescription>
              </Field>
            </>
          ) : null}

          {kind === "email" ? (
            <Field>
              <FieldLabel htmlFor="channel-addresses">
                Email addresses
              </FieldLabel>
              <Textarea
                id="channel-addresses"
                rows={3}
                autoComplete="off"
                spellCheck={false}
                placeholder="ops@example.com"
                value={addresses}
                onChange={(event) => setAddresses(event.target.value)}
              />
              <FieldDescription>One per line, up to 20.</FieldDescription>
            </Field>
          ) : null}
        </FieldGroup>
      </form>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onDone}>
          Cancel
        </Button>
        <Button
          type="submit"
          form="channel-form"
          disabled={save.isPending || !isComplete}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {channel ? "Save channel" : "Add channel"}
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

function DeleteChannel({
  channel,
  onDone,
}: {
  channel: AlertChannel
  onDone: () => void
}) {
  const queryClient = useQueryClient()

  const remove = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/alert-channels/{channelId}", {
          params: { path: { channelId: channel.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(`${channel.name} deleted`)
      onDone()
      await queryClient.invalidateQueries({ queryKey: ["alerts"] })
    },
    onError: (error) => {
      toast.error(`${channel.name} was not deleted`, {
        description: messageOf(error),
      })
      onDone()
    },
  })

  return (
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>Delete {channel.name}?</AlertDialogTitle>
        <AlertDialogDescription>
          Rules that tell this channel stop telling it. Their other channels are
          still told.
        </AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel>Keep it</AlertDialogCancel>
        <AlertDialogAction
          variant="destructive"
          disabled={remove.isPending}
          onClick={() => remove.mutate()}
        >
          Delete channel
        </AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  )
}
