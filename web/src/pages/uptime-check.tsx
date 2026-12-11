import { useState } from "react"
import { useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import {
  CartesianGrid,
  Line,
  LineChart,
  XAxis,
  YAxis,
  type DotItemDotProps,
  type TooltipContentProps,
} from "recharts"

import {
  api,
  can,
  unwrap,
  type UptimeCheck,
  type UptimeCheckDetail,
  type UptimePoint,
} from "@/api/client"
import { groupsQuery, meQuery } from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, RefreshFailed } from "@/components/states"
import { CertState, UptimeState } from "@/components/status"
import { AlertDialog } from "@/components/ui/alert-dialog"
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import { Button } from "@/components/ui/button"
import {
  ChartContainer,
  ChartTooltip,
  type ChartConfig,
} from "@/components/ui/chart"
import { Dialog } from "@/components/ui/dialog"
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { dateTime, timeAgo } from "@/lib/format"
import {
  callsText,
  certOf,
  chartPoints,
  type ChartPoint,
  expectsText,
  intervalText,
  lastedText,
  responseText,
  stateView,
  uptimeText,
} from "@/lib/uptime"
import { usePageTitle } from "@/lib/use-page-title"
import { CheckForm, DeleteCheck } from "@/pages/uptime"

type Period = "day" | "month"

/** How often the page is read again: about as often as a check runs. */
const REFRESH_MS = 15_000

/**
 * How often the chart is read again. A day of calls is a lot to send, and
 * the hours of 30 days are only summed every few minutes.
 */
const HISTORY_REFRESH_MS = { day: 60_000, month: 300_000 }

const HOUR_MS = 3_600_000

/** How many outages Kaze sends: the page says when the list may stop. */
const MAX_OUTAGES = 50

const DAY_MS = 86_400_000

/** One check: how it did, its response times, outages and failed calls. */
export function UptimeCheckPage({ checkId }: { checkId: string }) {
  const { data: me } = useSuspenseQuery(meQuery)

  // The API lets a user who may manage checks see them too.
  if (!can(me, "check.view") && !can(me, "check.manage")) {
    return (
      <>
        <PageHeader title="Uptime check" />
        <NotAllowed>
          Your account may not see uptime checks. Ask a superadmin if you need
          to.
        </NotAllowed>
      </>
    )
  }

  return <CheckPage checkId={checkId} />
}

function CheckPage({ checkId }: { checkId: string }) {
  const detail = useQuery({
    queryKey: ["uptime", "check", checkId],
    queryFn: () =>
      unwrap(
        api.GET("/uptime-checks/{checkId}", {
          params: { path: { checkId } },
        })
      ),
    refetchInterval: REFRESH_MS,
  })

  usePageTitle(detail.data?.check.name ?? "Uptime check")

  return (
    <>
      <Breadcrumb className="mb-3">
        <BreadcrumbList>
          <BreadcrumbItem>
            <BreadcrumbLink render={<Link to="/uptime" />}>
              Uptime
            </BreadcrumbLink>
          </BreadcrumbItem>
          <BreadcrumbSeparator />
          <BreadcrumbItem>
            <BreadcrumbPage>
              {detail.data?.check.name ?? "Check"}
            </BreadcrumbPage>
          </BreadcrumbItem>
        </BreadcrumbList>
      </Breadcrumb>

      {detail.isRefetchError ? (
        <div className="mb-4">
          <RefreshFailed error={detail.error} />
        </div>
      ) : null}

      {detail.isError && !detail.data ? (
        <>
          <PageHeader title="Uptime check" />
          <LoadError
            title="The check could not be loaded"
            error={detail.error}
            onRetry={() => void detail.refetch()}
          />
        </>
      ) : !detail.data ? (
        <>
          <Skeleton className="mb-6 h-9 w-64" />
          <Skeleton className="h-48 w-full" />
        </>
      ) : (
        <Loaded detail={detail.data} />
      )}
    </>
  )
}

type Task = "edit" | "delete" | null

function Loaded({ detail }: { detail: UptimeCheckDetail }) {
  const { data: me } = useSuspenseQuery(meQuery)
  const groups = useQuery(groupsQuery)
  const navigate = useNavigate()
  const [task, setTask] = useState<Task>(null)
  const check = detail.check

  return (
    <div className="flex flex-col gap-10">
      <div>
        <PageHeader
          title={check.name}
          description={<span className="break-all">{check.target}</span>}
          actions={
            check.can_manage ? (
              <>
                <Button
                  variant="outline"
                  disabled={groups.isPending}
                  onClick={() => setTask("edit")}
                >
                  Edit
                </Button>
                <Button variant="destructive" onClick={() => setTask("delete")}>
                  Delete
                </Button>
              </>
            ) : null
          }
        />
        <Facts check={check} />
      </div>

      <History check={check} />
      <Outages detail={detail} />
      <Failures detail={detail} />

      <Dialog
        open={task === "edit"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task === "edit" ? (
          <CheckForm
            me={me}
            check={check}
            groups={groups.data ?? []}
            onDone={() => setTask(null)}
          />
        ) : null}
      </Dialog>

      <AlertDialog
        open={task === "delete"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task === "delete" ? (
          <DeleteCheck
            check={check}
            onDone={() => setTask(null)}
            onDeleted={() => void navigate({ to: "/uptime" })}
          />
        ) : null}
      </AlertDialog>
    </div>
  )
}

