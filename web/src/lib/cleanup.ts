import type { CleanupPlanRequest, CleanupRun } from "@/api/client"
import { formatBytes } from "@/lib/metrics"

export const WEEKDAYS = [
  "Sunday",
  "Monday",
  "Tuesday",
  "Wednesday",
  "Thursday",
  "Friday",
  "Saturday",
] as const

const pad = (value: number) => String(value).padStart(2, "0")

/** "03:00" for 180 minutes after midnight. */
export function clockText(minuteOfDay: number): string {
  return `${pad(Math.floor(minuteOfDay / 60))}:${pad(minuteOfDay % 60)}`
}

/** 180 for "03:00"; undefined for anything else. */
export function minuteOf(clock: string): number | undefined {
  const match = /^(\d{2}):(\d{2})/.exec(clock)
  if (!match) {
    return undefined
  }

  const hours = Number(match[1])
  const minutes = Number(match[2])

  return hours < 24 && minutes < 60 ? hours * 60 + minutes : undefined
}

/** "Every day at 03:00" or "Sundays at 03:00". */
export function scheduleText(
  plan: Pick<CleanupPlanRequest, "frequency" | "weekday" | "minute_of_day">
): string {
  const at = clockText(plan.minute_of_day)

  if (plan.frequency === "weekly" && plan.weekday !== undefined) {
    return `${WEEKDAYS[plan.weekday]}s at ${at}`
  }

  return `Every day at ${at}`
}

const daysText = (days: number) =>
  days === 0
    ? ""
    : days === 1
      ? " older than a day"
      : ` older than ${days} days`

/** What a plan removes, in a sentence. */
export function removesText(
  plan: Pick<
    CleanupPlanRequest,
    | "container_days"
    | "image_days"
    | "all_images"
    | "build_cache_days"
    | "networks"
  >
): string {
  const parts: string[] = []

  if (plan.container_days !== undefined) {
    parts.push(
      plan.container_days === 0
        ? "stopped containers"
        : `containers stopped${daysText(plan.container_days).replace(" older than", " for more than")}`
    )
  }

  if (plan.image_days !== undefined) {
    parts.push(
      `${plan.all_images ? "unused images" : "untagged images"}${daysText(plan.image_days)}`
    )
  }

  if (plan.build_cache_days !== undefined) {
    parts.push(
      plan.build_cache_days === 0
        ? "build cache"
        : `build cache unused for ${plan.build_cache_days === 1 ? "a day" : `${plan.build_cache_days} days`}`
    )
  }

  if (plan.networks) {
    parts.push("unused networks")
  }

  const text = parts.join(", ")

  return text.charAt(0).toUpperCase() + text.slice(1)
}

const counted = (count: number, one: string, many: string) =>
  count === 1 ? `1 ${one}` : `${count} ${many}`

/** Where a run is, or what it removed, in a sentence. */
export function runText(run: CleanupRun): string {
  if (!run.started_at) {
    return "Waiting for the server to be online"
  }

  if (!run.ended_at) {
    return "Running"
  }

  const parts = [
    run.removed.containers.length > 0
      ? counted(run.removed.containers.length, "container", "containers")
      : "",
    run.removed.images.length > 0
      ? counted(run.removed.images.length, "image", "images")
      : "",
    run.removed.networks.length > 0
      ? counted(run.removed.networks.length, "network", "networks")
      : "",
    run.removed.build_cache > 0
      ? counted(
          run.removed.build_cache,
          "build cache entry",
          "build cache entries"
        )
      : "",
  ].filter(Boolean)

  if (parts.length === 0) {
    return "Nothing to remove"
  }

  const freed =
    run.space_reclaimed > 0 ? `, ${formatBytes(run.space_reclaimed)} freed` : ""

  return `Removed ${parts.join(", ")}${freed}`
}
