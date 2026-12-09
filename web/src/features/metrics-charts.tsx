import { useMemo, useState, type ReactNode } from "react"
import { keepPreviousData, useQuery } from "@tanstack/react-query"
import {
  CartesianGrid,
  Line,
  LineChart,
  XAxis,
  YAxis,
  type TooltipContentProps,
} from "recharts"

import { api, unwrap } from "@/api/client"
import { LoadError } from "@/components/states"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  ChartContainer,
  ChartTooltip,
  type ChartConfig,
} from "@/components/ui/chart"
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
import { readEventStream } from "@/lib/event-stream"
import { useMountEffect } from "@/lib/use-mount-effect"
import { dateTime } from "@/lib/format"
import {
  FRESH_MS,
  RANGE_SPAN,
  liveAxis,
  spanWords,
  formatBytes,
  formatPercent,
  formatRate,
  addLive,
  byteTicks,
  share,
  viewOfHistory,
  viewOfSamples,
  type MetricsRange,
  type MetricsSample,
  type MetricsView,
} from "@/lib/metrics"

/** Samples that arrive this soon after the stream opened are its backlog. */
const BACKLOG_MS = 1_500

/** How often a history range is asked for again while it is shown. */
const HISTORY_REFRESH_MS = 60_000

/**
 * A server's CPU, memory, network and disk use over a range: live from the
 * agent, or read from Kaze's history.
 */
export function MetricsCharts({
  serverId,
  range,
  isOnline,
  clockAheadSeconds,
}: {
  serverId: string
  range: MetricsRange
  /** Whether the server's agent is connected right now. */
  isOnline: boolean
  /** Set when Kaze skips the server's samples because its clock is off. */
  clockAheadSeconds?: number
}) {
  return (
    <div className="grid gap-6">
      {clockAheadSeconds !== undefined ? (
        <Alert>
          <AlertTitle>This server's clock is wrong</AlertTitle>
          <AlertDescription>
            It is {spanWords(clockAheadSeconds * 1000)}{" "}
            {clockAheadSeconds > 0 ? "ahead of" : "behind"} Kaze's clock, so
            Kaze does not use what it measures: the points would land in the
            wrong place. Set the server's clock right, for example with NTP, and
            the metrics come back by themselves.
          </AlertDescription>
        </Alert>
      ) : null}
      {range === "live" ? (
        // The key gives each server its own LiveMetrics: what one server's
        // stream showed before a retry must not start another's charts.
        <LiveMetrics
          key={serverId}
          serverId={serverId}
          isOnline={isOnline}
          hasWrongClock={clockAheadSeconds !== undefined}
        />
      ) : (
        <HistoryMetrics serverId={serverId} range={range} />
      )}
    </div>
  )
}

function LiveMetrics({
  serverId,
  isOnline,
  hasWrongClock,
}: {
  serverId: string
  isOnline: boolean
  hasWrongClock: boolean
}) {
  const [attempt, setAttempt] = useState(0)
  // What the stopped stream had shown, so a retry keeps the charts on
  // screen while the new stream starts.
  const [carried, setCarried] = useState<Carried>({
    samples: [],
    receivedAt: 0,
  })

  // Another server or a new attempt opens a fresh stream: the key mounts
  // one instead of an effect starting it over. The stream begins with the
  // last minutes Kaze holds, so the charts fill again at once.
  return (
    <LiveStream
      key={`${serverId}/${attempt}`}
      serverId={serverId}
      isOnline={isOnline}
      hasWrongClock={hasWrongClock}
      carried={carried}
      onRetry={(shown) => {
        setCarried(shown)
        setAttempt((count) => count + 1)
      }}
    />
  )
}

/** The samples a live stream showed, and when the newest arrived. */
type Carried = { samples: MetricsSample[]; receivedAt: number }

