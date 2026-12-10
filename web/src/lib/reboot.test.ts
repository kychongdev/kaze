import { describe, expect, it } from "vitest"

import { rebootPhase, seen, type RebootWatch } from "@/lib/reboot"

const asked: RebootWatch = { startedAt: 1, sawOffline: false, isLate: false }

describe("rebootPhase", () => {
  it("is not back while the server has not gone down yet", () => {
    expect(rebootPhase(asked, "online")).toBe("rebooting")
  })

  it("is back once the server went down and came up again", () => {
    const down = seen(asked, "offline")

    expect(rebootPhase(down, "offline")).toBe("rebooting")
    expect(rebootPhase(seen(down, "online"), "online")).toBe("back")
  })

  it("says it is late, until the server is back", () => {
    const late = { ...asked, isLate: true }

    expect(rebootPhase(late, "online")).toBe("late")
    expect(rebootPhase(late, "offline")).toBe("late")
    expect(rebootPhase(seen(late, "offline"), "online")).toBe("back")
  })
})

describe("seen", () => {
  it("keeps the same watch when nothing changed", () => {
    expect(seen(asked, "online")).toBe(asked)

    const down = seen(asked, "agent_outdated")
    expect(down.sawOffline).toBe(true)
    expect(seen(down, "offline")).toBe(down)
  })
})
