import type { Schemas } from "@/api/client"

export type MetricsSample = Schemas["MetricsSample"]
export type MetricsHistory = Schemas["MetricsHistory"]

/** The time ranges a person can look at. "live" is the last 10 minutes, as they happen. */
export const METRICS_RANGES = ["live", "1h", "24h", "7d", "30d", "1y"] as const
export type MetricsRange = (typeof METRICS_RANGES)[number]

const MINUTE = 60_000
const HOUR = 60 * MINUTE
const DAY = 24 * HOUR

/** How far back each range reaches, in milliseconds. */
export const RANGE_SPAN: Record<MetricsRange, number> = {
  live: 10 * MINUTE,
  "1h": HOUR,
  "24h": DAY,
  "7d": 7 * DAY,
  "30d": 30 * DAY,
  "1y": 365 * DAY,
}

export const RANGE_LABEL: Record<MetricsRange, string> = {
  live: "Live",
  "1h": "1 hour",
  "24h": "24 hours",
  "7d": "7 days",
  "30d": "30 days",
  "1y": "1 year",
}

/** The time between two points of each resolution the API answers with. */
const STEP: Record<MetricsHistory["resolution"], number> = {
  raw: 5_000,
  minute: MINUTE,
  hour: HOUR,
}

/**
 * One moment of every chart. Values are null where the server sent nothing,
 * so a line has a gap there instead of a straight jump across it.
 */
export type MetricsPoint = {
  /** Milliseconds since 1970. */
  t: number
  cpu: number | null
  cpuMax: number | null
  memUsed: number | null
  memUsedMax: number | null
  memTotal: number | null
  /** Received and sent, bytes per second, all interfaces together. */
  rx: number | null
  tx: number | null
}

/** One mounted file system: how full it is at the end of the range, and at most. */
export type DiskRow = {
  mount: string
  used: number
  usedMax: number
  total: number
}

/** What the charts show. */
export type MetricsView = {
  points: MetricsPoint[]
  disks: DiskRow[]
  /** The newest host values, for the figures above the charts. */
  latest: {
    at: string
    cpu: number
    load1: number
    load5: number
    load15: number
    memUsed: number
    memTotal: number
    swapUsed: number
    swapTotal: number
  } | null
  /** Milliseconds between two points: a longer pause is a gap. */
  step: number
}

const EMPTY: MetricsView = { points: [], disks: [], latest: null, step: 5_000 }

/** The view of samples received live, oldest first. */
export function viewOfSamples(samples: MetricsSample[]): MetricsView {
  if (samples.length === 0) {
    return EMPTY
  }

  const points = samples.map((sample) => {
    const rx = sample.nets.reduce((sum, net) => sum + net.rx_bps, 0)
    const tx = sample.nets.reduce((sum, net) => sum + net.tx_bps, 0)

    return {
      t: Date.parse(sample.at),
      cpu: sample.cpu_percent,
      cpuMax: sample.cpu_percent,
      memUsed: sample.mem_used,
      memUsedMax: sample.mem_used,
      memTotal: sample.mem_total,
      rx: sample.nets.length > 0 ? rx : null,
      tx: sample.nets.length > 0 ? tx : null,
    }
  })

  const last = samples[samples.length - 1]
  const disks = new Map<string, DiskRow>()

  for (const sample of samples) {
    for (const disk of sample.disks) {
      const before = disks.get(disk.mount)

      disks.set(disk.mount, {
        mount: disk.mount,
        used: disk.used,
        usedMax: Math.max(before?.usedMax ?? 0, disk.used),
        total: disk.total,
      })
    }
  }

  return {
    points: withGaps(points, STEP.raw),
    // Only the file systems the server still has.
    disks: last.disks.map(
      (disk) => disks.get(disk.mount) ?? { ...disk, usedMax: disk.used }
    ),
    latest: {
      at: last.at,
      cpu: last.cpu_percent,
      load1: last.load1,
      load5: last.load5,
      load15: last.load15,
      memUsed: last.mem_used,
      memTotal: last.mem_total,
      swapUsed: last.swap_used,
      swapTotal: last.swap_total,
    },
    step: STEP.raw,
  }
}

/** The view of a history the API returned. */
export function viewOfHistory(history: MetricsHistory): MetricsView {
  if (history.host.length === 0) {
    return { ...EMPTY, step: STEP[history.resolution] }
  }

  const traffic = new Map<number, { rx: number; tx: number }>()

  for (const series of history.nets) {
    for (const point of series.points) {
      const t = Date.parse(point.at)
      const sum = traffic.get(t) ?? { rx: 0, tx: 0 }

      sum.rx += point.rx_bps
      sum.tx += point.tx_bps
      traffic.set(t, sum)
    }
  }

  const points = history.host.map((point) => {
    const t = Date.parse(point.at)

    return {
      t,
      cpu: point.cpu_percent,
      cpuMax: point.cpu_percent_max,
      memUsed: point.mem_used,
      memUsedMax: point.mem_used_max,
      memTotal: point.mem_total,
      rx: traffic.get(t)?.rx ?? null,
      tx: traffic.get(t)?.tx ?? null,
    }
  })

  const last = history.host[history.host.length - 1]
  const step = STEP[history.resolution]

  return {
    points: withGaps(points, step),
    disks: history.disks.map((series) => {
      const end = series.points[series.points.length - 1]

      return {
        mount: series.mount,
        used: end.used,
        usedMax: Math.max(...series.points.map((point) => point.used_max)),
        total: end.total,
      }
    }),
    latest: {
      at: last.at,
      cpu: last.cpu_percent,
      load1: last.load1,
      load5: last.load5,
      load15: last.load15,
      memUsed: last.mem_used,
      memTotal: last.mem_total,
      swapUsed: last.swap_used,
      swapTotal: last.swap_total,
    },
    step,
  }
}