function LiveStream({
  serverId,
  isOnline,
  hasWrongClock,
  carried,
  onRetry,
}: {
  serverId: string
  isOnline: boolean
  hasWrongClock: boolean
  carried: Carried
  onRetry: (shown: Carried) => void
}) {
  const [samples, setSamples] = useState(carried.samples)
  // When the newest sample arrived, by this browser's clock.
  const [receivedAt, setReceivedAt] = useState(carried.receivedAt)
  const [failure, setFailure] = useState<unknown>(null)
  const [now, setNow] = useState(() => Date.now())

  useMountEffect(() => {
    const controller = new AbortController()
    const openedAt = Date.now()

    readEventStream(
      `/servers/${serverId}/metrics/live`,
      controller.signal,
      (message) => {
        if (message.event !== "sample") {
          return
        }

        let sample: MetricsSample

        try {
          sample = JSON.parse(message.data) as MetricsSample
        } catch {
          // One message that is not a sample is skipped, not the stream.
          return
        }

        // The stream starts with what Kaze still holds of the last
        // minutes, all at once. Those samples did not arrive just now: a
        // server that went quiet five minutes ago must not look as if it
        // had just sent something. They count as arrived when they were
        // taken.
        const arrivedAt = Date.now()
        const isBacklog = arrivedAt - openedAt < BACKLOG_MS

        setSamples((before) => addLive(before, sample))
        setReceivedAt(
          isBacklog ? Math.min(arrivedAt, Date.parse(sample.at)) : arrivedAt
        )
        setNow(arrivedAt)
      }
    )
      .then(() => {
        // The stream ended without an error: Kaze closed it, most likely
        // because it restarted. Without this the charts would just stop.
        if (!controller.signal.aborted) {
          setFailure(
            new Error("Kaze closed the live view. It may have restarted.")
          )
        }
      })
      .catch((error: unknown) => {
        if (!controller.signal.aborted) {
          setFailure(error)
        }
      })

    return () => controller.abort()
  })

  // The time axis moves on while the server is quiet, so a gap shows.
  useMountEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 5_000)

    return () => window.clearInterval(timer)
  })

  const view = useMemo(() => viewOfSamples(samples), [samples])

  if (failure !== null) {
    return (
      <LoadError
        title="The live metrics stopped"
        error={failure}
        onRetry={() => onRetry({ samples, receivedAt })}
      />
    )
  }

  if (samples.length === 0) {
    // The alert above already says why nothing arrives.
    if (hasWrongClock) {
      return null
    }

    if (!isOnline) {
      return (
        <p className="text-sm text-muted-foreground">
          The server is offline, so there is nothing live to show. Pick a range
          above to see what it measured before.
        </p>
      )
    }

    return (
      <p
        className="flex items-center gap-2 text-sm text-muted-foreground"
        role="status"
      >
        <Spinner /> Waiting for the server's agent. It sends what it measures
        every 5 seconds. An agent older than Kaze's metrics sends none until it
        is upgraded.
      </p>
    )
  }

  const newestAt = Date.parse(samples[samples.length - 1].at)
  const axis = liveAxis(now, newestAt, receivedAt)
  const quietFor = now - receivedAt

  return (
    <MetricsBody
      view={view}
      from={axis.to - RANGE_SPAN.live}
      to={axis.to}
      isLive
      asOf={
        quietFor > FRESH_MS
          ? `Nothing new for ${spanWords(quietFor)}. The figures are the last ones the server sent.`
          : undefined
      }
      note={
        axis.behindMs === null
          ? undefined
          : `The server's clock is about ${spanWords(axis.behindMs)} behind this browser's. The times on the charts are the server's.`
      }
    />
  )
}

function HistoryMetrics({
  serverId,
  range,
}: {
  serverId: string
  range: Exclude<MetricsRange, "live">
}) {
  const history = useQuery({
    queryKey: ["servers", serverId, "metrics", range],
    queryFn: () => {
      const to = new Date()
      const from = new Date(to.getTime() - RANGE_SPAN[range])

      return unwrap(
        api.GET("/servers/{id}/metrics", {
          params: {
            path: { id: serverId },
            query: { from: from.toISOString(), to: to.toISOString() },
          },
        })
      )
    },
    refetchInterval: HISTORY_REFRESH_MS,
    // A new range keeps the old charts until its data is there.
    placeholderData: keepPreviousData,
  })

  const view = useMemo(
    () => (history.data ? viewOfHistory(history.data) : null),
    [history.data]
  )

  if (history.isError) {
    return (
      <LoadError
        title="The metrics could not be loaded"
        error={history.error}
        onRetry={() => void history.refetch()}
      />
    )
  }

  // While a new range is on its way the old one is still in hand. Showing
  // it under the new range's name, or calling the new range empty before
  // its answer is there, would both be wrong.
  const isWaiting = history.isPlaceholderData

  if (view === null || history.data === undefined || isWaiting) {
    return (
      <div className="grid gap-6" role="status">
        <span className="sr-only">Loading the metrics</span>
        <Skeleton className="h-16 w-full" />
        <Skeleton className="h-48 w-full" />
        <Skeleton className="h-48 w-full" />
      </div>
    )
  }

  if (view.points.length === 0) {
    return (
      <p className="text-sm text-muted-foreground">
        Kaze has no metrics of this server for the last {rangeWords(range)}. Its
        agent sends them while it is connected; an agent older than Kaze's
        metrics sends none until it is upgraded.
      </p>
    )
  }

  return (
    <MetricsBody
      view={view}
      from={Date.parse(history.data.from)}
      to={Date.parse(history.data.to)}
      asOf={
        view.latest
          ? `The figures are the newest in this range, from ${dateTime(view.latest.at)}.`
          : undefined
      }
      note={
        history.data.resolution === "raw"
          ? undefined
          : `Each point is the average of ${history.data.resolution === "minute" ? "a minute" : "an hour"}; the dashed line is the highest value in it.`
      }
    />
  )
}

