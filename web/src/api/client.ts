import createClient from "openapi-fetch"

import type { components, paths } from "./schema"

export type Schemas = components["schemas"]
export type Me = Schemas["Me"]
export type Server = Schemas["Server"]
export type Container = Schemas["Container"]
export type Group = Schemas["Group"]
export type EnrollmentToken = Schemas["EnrollmentToken"]
export type User = Schemas["User"]
export type Role = Schemas["Role"]
export type Permission = Schemas["Permission"]
export type Access = Schemas["Access"]
export type SetupLink = Schemas["SetupLink"]
export type AuditEntry = Schemas["AuditEntry"]
export type Preview = Schemas["Preview"]
export type ComposeProject = Schemas["ComposeProject"]
export type ComposeProjectDetail = Schemas["ComposeProjectDetail"]
export type ComposeVersion = Schemas["ComposeVersion"]
export type ComposeHook = Schemas["ComposeHook"]
export type ComposeRun = Schemas["ComposeRun"]
export type AlertChannel = Schemas["AlertChannel"]
export type AlertChannelKind = Schemas["AlertChannelKind"]
export type AlertRule = Schemas["AlertRule"]
export type AlertRuleKind = Schemas["AlertRuleKind"]
export type AlertEvent = Schemas["AlertEvent"]
export type AlertExclusion = Schemas["AlertExclusion"]
export type CleanupPlan = Schemas["CleanupPlan"]
export type CleanupPlanRequest = Schemas["CleanupPlanRequest"]
export type CleanupPlanUpdate = Schemas["CleanupPlanUpdate"]
export type CleanupPreview = Schemas["CleanupPreview"]
export type CleanupPreviews = Schemas["CleanupPreviews"]
export type CleanupRun = Schemas["CleanupRun"]
export type Backup = Schemas["Backup"]
export type BackupDestination = Schemas["BackupDestination"]
export type BackupDestinationRequest = Schemas["BackupDestinationRequest"]
export type BackupDestinationUpdate = Schemas["BackupDestinationUpdate"]
export type BackupMode = Schemas["BackupMode"]
export type BackupPlan = Schemas["BackupPlan"]
export type BackupPlanRequest = Schemas["BackupPlanRequest"]
export type BackupPlanUpdate = Schemas["BackupPlanUpdate"]
export type BackupRestore = Schemas["BackupRestore"]
export type BackupRun = Schemas["BackupRun"]
export type Registry = Schemas["Registry"]
export type RegistryTest = Schemas["RegistryTest"]
export type Volume = Schemas["Volume"]
export type UptimeCheck = Schemas["UptimeCheck"]
export type UptimeCheckDetail = Schemas["UptimeCheckDetail"]
export type UptimeCheckRequest = Schemas["UptimeCheckRequest"]
export type UptimeCheckUpdate = Schemas["UptimeCheckUpdate"]
export type UptimeOutage = Schemas["UptimeOutage"]
export type UptimePoint = Schemas["UptimePoint"]
export type UptimeResult = Schemas["UptimeResult"]
export type OpenTerminal = Schemas["OpenTerminal"]

/** Where the API lives. The dashboard is served from the same origin. */
export const API_BASE = "/api/v1"

export const api = createClient<paths>({ baseUrl: API_BASE })

/**
 * An answer from the API that is not a success. `detail` is the sentence the
 * API wrote for people; it is safe to show as it is.
 */
export class ApiError extends Error {
  readonly status: number
  readonly detail: string

  constructor(status: number, detail: string) {
    super(detail || `The server answered ${status}.`)
    this.name = "ApiError"
    this.status = status
    this.detail = detail
  }
}

type Result<T> = { data?: T; error?: unknown; response: Response }

/** Turns an openapi-fetch result into its data, or throws an ApiError. */
export async function unwrap<T>(request: Promise<Result<T>>): Promise<T> {
  let result: Result<T>

  try {
    result = await request
  } catch {
    // fetch itself failed: no network, or the server is not there.
    throw new ApiError(0, "Kaze could not be reached. Check your connection.")
  }

  if (!result.response.ok) {
    throw new ApiError(result.response.status, detailOf(result.error))
  }

  return result.data as T
}

/** Reads the `detail` of an RFC 9457 problem document, if there is one. */
export function detailOf(problem: unknown): string {
  if (typeof problem === "object" && problem !== null && "detail" in problem) {
    const detail = (problem as { detail: unknown }).detail
    if (typeof detail === "string") {
      return detail
    }
  }

  return ""
}

/** What to show a person for any thrown value. */
export function messageOf(error: unknown): string {
  if (error instanceof ApiError) {
    return error.message
  }

  return "Something went wrong. Try again."
}

export function isStatus(error: unknown, status: number): boolean {
  return error instanceof ApiError && error.status === status
}

/** Whether the user holds a permission, for one group or for any group. */
export function can(me: Me, permission: string, groupId?: string): boolean {
  const access = me.access

  if (access.superadmin || access.all_groups.includes(permission)) {
    return true
  }

  return access.groups.some(
    (group) =>
      (groupId === undefined || group.group_id === groupId) &&
      group.permissions.includes(permission)
  )
}
