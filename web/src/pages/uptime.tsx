import { useState, type FormEvent } from "react"
import {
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
  type Group,
  type Me,
  type UptimeCheck,
  type UptimeCheckRequest,
  type UptimeCheckUpdate,
} from "@/api/client"
import { groupsQuery, meQuery, uptimeChecksQuery } from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows, RefreshFailed } from "@/components/states"
import { CertState, UptimeState } from "@/components/status"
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
import { timeAgo } from "@/lib/format"
import {
  callsText,
  certOf,
  responseText,
  stateView,
  uptimeText,
} from "@/lib/uptime"
import { usePageTitle } from "@/lib/use-page-title"

type CheckTask =
  | { kind: "create" }
  | { kind: "edit"; check: UptimeCheck }
  | { kind: "delete"; check: UptimeCheck }

/** The intervals a check can run at, in seconds. */
const INTERVALS = [
  { value: "30", label: "Every 30 seconds" },
  { value: "60", label: "Every minute" },
  { value: "120", label: "Every 2 minutes" },
  { value: "300", label: "Every 5 minutes" },
  { value: "600", label: "Every 10 minutes" },
  { value: "1800", label: "Every 30 minutes" },
  { value: "3600", label: "Every hour" },
]

const KINDS = [
  { value: "http", label: "HTTP: call an address" },
  { value: "tcp", label: "TCP: open a connection" },
]

const METHODS = [
  { value: "GET", label: "GET" },
  { value: "HEAD", label: "HEAD" },
]

/**
 * Uptime: the addresses Kaze calls to see that apps answer, with how each
 * did lately.
 */
export function UptimePage() {
  usePageTitle("Uptime")

  const { data: me } = useSuspenseQuery(meQuery)

  // The API lets a user who may manage checks see them too.
  if (!can(me, "check.view") && !can(me, "check.manage")) {
    return (
      <>
        <PageHeader title="Uptime" />
        <NotAllowed>
          Your account may not see uptime checks. Ask a superadmin if you need
          to.
        </NotAllowed>
      </>
    )
  }

  return <Checks me={me} />
}