function rangeWords(range: Exclude<MetricsRange, "live">): string {
  return {
    "1h": "hour",
    "24h": "24 hours",
    "7d": "7 days",
    "30d": "30 days",
    "1y": "year",
  }[range]
}

function MetricsBody({
  view,
  from,
  to,
  isLive = false,
  asOf,
  note,
}: {
  view: MetricsView
  from: number
  to: number
  isLive?: boolean
  /** Says how old the figures are, when they are not from right now. */
  asOf?: string
  note?: string
}) {
  const latest = view.latest
  const hasTraffic = view.points.some((point) => point.rx !== null)
  const showsMax = !isLive

  return (
    <div className="grid gap-8">
      {latest ? (
        <dl className="grid grid-cols-2 gap-x-8 gap-y-3 @xl/page:grid-cols-4">
          <Figure label="CPU" value={formatPercent(latest.cpu)} />
          <Figure
            label="Memory"
            value={`${formatBytes(latest.memUsed)} of ${formatBytes(latest.memTotal)}`}
          />
          <Figure
            label="Load"
            value={[latest.load1, latest.load5, latest.load15]
              .map((load) => load.toFixed(2))
              .join("  ")}
            hint="1, 5 and 15 minutes"
          />
          <Figure
            label="Swap"
            value={
              latest.swapTotal > 0
                ? `${formatBytes(latest.swapUsed)} of ${formatBytes(latest.swapTotal)}`
                : "None"
            }
          />
        </dl>
      ) : null}

      {asOf || note ? (
        <div className="-mt-4 grid gap-1 text-sm text-muted-foreground">
          {asOf ? <p role="status">{asOf}</p> : null}
          {note ? <p>{note}</p> : null}
        </div>
      ) : null}

      <ChartSection
        title="CPU"
        description="The share of all cores that was busy."
      >
        <TimeChart
          name="CPU use"
          view={view}
          from={from}
          to={to}
          isLive={isLive}
          format={formatPercent}
          domain={[0, 100]}
          series={[
            {
              key: "cpu" as const,
              label: showsMax ? "Average" : "Busy",
              color: "var(--series-1)",
            },
            ...(showsMax
              ? [
                  {
                    key: "cpuMax" as const,
                    label: "Highest",
                    color: "var(--series-1)",
                    isDashed: true,
                  },
                ]
              : []),
          ]}
        />
      </ChartSection>

      <ChartSection
        title="Memory"
        description="What programs hold. Caches the system can give back do not count."
      >
        <TimeChart
          name="Memory use"
          view={view}
          from={from}
          to={to}
          isLive={isLive}
          format={formatBytes}
          domain={[0, "auto"]}
          hasByteTicks
          series={[
            {
              key: "memUsed" as const,
              label: showsMax ? "Used, average" : "Used",
              color: "var(--series-1)",
            },
            ...(showsMax
              ? [
                  {
                    key: "memUsedMax" as const,
                    label: "Used, highest",
                    color: "var(--series-1)",
                    isDashed: true,
                  },
                ]
              : []),
            {
              key: "memTotal" as const,
              label: "Installed",
              color: "var(--muted-foreground)",
              isDashed: true,
            },
          ]}
        />
      </ChartSection>

      <ChartSection
        title="Network"
        description="All interfaces together, without loopback and Docker's own."
      >
        {hasTraffic ? (
          <TimeChart
            name="Network traffic"
            view={view}
            from={from}
            to={to}
            isLive={isLive}
            format={formatRate}
            domain={[0, "auto"]}
            hasByteTicks
            series={[
              {
                key: "rx" as const,
                label: "Received",
                color: "var(--series-1)",
              },
              {
                key: "tx" as const,
                label: "Sent",
                color: "var(--series-2)",
                // Told apart from "Received" without colour.
                dash: "7 3",
              },
            ]}
          />
        ) : (
          <p className="text-sm text-muted-foreground">
            The agent found no network interface to measure.
          </p>
        )}
      </ChartSection>

      <ChartSection
        title="Disks"
        description={
          isLive
            ? "Each mounted file system that holds data, now and at most in the last 10 minutes."
            : "Each mounted file system that holds data, at the end of the range and at most within it."
        }
      >
        <DiskTable view={view} />
      </ChartSection>
    </div>
  )
}

