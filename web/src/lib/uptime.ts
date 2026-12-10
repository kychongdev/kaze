import type { UptimeCheck } from "@/api/client"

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

/** How soon a certificate runs out, from now. */
export function certView(expiresAt: string, now = Date.now()): CertView {
  const left = Date.parse(expiresAt) - now
  const days = Math.floor(left / DAY_MS)

  if (left <= 0) {
    return { text: "Ran out", tone: "bad" }
  }

  if (days === 0) {
    return { text: "Runs out today", tone: "bad" }
  }

  return {
    text: `${plural(days, "day")} left`,
    tone: days < 14 ? "warn" : "good",
  }
}

/** The state of a check, for its mark and word. */
export type CheckState = "up" | "down" | "off" | "unknown"

export function stateOf(check: UptimeCheck): CheckState {
  if (!check.is_enabled) {
    return "off"
  }

  return check.state ?? "unknown"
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
