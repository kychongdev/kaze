/** What the audit log is narrowed to. Dates are local days, "2026-12-08". */
export type AuditFilter = {
  user?: string
  action?: string
  from?: string
  to?: string
}

const DAY = /^\d{4}-\d{2}-\d{2}$/

/** A local day from an address or a date field, or nothing when it is not one. */
export function dayOf(value: unknown): string | undefined {
  return typeof value === "string" &&
    DAY.test(value) &&
    !Number.isNaN(new Date(`${value}T00:00:00`).getTime())
    ? value
    : undefined
}

/**
 * The moments the API is asked for. "From" is the start of that local day
 * and "to" the end of it, so a range of one day shows the whole day.
 */
export function momentsOf(filter: AuditFilter): { from?: string; to?: string } {
  const from = filter.from ? new Date(`${filter.from}T00:00:00`) : undefined
  const to = filter.to ? new Date(`${filter.to}T23:59:59.999`) : undefined

  return { from: from?.toISOString(), to: to?.toISOString() }
}

/** Whether anything narrows the log. */
export function isFiltered(filter: AuditFilter): boolean {
  return Boolean(filter.user || filter.action || filter.from || filter.to)
}