function Facts({ check }: { check: UptimeCheck }) {
  const view = stateView(check)
  const cert = certOf(check)
  const failingWith =
    view.state === "failing"
      ? check.last_result?.error
      : check.state === "down" && view.state !== "off"
        ? check.last_error
        : undefined

  return (
    <dl className="grid grid-cols-2 gap-x-6 gap-y-4 @xl/page:grid-cols-4">
      <Fact label="State">
        <UptimeState view={view} />
        {check.state_since && (view.state === "up" || view.state === "down") ? (
          <p
            className="text-xs text-muted-foreground"
            title={dateTime(check.state_since)}
          >
            since {timeAgo(check.state_since)}
          </p>
        ) : null}
        {check.last_result && view.state !== "stale" ? (
          <p
            className="text-xs text-muted-foreground"
            title={dateTime(check.last_result.at)}
          >
            checked {timeAgo(check.last_result.at)}
          </p>
        ) : null}
      </Fact>
      <Fact label="Last day">
        {uptimeText(check.uptime_24h) || <NoCalls />}
        {check.uptime_24h !== undefined ? (
          <p className="text-xs text-muted-foreground">
            {callsText(check.calls_24h, 86_400, check.interval_seconds)}
            {check.response_ms_24h !== undefined
              ? `, ${responseText(check.response_ms_24h)} on average`
              : null}
          </p>
        ) : null}
      </Fact>
      <Fact label="Last 30 days">
        {uptimeText(check.uptime_30d) || <NoCalls />}
        {check.uptime_30d !== undefined ? (
          <p className="text-xs text-muted-foreground">
            {callsText(check.calls_30d, 30 * 86_400, check.interval_seconds)}
          </p>
        ) : null}
      </Fact>
      <Fact label="Certificate">
        {cert ? (
          <>
            <CertState cert={cert} />
            {check.cert_problem ? (
              <p className="text-xs font-normal break-words text-destructive">
                {check.cert_problem}
              </p>
            ) : check.cert_expires_at ? (
              <p className="text-xs text-muted-foreground">
                until {dateTime(check.cert_expires_at)}
              </p>
            ) : null}
          </>
        ) : (
          <span className="text-sm text-muted-foreground">
            {/^https:/i.test(check.url ?? "") ? "Not seen yet" : "None"}
          </span>
        )}
      </Fact>
      <Fact label="Runs">
        <span className="text-sm">{intervalText(check.interval_seconds)}</span>
        <p className="text-xs text-muted-foreground">
          down after {check.failures_to_down} failure
          {check.failures_to_down === 1 ? "" : "s"} in a row
        </p>
      </Fact>
      <Fact label="Expects">
        <span className="text-sm break-words">{expectsText(check)}</span>
        <p className="text-xs text-muted-foreground">
          within {check.timeout_seconds}{" "}
          {check.timeout_seconds === 1 ? "second" : "seconds"}
        </p>
      </Fact>
      {failingWith ? (
        <Fact label="Failing with" wide>
          <span className="text-sm break-words text-destructive">
            {failingWith}
          </span>
        </Fact>
      ) : null}
    </dl>
  )
}

function Fact({
  label,
  wide = false,
  children,
}: {
  label: string
  wide?: boolean
  children: React.ReactNode
}) {
  return (
    <div className={wide ? "col-span-2" : undefined}>
      <dt className="text-xs font-medium tracking-wider text-muted-foreground uppercase">
        {label}
      </dt>
      <dd className="font-heading text-base font-semibold tabular-nums">
        {children}
      </dd>
    </div>
  )
}

function NoCalls() {
  return (
    <span className="text-sm font-normal text-muted-foreground">
      No calls yet
    </span>
  )
}

