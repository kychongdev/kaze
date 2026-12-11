import type { UptimeCheck, UptimePoint } from "@/api/client"

const DAY_MS = 86_400_000

/**
 * A share of calls that succeeded: "99.95%". It is rounded down, so a
 * check that failed once never reads 100%.
 */
export function uptimeText(pct: number | undefined): string {
  if (pct === undefined) {
    return ""
  }

  if (pct >= 100) {
    return "100%"
  }

  return `${(Math.floor(pct * 100) / 100).toFixed(2)}%`
}

/** A time to answer: "240 ms", "1.2 s". */
export function responseText(ms: number | undefined): string {
  if (ms === undefined) {
    return ""
  }

  if (ms < 1000) {
    return `${Math.round(ms)} ms`
  }

  return `${(ms / 1000).toFixed(1)} s`
}

/** How often a check runs: "Every minute", "Every 30 seconds". */
export function intervalText(seconds: number): string {
  if (seconds % 3600 === 0) {
    return seconds === 3600 ? "Every hour" : `Every ${seconds / 3600} hours`
  }

  if (seconds % 60 === 0) {
    return seconds === 60 ? "Every minute" : `Every ${seconds / 60} minutes`
  }

  return `Every ${seconds} seconds`
}

/** How long something lasted: "45 seconds", "3 minutes", "2 hours", "5 days". */
export function lastedText(ms: number): string {
  const seconds = Math.max(0, Math.round(ms / 1000))

  if (seconds < 60) {
    return plural(seconds, "second")
  }

  if (seconds < 3600) {
    return plural(Math.floor(seconds / 60), "minute")
  }

  if (seconds < 48 * 3600) {
    return plural(Math.floor(seconds / 3600), "hour")
  }

  return plural(Math.floor(seconds / 86_400), "day")
}

/** Whether a certificate needs a look, and what to say about it. */
export type CertView = {
  text: string
  tone: "good" | "warn" | "bad"
}

/**
 * The certificate line of a check: how soon its certificate runs out, or
 * that the last call failed on it. Undefined when nothing is known.
 */
export function certOf(
  check: Pick<UptimeCheck, "cert_expires_at" | "cert_problem">,
  now = Date.now()
): CertView | undefined {
  if (check.cert_problem) {
    return { text: "Not valid", tone: "bad" }
  }

  return check.cert_expires_at
    ? certView(check.cert_expires_at, now)
    : undefined
}

/** How soon a certificate runs out, from now. */
export function certView(expiresAt: string, now = Date.now()): CertView {
  const left = Date.parse(expiresAt) - now
  const days = Math.floor(left / DAY_MS)

  if (left <= 0) {
    return { text: "Ran out", tone: "bad" }
  }

  if (days === 0) {
    const hours = Math.floor(left / 3_600_000)

    return {
      text:
        hours === 0
          ? "Runs out within the hour"
          : `Runs out in ${plural(hours, "hour")}`,
      tone: "bad",
    }
  }

  return {
    text: `${plural(days, "day")} left`,
    tone: days < 14 ? "warn" : "good",
  }
}

/**
 * The state of a check, for its mark and word. "failing" is a check that
 * failed but not often enough in a row to be down; "stale" one that Kaze
 * has not called for several intervals, whose state is out of date.
 */
export type CheckState = "up" | "down" | "off" | "unknown" | "failing" | "stale"

export function stateOf(check: UptimeCheck): CheckState {
  if (!check.is_enabled) {
    return "off"
  }

  if (check.is_stale) {
    return "stale"
  }

  if (!check.state && check.last_result && !check.last_result.is_up) {
    return "failing"
  }

  return check.state ?? "unknown"
}

/** A check's state as a mark's tone and a few words. */
export type StateView = {
  state: CheckState
  tone: "good" | "bad" | "warn" | "idle"
  text: string
}

export function stateView(check: UptimeCheck): StateView {
  const state = stateOf(check)

  switch (state) {
    case "up":
      return { state, tone: "good", text: "Up" }
    case "down":
      return { state, tone: "bad", text: "Down" }
    case "off":
      return { state, tone: "idle", text: "Off" }
    case "failing":
      return {
        state,
        tone: "warn",
        text: `Failing, ${Math.min(check.failures_in_row, check.failures_to_down)} of ${check.failures_to_down}`,
      }
    case "stale":
      return {
        state,
        tone: "idle",
        text: check.last_result
          ? `Not checked since ${clockText(check.last_result.at)}`
          : "Not checked yet",
      }
    default:
      return { state, tone: "idle", text: "Not checked yet" }
  }
}

/**
 * "14:02" for a time today, and "10 Dec, 14:02" for one before, in the
 * browser's time zone.
 */
export function clockText(at: string, now = Date.now()): string {
  const date = new Date(at)
  const time = date.toLocaleTimeString(undefined, {
    hour: "2-digit",
    minute: "2-digit",
  })

  if (new Date(now).toDateString() === date.toDateString()) {
    return time
  }

  return `${date.toLocaleDateString(undefined, { day: "numeric", month: "short" })}, ${time}`
}

/**
 * What an uptime percent is of: "of 1,412 calls", and that the check ran
 * for part of the time only when it made fewer calls than its interval
 * allows, because it was off or new.
 */
export function callsText(
  calls: number,
  periodSeconds: number,
  intervalSeconds: number
): string {
  const text = `of ${calls.toLocaleString("en-US")} ${calls === 1 ? "call" : "calls"}`
  const expected = periodSeconds / intervalSeconds

  return calls < expected * 0.9 ? `${text}, checked for part of the time` : text
}

/** What a check expects, in words: "GET, status 200 to 399, contains “ok”". */
export function expectsText(check: UptimeCheck): string {
  if (check.kind === "tcp") {
    return "Accepts a connection"
  }

  const parts = [
    `${check.method ?? "GET"}, status ${check.status_min ?? 200} to ${check.status_max ?? 399}`,
  ]

  if (check.must_contain) {
    parts.push(`contains “${check.must_contain}”`)
  }

  return parts.join(", ")
}

function plural(count: number, unit: string): string {
  return count === 1 ? `1 ${unit}` : `${count} ${unit}s`
}

/** A point of the response time chart. */
export type ChartPoint = {
  t: number
  ms: number | null
  max: number | null
  /** The share of calls that succeeded; null for a break in the line. */
  pct: number | null
}

/**
 * The points of the chart, with a break wherever two are further apart than
 * gapMs, so a time the check did not run is not drawn as a line.
 */
export function chartPoints(points: UptimePoint[], gapMs: number) {
  const data: ChartPoint[] = []

  for (const point of points) {
    const t = Date.parse(point.at)
    const previous = data.at(-1)

    if (previous && t - previous.t > gapMs) {
      data.push({ t: previous.t + 1, ms: null, max: null, pct: null })
    }

    data.push({
      t,
      ms: point.response_ms ?? null,
      max: point.response_ms_max ?? null,
      pct: point.uptime_pct,
    })
  }

  return data
}
