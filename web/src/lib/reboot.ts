import type { Server } from "@/api/client"

/** How long a server gets to come back before the page says so. */
export const REBOOT_LIMIT_MS = 5 * 60_000

/**
 * What the page knows of a reboot it asked for. Kaze answers before the
 * server goes down, so for a few seconds the server still shows as
 * online: it is back only once it was seen offline and then online again.
 */
export type RebootWatch = {
  /** When it was asked for; a timer from an earlier reboot checks it. */
  startedAt: number
  sawOffline: boolean
  /** Set once REBOOT_LIMIT_MS passed. */
  isLate: boolean
}

export type RebootPhase = "rebooting" | "late" | "back"

export function rebootPhase(
  watch: RebootWatch,
  status: Server["status"]
): RebootPhase {
  if (watch.sawOffline && status === "online") {
    return "back"
  }

  return watch.isLate ? "late" : "rebooting"
}

/** The watch after the server was seen in status, or the same one. */
export function seen(watch: RebootWatch, status: Server["status"]) {
  return !watch.sawOffline && status !== "online"
    ? { ...watch, sawOffline: true }
    : watch
}