function History({ check }: { check: UptimeCheck }) {
  const [period, setPeriod] = useState<Period>("day")
  const history = useQuery({
    queryKey: ["uptime", "history", check.id, period],
    queryFn: () =>
      unwrap(
        api.GET("/uptime-checks/{checkId}/history", {
          params: { path: { checkId: check.id }, query: { period } },
        })
      ),
    refetchInterval: HISTORY_REFRESH_MS[period],
  })

  return (
    <section aria-labelledby="history-heading" className="flex flex-col gap-3">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h2
            id="history-heading"
            className="font-heading text-lg font-semibold"
          >
            Response time
          </h2>
          <p className="text-sm text-muted-foreground">
            {period === "day"
              ? "Every call of the last day. A red dot is an answer that failed the check; a break is a call nothing answered, or a time the check did not run."
              : "The average and slowest answer of each hour of the last 30 days. A red dot is an hour with a failed call; a break is a time without answers."}
          </p>
        </div>
        <Tabs
          value={period}
          onValueChange={(value) =>
            setPeriod(value === "month" ? "month" : "day")
          }
        >
          <TabsList>
            <TabsTrigger value="day">Day</TabsTrigger>
            <TabsTrigger value="month">30 days</TabsTrigger>
          </TabsList>
        </Tabs>
      </div>

      {history.isRefetchError ? <RefreshFailed error={history.error} /> : null}
      {history.isError && !history.data ? (
        <LoadError
          title="The history could not be loaded"
          error={history.error}
          onRetry={() => void history.refetch()}
        />
      ) : !history.data ? (
        <Skeleton className="h-48 w-full" />
      ) : history.data.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No calls in this period</EmptyTitle>
            <EmptyDescription>
              {check.is_enabled
                ? "The first call comes within a few seconds of adding a check. The hours of 30 days are summed every few minutes."
                : "The check is off. Turn it on to call the address again."}
            </EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <ResponseChart
          points={history.data}
          period={period}
          to={history.dataUpdatedAt}
          gapMs={
            period === "day"
              ? 2 * check.interval_seconds * 1000 + check.timeout_seconds * 1000
              : 2 * HOUR_MS
          }
        />
      )}
    </section>
  )
}

/** A red dot on an answer that failed the check, such as a 500. */
function failedDot({ key, cx, cy, payload }: DotItemDotProps) {
  const point = payload as ChartPoint | undefined

  if (
    cx === undefined ||
    cy === undefined ||
    !point ||
    point.ms === null ||
    point.pct === null ||
    point.pct >= 100
  ) {
    return <g key={key} />
  }

  return <circle key={key} cx={cx} cy={cy} r={3} fill="var(--destructive)" />
}

function ResponseChart({
  points,
  period,
  to,
  gapMs,
}: {
  points: UptimePoint[]
  period: Period
  /** The end of the period: when the history was read. */
  to: number
  /** How far apart two points are before the line breaks. */
  gapMs: number
}) {
  const from = to - (period === "day" ? DAY_MS : 30 * DAY_MS)
  const data = chartPoints(points, gapMs)
  const config: ChartConfig = {
    ms: {
      label: period === "day" ? "Response" : "Average",
      color: "var(--series-1)",
    },
    max: { label: "Slowest", color: "var(--muted-foreground)" },
  }
  const axis = new Intl.DateTimeFormat(
    undefined,
    period === "day"
      ? { hour: "2-digit", minute: "2-digit" }
      : { day: "numeric", month: "short" }
  )
  const answered = data.filter((point) => point.ms !== null)
  const newest = answered.at(-1)

  return (
    <figure aria-label="Response time over time. The newest value is below the chart.">
      <ChartContainer config={config} className="aspect-auto h-48 w-full">
        <LineChart
          data={data}
          margin={{ top: 8, right: 8, bottom: 0, left: 0 }}
        >
          <CartesianGrid vertical={false} />
          <XAxis
            dataKey="t"
            type="number"
            scale="time"
            domain={[from, to]}
            allowDataOverflow
            tickFormatter={(value: number) => axis.format(value)}
            tickLine={false}
            axisLine={false}
            minTickGap={48}
          />
          <YAxis
            domain={[0, "auto"]}
            tickFormatter={(value: number) => responseText(value)}
            tickLine={false}
            axisLine={false}
            width={64}
          />
          <ChartTooltip
            isAnimationActive={false}
            content={(props: TooltipContentProps) => (
              <PointTooltip {...props} hasMax={period === "month"} />
            )}
          />
          <Line
            dataKey="ms"
            type="linear"
            stroke="var(--color-ms)"
            strokeWidth={2}
            dot={failedDot}
            activeDot={{ r: 4 }}
            connectNulls={false}
            isAnimationActive={false}
          />
          {period === "month" ? (
            <Line
              dataKey="max"
              type="linear"
              stroke="var(--color-max)"
              strokeWidth={1}
              strokeDasharray="4 3"
              dot={false}
              activeDot={false}
              connectNulls={false}
              isAnimationActive={false}
            />
          ) : null}
        </LineChart>
      </ChartContainer>
      <figcaption className="mt-2 text-xs text-muted-foreground">
        {newest
          ? `Newest: ${responseText(newest.ms ?? undefined)}, ${timeAgo(new Date(newest.t).toISOString())}.`
          : "Nothing answered in this period."}
        {period === "month"
          ? " The dashed line is the slowest answer of each hour."
          : null}
      </figcaption>
    </figure>
  )
}

