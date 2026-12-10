import { describe, expect, it } from "vitest"

import {
  rebootPhase,
  seen,
  startWatch,
  timedOut,
  type RebootWatch,
} from "@/lib/reboot"

const before = "2026-12-10T10:00:00Z"
const after = "2026-12-10T10:01:30Z"
const asked: RebootWatch = startWatch(1, before)

describe("rebootPhase", () => {
  it("is not back while the agent is still on its old connection", () => {
    const stillUp = seen(asked, { status: "online", connected_since: before })

    expect(stillUp).toBe(asked)
    expect(rebootPhase(stillUp)).toBe("rebooting")
    expect(
      rebootPhase(
        seen(asked, { status: "offline", connected_since: undefined })
      )
    ).toBe("rebooting")
  })

  it("is back on a new connection, without having seen it offline", () => {
    // A hidden tab does not poll, so the page can miss the time offline.
    const back = seen(asked, { status: "online", connected_since: after })

    expect(rebootPhase(back)).toBe("back")
  })

  it("is late once the limit passed, and back if the server comes later", () => {
    const late = timedOut(asked)

    expect(rebootPhase(late)).toBe("late")
    expect(
      rebootPhase(seen(late, { status: "online", connected_since: after }))
    ).toBe("back")
  })

  it("stays back after the limit, and when the server goes away later", () => {
    const back = seen(asked, { status: "online", connected_since: after })
    const later = seen(timedOut(back), {
      status: "offline",
      connected_since: undefined,
    })

    expect(rebootPhase(later)).toBe("back")
  })
})
