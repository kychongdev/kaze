import type { Server } from "@/api/client"

/** How long a server gets to come back before the page says so. */
export const REBOOT_LIMIT_MS = 5 * 60_000

/**
 * What the page knows of a reboot it asked for. The server is back once
 * its agent is online on a connection that began after the reboot was
 * asked for: connected_since then differs from the one noted at the click.
 * That needs no sight of the server offline, which a page in a hidden tab
 * does not poll for, and no comparison of the browser's clock with Kaze's.
 */
export type RebootWatch = {
  /** When it was asked for; a timer from an earlier reboot checks it. */
  startedAt: number
  /** The agent's connected_since when the reboot was asked for. */
  connectedSince: string | undefined
  /** Set once the server was back; it stays, whatever follows. */
  isBack: boolean
  /** Set once REBOOT_LIMIT_MS passed while it was not back. */
  isLate: boolean
}

export type RebootPhase = "rebooting" | "late" | "back"

type Seen = Pick<Server, "status" | "connected_since">

export function startWatch(
  startedAt: number,
  connectedSince: string | undefined
): RebootWatch {
  return { startedAt, connectedSince, isBack: false, isLate: false }
}

/** The watch after the server was seen as it is now, or the same one. */
export function seen(watch: RebootWatch, server: Seen): RebootWatch {
  const isBack =
    server.status === "online" &&
    server.connected_since !== undefined &&
    server.connected_since !== watch.connectedSince

  return !watch.isBack && isBack ? { ...watch, isBack: true } : watch
}

/** The watch once the time limit passed: late, unless it is back. */
export function timedOut(watch: RebootWatch): RebootWatch {
  return watch.isBack ? watch : { ...watch, isLate: true }
}

export function rebootPhase(watch: RebootWatch): RebootPhase {
  if (watch.isBack) {
    return "back"
  }

  return watch.isLate ? "late" : "rebooting"
}