function Figure({
  label,
  value,
  hint,
}: {
  label: string
  value: string
  hint?: string
}) {
  return (
    <div>
      <dt className="text-xs font-medium tracking-wider text-muted-foreground uppercase">
        {label}
      </dt>
      <dd className="font-heading text-base font-semibold whitespace-pre-wrap tabular-nums @xl/page:text-lg">
        {value}
      </dd>
      {hint ? <dd className="text-xs text-muted-foreground">{hint}</dd> : null}
    </div>
  )
}

function ChartSection({
  title,
  description,
  children,
}: {
  title: string
  description: string
  children: ReactNode
}) {
  const id = `metrics-${title.toLowerCase()}`

  return (
    <section aria-labelledby={id}>
      <h2 id={id} className="font-heading text-base font-semibold">
        {title}
      </h2>
      <p className="mb-3 text-sm text-muted-foreground">{description}</p>
      {children}
    </section>
  )
}

type Series = {
  key: "cpu" | "cpuMax" | "memUsed" | "memUsedMax" | "memTotal" | "rx" | "tx"
  label: string
  color: string
  /** A thin dashed line: a highest value or a limit, not the main line. */
  isDashed?: boolean
  /** A dash pattern for a main line that must differ from another one. */
  dash?: string
}

function TimeChart({
  view,
  from,
  to,
  isLive,
  format,
  domain,
  series,
  hasByteTicks = false,
  name,
}: {
  /** What the chart shows, for those who cannot see it. */
  name: string
  view: MetricsView
  from: number
  to: number
  isLive: boolean
  format: (value: number) => string
  domain: [number, number | "auto"]
  series: Series[]
  /** Round ticks in binary units, for charts of bytes. */
  hasByteTicks?: boolean
}) {
  const config: ChartConfig = Object.fromEntries(
    series.map((item) => [item.key, { label: item.label, color: item.color }])
  )
  const formatTime = timeFormatter(to - from)
  const ticks = hasByteTicks
    ? byteTicks(
        Math.max(
          0,
          ...view.points.flatMap((point) =>
            series.map((item) => point[item.key] ?? 0)
          )
        )
      )
    : undefined

  return (
    <figure
      aria-label={`${name} over time. The newest values are below the chart.`}
    >
      <ChartContainer config={config} className="aspect-auto h-48 w-full">
        <LineChart
          data={view.points}
          margin={{ top: 8, right: 8, bottom: 0, left: 0 }}
        >
          <CartesianGrid vertical={false} />
          <XAxis
            dataKey="t"
            type="number"
            scale="time"
            domain={[from, to]}
            allowDataOverflow
            tickFormatter={formatTime}
            tickLine={false}
            axisLine={false}
            minTickGap={48}
          />
          <YAxis
            domain={ticks ? [0, ticks[ticks.length - 1]] : domain}
            ticks={ticks}
            tickFormatter={format}
            tickLine={false}
            axisLine={false}
            width={80}
          />
          <ChartTooltip
            isAnimationActive={false}
            content={(props: TooltipContentProps) => (
              <PointTooltip
                {...props}
                series={series}
                format={format}
                isLive={isLive}
              />
            )}
          />
          {series.map((item) => (
            <Line
              key={item.key}
              dataKey={item.key}
              name={item.label}
              type="linear"
              stroke={item.color}
              strokeWidth={item.isDashed ? 1 : 2}
              strokeDasharray={item.isDashed ? "4 3" : item.dash}
              dot={false}
              activeDot={item.isDashed ? false : { r: 4 }}
              connectNulls={false}
              isAnimationActive={false}
            />
          ))}
        </LineChart>
      </ChartContainer>
      <figcaption className="mt-2 flex flex-wrap gap-x-5 gap-y-1 text-xs text-muted-foreground">
        {series.map((item) => (
          <span key={item.key} className="inline-flex items-center gap-2">
            <svg aria-hidden="true" width="16" height="4" className="shrink-0">
              <line
                x1="0"
                x2="16"
                y1="2"
                y2="2"
                stroke={item.color}
                strokeWidth={item.isDashed ? 1.5 : 2.5}
                strokeDasharray={item.isDashed ? "4 3" : item.dash}
              />
            </svg>
            {item.label}
            {lastValue(view, item.key, format)}
          </span>
        ))}
      </figcaption>
    </figure>
  )
}

