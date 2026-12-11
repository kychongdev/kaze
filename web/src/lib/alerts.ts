import type { AlertExclusion, AlertRule, AlertRuleKind } from "@/api/client"

/** Whether rules of a kind watch the containers of servers. */
export function isContainerKind(kind: AlertRuleKind): boolean {
  return (
    kind === "container_down" ||
    kind === "container_restarting" ||
    kind === "container_unhealthy" ||
    isUsageKind(kind)
  )
}

/** Whether rules of a kind judge what a container uses, from readings. */
export function isUsageKind(kind: AlertRuleKind): boolean {
  return kind === "container_memory" || kind === "container_cpu"
}

/**
 * "Kaze reads 12 running containers every 30 seconds for this rule.", or
 * for a rule that takes no readings, "It covers 12 running containers now."
 */
export function measuredText(
  containers: number,
  serversUnknown: number,
  isReading = true
): string {
  const things =
    containers === 1
      ? "1 running container"
      : `${containers} running containers`
  const counted = isReading
    ? `Kaze reads ${things} every 30 seconds for this rule.`
    : `It covers ${things} now.`

  if (serversUnknown === 0) {
    return counted
  }

  return `${counted} ${serversUnknown === 1 ? "1 server is" : `${serversUnknown} servers are`} not counted: Kaze has not seen their containers yet.`
}

/** Where a container is, as the watch switch needs it. */
export interface WatchTarget {
  serverId: string
  groupId: string
  /** The container's name, or none for a whole Compose project. */
  name?: string
  /** Its Compose project; empty or none if it has none. */
  project?: string
}

/** What the watch switch says of a container or a project. */
export interface WatchState {
  /** Whether container rules look at it. */
  isWatched: boolean
  /** Set when the container is left alone because its project is. */
  isOffByProject: boolean
  /** The rules that look at it while it is watched. */
  rules: AlertRule[]
}

/** Whether a rule looks at the container or the project. */
function covers(rule: AlertRule, target: WatchTarget): boolean {
  if (!rule.is_enabled || !isContainerKind(rule.kind)) {
    return false
  }

  if (rule.server_id) {
    if (rule.server_id !== target.serverId) {
      return false
    }
  } else if (rule.group_id && rule.group_id !== target.groupId) {
    return false
  }

  if (rule.container_name !== undefined) {
    return target.name !== undefined && rule.container_name === target.name
  }

  if (rule.project !== undefined) {
    return rule.project === target.project
  }

  return true
}

/**
 * Whether container rules look at a container, or at the containers of a
 * project, and which rules do.
 */
export function watchStateOf(
  target: WatchTarget,
  rules: AlertRule[],
  exclusions: AlertExclusion[]
): WatchState {
  const isOffByProject =
    target.name !== undefined &&
    !!target.project &&
    exclusions.some((item) => item.project === target.project)
  const isOff =
    target.name !== undefined
      ? exclusions.some((item) => item.container_name === target.name)
      : exclusions.some((item) => item.project === target.project)
  const isWatched = !isOff && !isOffByProject

  return {
    isWatched,
    isOffByProject,
    rules: isWatched ? rules.filter((rule) => covers(rule, target)) : [],
  }
}

/** "Watched by 2 rules", "No rule watches containers here yet". */
export function watchText(state: WatchState, what: string): string {
  if (state.isOffByProject) {
    return "Its Compose project is left alone, so this container is too."
  }

  if (!state.isWatched) {
    return `Container rules leave this ${what} alone.`
  }

  switch (state.rules.length) {
    case 0:
      return `No rule covers this ${what} yet.`
    case 1:
      return `Watched by ${state.rules[0].name}.`
    default:
      return `Watched by ${state.rules.length} rules.`
  }
}