function Checks({ me }: { me: Me }) {
  const checks = useQuery(uptimeChecksQuery)
  const groups = useQuery(groupsQuery)
  const [task, setTask] = useState<CheckTask | null>(null)

  const list = checks.data ?? []
  const canCreate = can(me, "check.manage")
  const isFormReady = groups.isSuccess

  const addButton = canCreate ? (
    <Button disabled={!isFormReady} onClick={() => setTask({ kind: "create" })}>
      {isFormReady ? (
        <PlusIcon data-icon="inline-start" />
      ) : (
        <Spinner data-icon="inline-start" />
      )}
      Add check
    </Button>
  ) : null

  return (
    <>
      <PageHeader
        title="Uptime"
        description="Kaze calls each address on its interval and says when it stops answering. Alert rules turn that into notifications."
        actions={list.length > 0 ? addButton : null}
      />

      {groups.isError ? (
        <LoadError
          title="The groups could not be loaded, so checks cannot be added or edited"
          error={groups.error}
          onRetry={() => void groups.refetch()}
        />
      ) : null}
      {checks.isRefetchError ? <RefreshFailed error={checks.error} /> : null}

      {checks.isError && !checks.data ? (
        <LoadError
          title="The checks could not be loaded"
          error={checks.error}
          onRetry={() => void checks.refetch()}
        />
      ) : checks.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No checks yet</EmptyTitle>
            <EmptyDescription>
              A check calls a site or opens a connection every minute, and is
              down after two failures in a row. It also watches the site&apos;s
              certificate.
            </EmptyDescription>
          </EmptyHeader>
          {addButton ? <EmptyContent>{addButton}</EmptyContent> : null}
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead>State</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Last day
              </TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Last 30 days
              </TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Response
              </TableHead>
              <TableHead className="hidden @4xl/page:table-cell">
                Certificate
              </TableHead>
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {checks.isPending ? (
              <LoadingRows columns={7} label="Loading checks" />
            ) : (
              list.map((check) => (
                <CheckRow
                  key={check.id}
                  check={check}
                  isFormReady={isFormReady}
                  onEdit={() => setTask({ kind: "edit", check })}
                  onDelete={() => setTask({ kind: "delete", check })}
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
          <CheckForm
            key={task.kind === "edit" ? task.check.id : "new"}
            me={me}
            check={
              task.kind === "edit"
                ? (list.find((item) => item.id === task.check.id) ?? task.check)
                : undefined
            }
            groups={groups.data ?? []}
            onDone={() => setTask(null)}
          />
        ) : null}
      </Dialog>

      <AlertDialog
        open={task?.kind === "delete"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "delete" ? (
          <DeleteCheck check={task.check} onDone={() => setTask(null)} />
        ) : null}
      </AlertDialog>
    </>
  )
}

function CheckRow({
  check,
  isFormReady,
  onEdit,
  onDelete,
}: {
  check: UptimeCheck
  isFormReady: boolean
  onEdit: () => void
  onDelete: () => void
}) {
  const view = stateView(check)
  const cert = certOf(check)

  return (
    <TableRow>
      <TableCell className="w-full min-w-32 align-top whitespace-normal">
        <Link
          to="/uptime/$checkId"
          params={{ checkId: check.id }}
          className="font-medium underline-offset-4 hover:underline"
        >
          {check.name}
        </Link>
        <p className="break-all text-muted-foreground">{check.target}</p>
      </TableCell>
      <TableCell className="align-top">
        <UptimeState view={view} />
        {view.state === "failing" && check.last_result?.error ? (
          <p className="mt-1 line-clamp-2 max-w-56 text-sm whitespace-normal text-muted-foreground">
            {check.last_result.error}
          </p>
        ) : null}
        {check.last_result && view.state !== "stale" ? (
          <p className="mt-1 text-sm text-muted-foreground">
            Checked {timeAgo(check.last_result.at)}
          </p>
        ) : null}
      </TableCell>
      <TableCell className="hidden align-top tabular-nums @xl/page:table-cell">
        <Figure value={uptimeText(check.uptime_24h)} />
        {check.uptime_24h !== undefined ? (
          <CallsNote
            calls={check.calls_24h}
            periodSeconds={86_400}
            intervalSeconds={check.interval_seconds}
          />
        ) : null}
      </TableCell>
      <TableCell className="hidden align-top tabular-nums @3xl/page:table-cell">
        <Figure value={uptimeText(check.uptime_30d)} />
        {check.uptime_30d !== undefined ? (
          <CallsNote
            calls={check.calls_30d}
            periodSeconds={30 * 86_400}
            intervalSeconds={check.interval_seconds}
          />
        ) : null}
      </TableCell>
      <TableCell className="hidden align-top tabular-nums @3xl/page:table-cell">
        <Figure value={responseText(check.response_ms_24h)} />
      </TableCell>
      <TableCell className="hidden align-top @4xl/page:table-cell">
        {cert ? (
          <CertState cert={cert} />
        ) : (
          <span className="text-muted-foreground">
            {check.kind === "http" && /^https:/i.test(check.url ?? "")
              ? "Not seen yet"
              : "None"}
          </span>
        )}
      </TableCell>
      <TableCell className="w-px py-1 align-top">
        {check.can_manage ? (
          <div className="flex flex-col items-end gap-1 @xl/page:flex-row @xl/page:justify-end">
            <Button
              variant="ghost"
              size="sm"
              disabled={!isFormReady}
              onClick={onEdit}
            >
              Edit<span className="sr-only"> {check.name}</span>
            </Button>
            <Button variant="ghost" size="sm" onClick={onDelete}>
              Delete<span className="sr-only"> {check.name}</span>
            </Button>
          </div>
        ) : null}
      </TableCell>
    </TableRow>
  )
}

/**
 * What a figure in the table is of, "of 1,412 calls", kept to one line; that
 * the check ran for part of the time only is in its title and on its page.
 */
function CallsNote({
  calls,
  periodSeconds,
  intervalSeconds,
}: {
  calls: number
  periodSeconds: number
  intervalSeconds: number
}) {
  const text = callsText(calls, periodSeconds, intervalSeconds)
  const short = text.replace(/, checked for part of the time$/, "")

  return (
    <p className="text-sm text-muted-foreground" title={text}>
      {short}
      {short !== text ? (
        <span className="sr-only">{text.slice(short.length)}</span>
      ) : null}
    </p>
  )
}

/** A figure in a table, or a dash said in words for screen readers. */
function Figure({ value }: { value: string }) {
  if (value !== "") {
    return value
  }

  return (
    <span className="text-muted-foreground">
      <span aria-hidden="true">–</span>
      <span className="sr-only">No calls yet</span>
    </span>
  )
}

const isWhole = (text: string, low: number, high: number) =>
  /^\d+$/.test(text) && Number(text) >= low && Number(text) <= high

/** Whether a host has a port on it, "db:5432", as the server refuses. */
function hasPort(host: string): boolean {
  const [before, ...after] = host.split(":")

  return before !== "" && after.length === 1 && /^\d+$/.test(after[0])
}

/**
 * Why an address cannot be used, in the server's words, or "". Like the
 * server it takes the scheme in any case: "HTTPS://shop.example".
 */
function addressProblem(address: string): string {
  let parsed: URL

  try {
    parsed = new URL(address)
  } catch {
    return "The address must start with https:// or http://."
  }

  if (
    (parsed.protocol !== "https:" && parsed.protocol !== "http:") ||
    parsed.host === ""
  ) {
    return "The address must start with https:// or http://."
  }

  if (parsed.username !== "" || parsed.password !== "") {
    return "Put no user name or password in the address: it is shown to everyone who may see the check."
  }

  return ""
}

/**
 * The form to add or change a check. It keeps the check as it was when the
 * form opened, and sends when that was, so a change by someone else since is
 * refused rather than undone; `check` may be the live one, to warn early.
 */
export function CheckForm({
  me,
  check: live,
  groups,
  onDone,
}: {
  me: Me
  check?: UptimeCheck
  groups: Group[]
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const allowed = groups.filter((group) => can(me, "check.manage", group.id))
  const [check] = useState(live)
  const isChangedElsewhere =
    check !== undefined &&
    live !== undefined &&
    live.updated_at !== check.updated_at

  const [name, setName] = useState(check?.name ?? "")
  const [groupId, setGroupId] = useState(
    check?.group_id ?? allowed[0]?.id ?? ""
  )
  const [kind, setKind] = useState<"http" | "tcp">(check?.kind ?? "http")
  const [address, setAddress] = useState(check?.url ?? "https://")
  const [method, setMethod] = useState<"GET" | "HEAD">(check?.method ?? "GET")
  const [statusMin, setStatusMin] = useState(String(check?.status_min ?? 200))
  const [statusMax, setStatusMax] = useState(String(check?.status_max ?? 399))
  const [mustContain, setMustContain] = useState(check?.must_contain ?? "")
  const [host, setHost] = useState(check?.host ?? "")
  const [port, setPort] = useState(check?.port ? String(check.port) : "")
  const [intervalSeconds, setIntervalSeconds] = useState(
    String(check?.interval_seconds ?? 60)
  )
  const [timeoutSeconds, setTimeoutSeconds] = useState(
    String(check?.timeout_seconds ?? 10)
  )
  const [failures, setFailures] = useState(String(check?.failures_to_down ?? 2))
  const [isEnabled, setIsEnabled] = useState(check?.is_enabled ?? true)

  const groupItems = [
    ...allowed,
    // A check stays in a group the user may no longer add to, until moved.
    ...groups.filter(
      (group) => group.id === groupId && !allowed.includes(group)
    ),
  ].map((group) => ({ value: group.id, label: group.name }))
  const intervalItems = INTERVALS.some((item) => item.value === intervalSeconds)
    ? INTERVALS
    : [
        ...INTERVALS,
        { value: intervalSeconds, label: `Every ${intervalSeconds} seconds` },
      ]

  // Why each field cannot be saved, in the server's words; "" when it can.
  const problems = {
    "check-name":
      name.trim() === "" ? "Enter a name of at most 64 characters." : "",
    "check-group":
      groupId === "" ? "Choose the group the check belongs to." : "",
    "check-url": kind === "http" ? addressProblem(address.trim()) : "",
    "check-status-min":
      kind === "http" &&
      !(
        isWhole(statusMin, 100, 599) &&
        isWhole(statusMax, 100, 599) &&
        Number(statusMin) <= Number(statusMax)
      )
        ? "The expected status codes are a range between 100 and 599, such as 200 to 399."
        : "",
    "check-host":
      kind === "tcp" && (host.trim() === "" || hasPort(host.trim()))
        ? "Enter the host name or IP address to connect to, without a port."
        : "",
    "check-port":
      kind === "tcp" && !isWhole(port, 1, 65535)
        ? "The port is a number from 1 to 65535."
        : "",
    "check-timeout":
      !isWhole(timeoutSeconds, 1, 60) ||
      Number(timeoutSeconds) >= Number(intervalSeconds)
        ? "The timeout is 1 to 60 seconds, and shorter than the interval."
        : "",
    "check-failures": !isWhole(failures, 1, 10)
      ? "A check is down after 1 to 10 failures in a row."
      : "",
  }
  type FieldId = keyof typeof problems

  // A reason shows once its field was left, or after a try to save.
  const [touched, setTouched] = useState<ReadonlySet<string>>(new Set())
  const [hasTried, setHasTried] = useState(false)
  const problemOf = (id: FieldId) =>
    hasTried || touched.has(id) ? problems[id] : ""
  const firstProblem = (Object.keys(problems) as FieldId[]).find(
    (id) => problems[id] !== ""
  )

  // Saving with other calling settings starts the check from nothing; a new
  // name or group keeps its state, as the server does.
  const restartsCheck =
    (check !== undefined &&
      (check.kind === "http"
        ? address.trim() !== check.url ||
          method !== check.method ||
          Number(statusMin) !== check.status_min ||
          Number(statusMax) !== check.status_max ||
          (method === "GET" ? mustContain : "") !== (check.must_contain ?? "")
        : host.trim() !== check.host || Number(port) !== check.port)) ||
    (check !== undefined &&
      (Number(timeoutSeconds) !== check.timeout_seconds ||
        Number(intervalSeconds) !== check.interval_seconds ||
        Number(failures) !== check.failures_to_down ||
        isEnabled !== check.is_enabled))

  const save = useMutation({
    mutationFn: () => {
      const body: UptimeCheckRequest = {
        group_id: groupId,
        name: name.trim(),
        kind,
        timeout_seconds: Number(timeoutSeconds),
        interval_seconds: Number(intervalSeconds),
        failures_to_down: Number(failures),
        is_enabled: isEnabled,
        ...(kind === "http"
          ? {
              url: address.trim(),
              method,
              status_min: Number(statusMin),
              status_max: Number(statusMax),
              must_contain:
                method === "GET" && mustContain !== ""
                  ? mustContain
                  : undefined,
            }
          : { host: host.trim(), port: Number(port) }),
      }

      if (!check) {
        return unwrap(api.POST("/uptime-checks", { body }))
      }

      // The time the check was read, so Kaze refuses the save when someone
      // changed it since.
      const update: UptimeCheckUpdate = {
        ...body,
        updated_at: check.updated_at,
      }

      return unwrap(
        api.PUT("/uptime-checks/{checkId}", {
          params: { path: { checkId: check.id } },
          body: update,
        })
      )
    },
    onSuccess: async (saved) => {
      toast.success(check ? `${saved.name} saved` : `${saved.name} added`)
      await queryClient.invalidateQueries({ queryKey: ["uptime"] })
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

  function markTouched(id: string) {
    if (id in problems && !touched.has(id)) {
      setTouched(new Set(touched).add(id))
    }
  }

  return (
    <DialogContent className="max-h-[90dvh] overflow-y-auto">
      <DialogHeader className="pr-10">
        <DialogTitle>{check ? "Edit check" : "Add a check"}</DialogTitle>
        <DialogDescription>
          Kaze makes the call itself, from where it runs, so it can also reach
          addresses in its own network.
        </DialogDescription>
      </DialogHeader>

      <form
        id="check-form"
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
              <AlertTitle>The check was not saved</AlertTitle>
              <AlertDescription>{messageOf(save.error)}</AlertDescription>
            </Alert>
          ) : null}

          <div className="grid gap-6 sm:grid-cols-2">
            <Field>
              <FieldLabel htmlFor="check-name">Name</FieldLabel>
              <Input
                id="check-name"
                autoFocus
                autoComplete="off"
                maxLength={64}
                placeholder="Shop"
                value={name}
                aria-invalid={problemOf("check-name") !== "" || undefined}
                onChange={(event) => setName(event.target.value)}
              />
              <FieldError>{problemOf("check-name")}</FieldError>
            </Field>
            <Field>
              <FieldLabel htmlFor="check-group">Group</FieldLabel>
              <Select
                items={groupItems}
                value={groupId}
                onValueChange={(value) => setGroupId(value as string)}
              >
                <SelectTrigger
                  id="check-group"
                  className="w-full"
                  aria-invalid={problemOf("check-group") !== "" || undefined}
                >
                  <SelectValue placeholder="Choose a group" />
                </SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    {groupItems.map((item) => (
                      <SelectItem key={item.value} value={item.value}>
                        {item.label}
                      </SelectItem>
                    ))}
                  </SelectGroup>
                </SelectContent>
              </Select>
              <FieldDescription>Who may see the check.</FieldDescription>
              <FieldError>{problemOf("check-group")}</FieldError>
            </Field>
          </div>

          <Field>
            <FieldLabel htmlFor="check-kind">Kind</FieldLabel>
            <Select
              items={KINDS}
              value={kind}
              disabled={check !== undefined}
              onValueChange={(value) =>
                setKind(value === "tcp" ? "tcp" : "http")
              }
            >
              <SelectTrigger id="check-kind" className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {KINDS.map((item) => (
                    <SelectItem key={item.value} value={item.value}>
                      {item.label}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
            {check ? (
              <FieldDescription>
                The kind of a check stays. Add another check for the other kind.
              </FieldDescription>
            ) : null}
          </Field>

          {kind === "http" ? (
            <>
              <Field>
                <FieldLabel htmlFor="check-url">Address</FieldLabel>
                <Input
                  id="check-url"
                  type="url"
                  inputMode="url"
                  autoComplete="off"
                  maxLength={2048}
                  value={address}
                  aria-invalid={problemOf("check-url") !== "" || undefined}
                  onChange={(event) => setAddress(event.target.value)}
                />
                <FieldDescription>
                  Up to 5 redirects are followed. For an https address the
                  certificate is read too.
                </FieldDescription>
                <FieldError>{problemOf("check-url")}</FieldError>
              </Field>

              <div className="grid gap-6 sm:grid-cols-3">
                <Field>
                  <FieldLabel htmlFor="check-method">Method</FieldLabel>
                  <Select
                    items={METHODS}
                    value={method}
                    onValueChange={(value) =>
                      setMethod(value === "HEAD" ? "HEAD" : "GET")
                    }
                  >
                    <SelectTrigger id="check-method" className="w-full">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        {METHODS.map((item) => (
                          <SelectItem key={item.value} value={item.value}>
                            {item.label}
                          </SelectItem>
                        ))}
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                </Field>
                <Field>
                  <FieldLabel htmlFor="check-status-min">
                    Status from
                  </FieldLabel>
                  <Input
                    id="check-status-min"
                    inputMode="numeric"
                    value={statusMin}
                    aria-invalid={
                      problemOf("check-status-min") !== "" || undefined
                    }
                    onChange={(event) => setStatusMin(event.target.value)}
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="check-status-max">to</FieldLabel>
                  <Input
                    id="check-status-max"
                    inputMode="numeric"
                    value={statusMax}
                    aria-invalid={
                      problemOf("check-status-min") !== "" || undefined
                    }
                    onChange={(event) => setStatusMax(event.target.value)}
                  />
                </Field>
              </div>
              {problemOf("check-status-min") ? (
                <FieldError className="-mt-3">
                  {problemOf("check-status-min")}
                </FieldError>
              ) : null}

              {method === "GET" ? (
                <Field>
                  <FieldLabel htmlFor="check-contains">
                    The answer contains
                  </FieldLabel>
                  <Input
                    id="check-contains"
                    autoComplete="off"
                    maxLength={256}
                    placeholder="Optional"
                    value={mustContain}
                    onChange={(event) => setMustContain(event.target.value)}
                  />
                  <FieldDescription>
                    A text that is only there when the app works, such as
                    &ldquo;ok&rdquo;. The first megabyte is searched.
                  </FieldDescription>
                </Field>
              ) : null}
            </>
          ) : (
            <div className="grid gap-6 sm:grid-cols-3">
              <Field className="sm:col-span-2">
                <FieldLabel htmlFor="check-host">Host</FieldLabel>
                <Input
                  id="check-host"
                  autoComplete="off"
                  maxLength={253}
                  placeholder="db.internal"
                  value={host}
                  aria-invalid={problemOf("check-host") !== "" || undefined}
                  onChange={(event) => setHost(event.target.value)}
                />
                <FieldError>{problemOf("check-host")}</FieldError>
              </Field>
              <Field>
                <FieldLabel htmlFor="check-port">Port</FieldLabel>
                <Input
                  id="check-port"
                  inputMode="numeric"
                  placeholder="5432"
                  value={port}
                  aria-invalid={problemOf("check-port") !== "" || undefined}
                  onChange={(event) => setPort(event.target.value)}
                />
                <FieldError>{problemOf("check-port")}</FieldError>
              </Field>
            </div>
          )}

          <div className="grid gap-6 sm:grid-cols-3">
            <Field>
              <FieldLabel htmlFor="check-interval">Runs</FieldLabel>
              <Select
                items={intervalItems}
                value={intervalSeconds}
                onValueChange={(value) => setIntervalSeconds(value as string)}
              >
                <SelectTrigger id="check-interval" className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectGroup>
                    {intervalItems.map((item) => (
                      <SelectItem key={item.value} value={item.value}>
                        {item.label}
                      </SelectItem>
                    ))}
                  </SelectGroup>
                </SelectContent>
              </Select>
            </Field>
            <Field>
              <FieldLabel htmlFor="check-timeout">Timeout, seconds</FieldLabel>
              <Input
                id="check-timeout"
                inputMode="numeric"
                value={timeoutSeconds}
                aria-invalid={problemOf("check-timeout") !== "" || undefined}
                onChange={(event) => setTimeoutSeconds(event.target.value)}
              />
              <FieldError>{problemOf("check-timeout")}</FieldError>
            </Field>
            <Field>
              <FieldLabel htmlFor="check-failures">Down after</FieldLabel>
              <Input
                id="check-failures"
                inputMode="numeric"
                value={failures}
                aria-invalid={problemOf("check-failures") !== "" || undefined}
                onChange={(event) => setFailures(event.target.value)}
              />
              <FieldDescription>failures in a row</FieldDescription>
              <FieldError>{problemOf("check-failures")}</FieldError>
            </Field>
          </div>
          <p className="-mt-3 text-sm text-muted-foreground">
            A failure is tried again after 20 seconds, so a site that stops is
            known to be down within about a minute and a half.
          </p>

          <Field orientation="horizontal">
            <Checkbox
              id="check-enabled"
              checked={isEnabled}
              onCheckedChange={(checked) => setIsEnabled(checked === true)}
            />
            <FieldContent className="gap-0.5">
              <FieldLabel
                htmlFor="check-enabled"
                className="font-normal tracking-normal normal-case"
              >
                On
              </FieldLabel>
              <FieldDescription>
                A check that is off is kept with its history, and not called.
              </FieldDescription>
            </FieldContent>
          </Field>
          {isChangedElsewhere ? (
            <Alert>
              <AlertTitle>Someone changed this check</AlertTitle>
              <AlertDescription>
                It changed since you opened the form, so saving is refused.
                Close the form and open it again to see their change.
              </AlertDescription>
            </Alert>
          ) : null}
          {restartsCheck ? (
            <Alert>
              <AlertTitle>Saving starts the check again</AlertTitle>
              <AlertDescription>
                With these changes its state starts from nothing, and an open
                outage ends. A new name or group alone keeps them.
              </AlertDescription>
            </Alert>
          ) : null}
        </FieldGroup>
      </form>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onDone}>
          Cancel
        </Button>
        <Button type="submit" form="check-form" disabled={save.isPending}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {check ? "Save check" : "Add check"}
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

/** Asks before a check and its history go. */
export function DeleteCheck({
  check,
  onDone,
  onDeleted,
}: {
  check: UptimeCheck
  onDone: () => void
  onDeleted?: () => void
}) {
  const queryClient = useQueryClient()

  const remove = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/uptime-checks/{checkId}", {
          params: { path: { checkId: check.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(`${check.name} deleted`)
      onDone()
      onDeleted?.()
      await queryClient.invalidateQueries({ queryKey: ["uptime"] })
    },
    onError: (error) => {
      toast.error(`${check.name} was not deleted`, {
        description: messageOf(error),
      })
      onDone()
    },
  })

  return (
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>Delete {check.name}?</AlertDialogTitle>
        <AlertDialogDescription>
          Its history and outages go with it. Alert rules for this one check are
          deleted too; alerts that fired stay in the list.
        </AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel>Keep it</AlertDialogCancel>
        <AlertDialogAction
          variant="destructive"
          disabled={remove.isPending}
          onClick={() => remove.mutate()}
        >
          Delete check
        </AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  )
}
