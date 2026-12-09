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

/** The actions of one area, the area itself first ("container.*"). */
export type ActionGroup = { value: string; items: string[] }

/**
 * The actions grouped by area, the part before the first dot. Each group
 * starts with the whole area, "container.*", which matches all of them.
 */
export function actionGroups(actions: string[]): ActionGroup[] {
  const byArea = new Map<string, string[]>()

  for (const action of actions) {
    const area = areaOf(action)
    const list = byArea.get(area) ?? [`${area}.*`]

    list.push(action)
    byArea.set(area, list)
  }

  return [...byArea.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([area, items]) => ({ value: areaName(area), items }))
}

/** How an action is shown in the filter: an area in words, an action as it is. */
export function actionLabel(action: string): string {
  return action.endsWith(".*")
    ? `Every ${action.slice(0, -2).replaceAll("_", " ")} action`
    : action
}

function areaOf(action: string): string {
  const dot = action.indexOf(".")

  return dot === -1 ? action : action.slice(0, dot)
}

/** "compose_project" → "Compose project". */
function areaName(area: string): string {
  const words = area.replaceAll("_", " ")

  return words.charAt(0).toUpperCase() + words.slice(1)
}
