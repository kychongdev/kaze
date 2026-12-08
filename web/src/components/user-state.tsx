import type { User } from "@/api/client"

/**
 * Where a user's account stands, in words. It is text only: a column of
 * colored marks would say less than the three different phrases do.
 */
export function userState(user: User): string {
  if (user.disabled) {
    return "Disabled"
  }

  return user.ready ? "Active" : "Waiting for setup"
}
