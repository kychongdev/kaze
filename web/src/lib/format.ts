const relative = new Intl.RelativeTimeFormat("en", { numeric: "auto" })
const absolute = new Intl.DateTimeFormat("en", {
  dateStyle: "medium",
  timeStyle: "short",
})

const STEPS: [
  limit: number,
  unit: Intl.RelativeTimeFormatUnit,
  size: number,
][] = [
  [60, "second", 1],
  [3600, "minute", 60],
  [86_400, "hour", 3600],
  [2_592_000, "day", 86_400],
  [31_536_000, "month", 2_592_000],
  [Infinity, "year", 31_536_000],
]

/** "3 minutes ago", "yesterday". Empty for a missing or broken date. */
export function timeAgo(value: string | undefined, now = Date.now()): string {
  const time = value ? Date.parse(value) : NaN
  if (Number.isNaN(time)) {
    return ""
  }

  const seconds = Math.round((time - now) / 1000)
  const distance = Math.abs(seconds)

  for (const [limit, unit, size] of STEPS) {
    if (distance < limit) {
      return relative.format(Math.round(seconds / size), unit)
    }
  }

  return ""
}

/** "8 Dec 2026, 10:30". Empty for a missing or broken date. */
export function dateTime(value: string | undefined): string {
  const time = value ? Date.parse(value) : NaN
  if (Number.isNaN(time)) {
    return ""
  }

  return absolute.format(time)
}

const zoneName = new Intl.DateTimeFormat("en", { timeZoneName: "short" })

/**
 * "8 Dec 2026, 10:30 GMT+1": dateTime with the browser's time zone named,
 * for times shown next to times in Kaze's own zone.
 */
export function zonedDateTime(value: string | undefined): string {
  const text = dateTime(value)
  if (text === "") {
    return ""
  }

  const zone = zoneName
    .formatToParts(Date.parse(value ?? ""))
    .find((part) => part.type === "timeZoneName")?.value

  return zone ? `${text} ${zone}` : text
}

/** The first 12 characters of a Docker ID, the way the Docker CLI shows it. */
export function shortId(id: string | undefined): string {
  return (id ?? "").replace(/^sha256:/, "").slice(0, 12)
}
