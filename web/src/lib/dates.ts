/**
 * Days and times as the date pickers and the address hold them: a local
 * day is "2026-12-08", a local time of day "14:05:30".
 */

const pad = (value: number) => String(value).padStart(2, "0")

const DAY = /^(\d{4})-(\d{2})-(\d{2})$/
const TIME = /^(\d{2}):(\d{2})(?::(\d{2}))?$/

const dayLabel = new Intl.DateTimeFormat("en", { dateStyle: "medium" })

/** The local day of a moment, "2026-12-08". */
export function dayOfDate(date: Date): string {
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`
}

/** The local time of day of a moment, to the second, "14:05:30". */
export function timeOfDate(date: Date): string {
  return `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`
}

/** The start of a local day, or undefined when it is not a real day. */
export function dateOfDay(day: string): Date | undefined {
  const parts = DAY.exec(day)

  if (!parts) {
    return undefined
  }

  const [year, month, date] = parts.slice(1).map(Number)
  const result = new Date(year, month - 1, date)

  // new Date rolls 31 February over into March; such a day is not real.
  return result.getMonth() === month - 1 && result.getDate() === date
    ? result
    : undefined
}

/** A local day and time of day as one moment, or undefined. */
export function momentOf(day: string, time: string): Date | undefined {
  const date = dateOfDay(day)
  const parts = TIME.exec(time)

  if (!date || !parts) {
    return undefined
  }

  const [hours, minutes, seconds] = parts
    .slice(1)
    .map((part) => (part === undefined ? 0 : Number(part)))

  if (hours > 23 || minutes > 59 || seconds > 59) {
    return undefined
  }

  date.setHours(hours, minutes, seconds)

  return date
}

/** "8 Dec 2026", for a local day. */
export function dayText(day: string): string {
  const date = dateOfDay(day)

  return date ? dayLabel.format(date) : ""
}