/**
 * Puts an empty point into every pause longer than three steps, where the
 * server was offline or Kaze was not running.
 */
export function withGaps(points: MetricsPoint[], step: number): MetricsPoint[] {
  const result: MetricsPoint[] = []

  for (const point of points) {
    const before = result[result.length - 1]

    if (before !== undefined && point.t - before.t > 3 * step) {
      result.push({
        t: before.t + step,
        cpu: null,
        cpuMax: null,
        memUsed: null,
        memUsedMax: null,
        memTotal: null,
        rx: null,
        tx: null,
      })
    }

    result.push(point)
  }

  return result
}

/**
 * Adds a sample that arrived live and drops those older than the live
 * range. A sample not newer than the last one is one the stream sent again
 * after a reconnect, and is skipped.
 */
export function addLive(
  samples: MetricsSample[],
  sample: MetricsSample
): MetricsSample[] {
  const last = samples[samples.length - 1]

  if (last !== undefined && Date.parse(sample.at) <= Date.parse(last.at)) {
    return samples
  }

  return keepLive([...samples, sample], Date.parse(sample.at))
}

/** Drops live samples older than the live range, keeping the newest. */
export function keepLive(
  samples: MetricsSample[],
  now: number
): MetricsSample[] {
  const oldest = now - RANGE_SPAN.live

  return samples.filter((sample) => Date.parse(sample.at) >= oldest)
}

/** A live sample counts as fresh for this long after it arrived. */
export const FRESH_MS = 20_000
/** A clock this far behind is said to be behind, not just late. */
const CLOCK_BEHIND_MS = 60_000

/**
 * Where the live time axis ends. The points carry the server's clock and
 * "now" is the browser's, and the two differ.
 *
 * - A sample newer than the browser's clock must not fall off the right.
 * - A server whose clock is minutes behind still sends fresh samples; its
 *   points would all lie left of the window and leave it empty. The axis
 *   then follows the server's clock, and `behindMs` says by how much.
 * - A server that stopped sending keeps the axis on the browser's clock, so
 *   the gap since its last sample shows.
 */
export function liveAxis(
  now: number,
  newestAt: number,
  receivedAt: number
): { to: number; behindMs: number | null } {
  const isFresh = now - receivedAt <= FRESH_MS
  const behind = now - newestAt

  if (isFresh && behind > CLOCK_BEHIND_MS) {
    return { to: newestAt, behindMs: behind }
  }

  return { to: Math.max(now, newestAt), behindMs: null }
}

/** "3 minutes", "1 hour", "40 seconds": a length of time in plain words. */
export function spanWords(ms: number): string {
  const seconds = Math.round(Math.abs(ms) / 1000)
  const [count, unit] =
    seconds < 90
      ? [seconds, "second"]
      : seconds < 5400
        ? [Math.round(seconds / 60), "minute"]
        : [Math.round(seconds / 3600), "hour"]

  return `${count} ${unit}${count === 1 ? "" : "s"}`
}

const UNITS = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"]

/**
 * "1.5 GiB". Binary units, the way `free` and `df -h` count, with three
 * significant digits at most and no trailing zeros.
 */
export function formatBytes(value: number): string {
  let size = Math.max(value, 0)
  let unit = 0

  while (size >= 1024 && unit < UNITS.length - 1) {
    size /= 1024
    unit++
  }

  const digits = unit === 0 || size >= 100 ? 0 : size >= 10 ? 1 : 2

  return `${Number(size.toFixed(digits))} ${UNITS[unit]}`
}

/** The steps an axis of bytes may take, within one unit. */
const NICE_STEPS = [1, 2, 4, 8, 16, 32, 64, 128, 256, 512]

/**
 * Round ticks for an axis of bytes from 0 to at least `max`: whole steps of
 * a binary unit, such as 0, 4, 8, 12 and 16 GiB, at most five of them past 0.
 */
export function byteTicks(max: number): number[] {
  if (!(max > 0)) {
    return [0, 1024]
  }

  for (let unit = 1; ; unit *= 1024) {
    for (const step of NICE_STEPS) {
      const size = step * unit

      if (max / size <= 5 || unit >= 1024 ** 5) {
        const count = Math.max(Math.ceil(max / size), 1)

        return Array.from({ length: count + 1 }, (_, index) => index * size)
      }
    }
  }
}

/** "1.5 MiB/s". */
export function formatRate(value: number): string {
  return `${formatBytes(value)}/s`
}

/** "42%". */
export function formatPercent(value: number): string {
  return `${Math.round(value)}%`
}

/** The share of `total` that `used` is, as a percentage; 0 when there is no total. */
export function share(used: number, total: number): number {
  return total > 0 ? (used / total) * 100 : 0
}