/** ": 12%" after a legend entry, with the series' newest value. */
function lastValue(
  view: MetricsView,
  key: Series["key"],
  format: (value: number) => string
): string {
  for (let index = view.points.length - 1; index >= 0; index--) {
    const value = view.points[index][key]
    if (value !== null) {
      return `: ${format(value)}`
    }
  }

  return ""
}

function PointTooltip({
  active,
  payload,
  label,
  series,
  format,
  isLive,
}: TooltipContentProps & {
  series: Series[]
  format: (value: number) => string
  isLive: boolean
}) {
  if (!active || !payload?.length || typeof label !== "number") {
    return null
  }

  const point = payload[0].payload as Record<string, number | null>

  return (
    <div className="grid min-w-40 gap-1.5 border bg-background px-2.5 py-1.5 text-xs shadow-xl">
      <div className="font-medium">
        {new Date(label).toLocaleString(undefined, {
          dateStyle: "medium",
          timeStyle: isLive ? "medium" : "short",
        })}
      </div>
      {series.map((item) => {
        const value = point[item.key]

        return (
          <div
            key={item.key}
            className="flex items-center justify-between gap-4"
          >
            <span className="inline-flex items-center gap-1.5 text-muted-foreground">
              <span
                aria-hidden="true"
                className="h-0.5 w-3"
                style={{ backgroundColor: item.color }}
              />
              {item.label}
            </span>
            <span className="font-mono tabular-nums">
              {value === null || value === undefined
                ? "no data"
                : format(value)}
            </span>
          </div>
        )
      })}
    </div>
  )
}

/** Times on the axis: the clock for a day or less, the date beyond. */
function timeFormatter(span: number): (value: number) => string {
  const DAY = 86_400_000
  const format =
    span <= DAY
      ? new Intl.DateTimeFormat(undefined, {
          hour: "2-digit",
          minute: "2-digit",
        })
      : new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" })

  return (value) => format.format(value)
}

function DiskTable({ view }: { view: MetricsView }) {
  if (view.disks.length === 0) {
    return (
      <p className="text-sm text-muted-foreground">
        The agent found no file system to measure.
      </p>
    )
  }

  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>Mounted at</TableHead>
          <TableHead>Used</TableHead>
          <TableHead className="hidden @xl/page:table-cell">Highest</TableHead>
          <TableHead className="hidden @xl/page:table-cell">Size</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {view.disks.map((disk) => {
          const used = share(disk.used, disk.total)

          return (
            <TableRow key={disk.mount}>
              <TableCell
                className="max-w-40 truncate font-mono text-xs @3xl/page:max-w-md"
                title={disk.mount}
              >
                {disk.mount}
              </TableCell>
              <TableCell>
                <div className="flex items-center gap-3">
                  <span className="w-10 text-right tabular-nums">
                    {formatPercent(used)}
                  </span>
                  <div
                    className="hidden h-1.5 w-32 bg-muted @3xl/page:block"
                    role="meter"
                    aria-label={`${disk.mount} used`}
                    aria-valuemin={0}
                    aria-valuemax={100}
                    aria-valuenow={Math.round(used)}
                  >
                    <div
                      className="h-full bg-series-1"
                      style={{ width: `${Math.min(used, 100)}%` }}
                    />
                  </div>
                  <span className="text-muted-foreground tabular-nums">
                    {formatBytes(disk.used)}
                  </span>
                </div>
              </TableCell>
              <TableCell className="hidden text-muted-foreground tabular-nums @xl/page:table-cell">
                {formatPercent(share(disk.usedMax, disk.total))}
              </TableCell>
              <TableCell className="hidden text-muted-foreground tabular-nums @xl/page:table-cell">
                {formatBytes(disk.total)}
              </TableCell>
            </TableRow>
          )
        })}
      </TableBody>
    </Table>
  )
}
