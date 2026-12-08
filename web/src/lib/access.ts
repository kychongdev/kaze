import type { Access } from "@/api/client"

/** Stands for "every group" where a group ID is expected. */
export const EVERY_GROUP = "all"

/** One entry of a user's access is identified by what it gives and where. */
export function keyOf(what: string, groupId: string | undefined): string {
  return `${what}@${groupId ?? EVERY_GROUP}`
}

/**
 * A text that is the same for the same access, whatever order its entries
 * are in. Two accesses are equal exactly when their fingerprints are.
 */
export function fingerprint(access: Access): string {
  return JSON.stringify({
    roles: access.roles.map((row) => keyOf(row.role_id, row.group_id)).sort(),
    permissions: access.permissions
      .map((row) => keyOf(row.permission, row.group_id))
      .sort(),
  })
}