function PointTooltip({
  active,
  payload,
  label,
  hasMax,
}: TooltipContentProps & { hasMax: boolean }) {
  if (!active || !payload?.length || typeof label !== "number") {
    return null
  }

  const point = payload[0].payload as ChartPoint

  return (
    <div className="grid min-w-40 gap-1.5 border bg-background px-2.5 py-1.5 text-xs shadow-xl">
      <div className="font-medium">
        {new Date(label).toLocaleString(undefined, {
          dateStyle: "medium",
          timeStyle: "short",
        })}
      </div>
      <div className="flex justify-between gap-4">
        <span className="text-muted-foreground">
          {hasMax ? "Average" : "Response"}
        </span>
        <span className="font-mono tabular-nums">
          {point.ms === null ? "no answer" : responseText(point.ms)}
        </span>
      </div>
      {point.pct !== null && point.pct < 100 ? (
        <div className="flex justify-between gap-4">
          <span className="text-muted-foreground">
            {hasMax ? "Succeeded" : "Result"}
          </span>
          <span className="font-mono text-destructive tabular-nums">
            {hasMax ? `${Math.floor(point.pct)}% of calls` : "failed"}
          </span>
        </div>
      ) : null}
      {hasMax && point.max !== null ? (
        <div className="flex justify-between gap-4">
          <span className="text-muted-foreground">Slowest</span>
          <span className="font-mono tabular-nums">
            {responseText(point.max)}
          </span>
        </div>
      ) : null}
    </div>
  )
}

function Outages({ detail }: { detail: UptimeCheckDetail }) {
  return (
    <section aria-labelledby="outages-heading" className="flex flex-col gap-3">
      <div>
        <h2 id="outages-heading" className="font-heading text-lg font-semibold">
          Outages
        </h2>
        <p className="text-sm text-muted-foreground">
          The times the check was down, newest first.
          {detail.outages.length >= MAX_OUTAGES
            ? ` Showing the latest ${MAX_OUTAGES}.`
            : null}
        </p>
      </div>
      {detail.outages.length === 0 ? (
        <p className="border px-4 py-6 text-sm text-muted-foreground">
          No outages in the last year, or since the check was made.
        </p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Started</TableHead>
              <TableHead>Lasted</TableHead>
              <TableHead className="hidden @xl/page:table-cell">Why</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {detail.outages.map((outage) => (
              <TableRow key={outage.started_at}>
                <TableCell
                  className="align-top whitespace-normal"
                  title={dateTime(outage.started_at)}
                >
                  {dateTime(outage.started_at)}
                  <p className="break-words text-muted-foreground @xl/page:hidden">
                    {outage.error}
                  </p>
                </TableCell>
                <TableCell className="align-top">
                  {outage.ended_at ? (
                    lastedText(
                      Date.parse(outage.ended_at) -
                        Date.parse(outage.started_at)
                    )
                  ) : (
                    <span className="font-medium text-destructive">
                      Still down
                    </span>
                  )}
                </TableCell>
                <TableCell className="hidden align-top break-words whitespace-normal text-muted-foreground @xl/page:table-cell">
                  {outage.error}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </section>
  )
}

function Failures({ detail }: { detail: UptimeCheckDetail }) {
  return (
    <section aria-labelledby="failures-heading" className="flex flex-col gap-3">
      <div>
        <h2
          id="failures-heading"
          className="font-heading text-lg font-semibold"
        >
          Failed calls
        </h2>
        <p className="text-sm text-muted-foreground">
          The last {detail.failures.length > 0 ? detail.failures.length : 20}{" "}
          calls that failed, including single failures that did not make the
          check down.
        </p>
      </div>
      {detail.failures.length === 0 ? (
        <p className="border px-4 py-6 text-sm text-muted-foreground">
          No call failed in the last 30 days.
        </p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>When</TableHead>
              <TableHead>Why</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Answer
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {detail.failures.map((failure) => (
              <TableRow key={failure.at}>
                <TableCell className="align-top" title={dateTime(failure.at)}>
                  {timeAgo(failure.at)}
                </TableCell>
                <TableCell className="align-top break-words whitespace-normal">
                  {failure.error}
                </TableCell>
                <TableCell className="hidden align-top text-muted-foreground tabular-nums @xl/page:table-cell">
                  {failure.status_code
                    ? `${failure.status_code} in ${responseText(failure.response_ms)}`
                    : "None"}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </section>
  )
}
