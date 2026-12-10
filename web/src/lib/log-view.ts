/** How many lines the log can be opened with. */
export const LINE_CHOICES = [100, 500, 1000, 5000, 10_000] as const
export const DEFAULT_LINES = 500
/** How many lines Previous and Next add. */
export const PAGE_LINES = 1000
/** At most this many lines are kept on screen. */
export const MAX_LINES = 10_000

/**
 * Which part of a container's log is shown, as the page's address holds it.
 * With since and until the log shows that range; without them it follows
 * live.
 */
export type LogView = {
  lines?: number
  since?: string
  until?: string
  stamps?: boolean
}

/** The part of an address that is a usable log view. The rest is dropped. */
export function logViewOf(search: Record<string, unknown>): LogView {
  const lines = Number(search.lines)
  const since = momentOf(search.since)
  const until = momentOf(search.until)
  const hasRange =
    since !== undefined &&
    until !== undefined &&
    Date.parse(since) < Date.parse(until)

  return {
    lines: (LINE_CHOICES as readonly number[]).includes(lines)
      ? lines
      : undefined,
    since: hasRange ? since : undefined,
    until: hasRange ? until : undefined,
    // Times are shown unless the address says not to.
    stamps:
      search.stamps === false || search.stamps === "false" ? false : undefined,
  }
}

function momentOf(value: unknown): string | undefined {
  return typeof value === "string" && !Number.isNaN(Date.parse(value))
    ? value
    : undefined
}

/** One line of the log on screen. */
export type LogLine = {
  id: number
  stream: "stdout" | "stderr"
  /** Docker's timestamp, as Docker wrote it, to the nanosecond; or "". */
  at: string
  text: string
}

const STAMP = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/

/** Splits Docker's timestamp from the front of a line. */
export function splitStamp(raw: string): { at: string; text: string } {
  const space = raw.indexOf(" ")
  const stamp = space === -1 ? raw : raw.slice(0, space)

  if (!STAMP.test(stamp)) {
    return { at: "", text: raw }
  }

  return { at: stamp, text: space === -1 ? "" : raw.slice(space + 1) }
}

/**
 * The lines of a page that are not on screen yet. A page starts or ends at
 * the timestamp of the line it was asked from, and Docker includes that
 * time, so the lines at that edge may be there already.
 */
export function withoutShown(
  page: LogLine[],
  shown: LogLine[],
  edge: string
): LogLine[] {
  const atEdge = new Map<string, number>()

  for (const line of shown) {
    if (line.at === edge) {
      const key = `${line.stream} ${line.text}`

      atEdge.set(key, (atEdge.get(key) ?? 0) + 1)
    }
  }

  return page.filter((line) => {
    if (line.at !== edge) {
      return true
    }

    const key = `${line.stream} ${line.text}`
    const count = atEdge.get(key) ?? 0

    if (count === 0) {
      return true
    }

    atEdge.set(key, count - 1)

    return false
  })
}

const pad = (value: number, size = 2) => String(value).padStart(size, "0")

/**
 * A line's timestamp in local time, to the millisecond:
 * "2026-12-08 14:05:30.123". Empty when the line has none.
 */
export function stampText(at: string): string {
  const time = Date.parse(at)

  if (!at || Number.isNaN(time)) {
    return ""
  }

  const date = new Date(time)

  return (
    `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ` +
    `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}` +
    `.${pad(date.getMilliseconds(), 3)}`
  )
}
