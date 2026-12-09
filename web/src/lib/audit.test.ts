import { describe, expect, it } from "vitest"

import {
  actionGroups,
  actionLabel,
  dayOf,
  isFiltered,
  momentsOf,
} from "@/lib/audit"

describe("dayOf", () => {
  it("keeps a real day", () => {
    expect(dayOf("2026-12-08")).toBe("2026-12-08")
  })

  it.each([undefined, 5, "", "yesterday", "2026-12-08T10:00", "2026-13-40"])(
    "drops %s",
    (value) => {
      expect(dayOf(value)).toBeUndefined()
    }
  )
})

describe("momentsOf", () => {
  it("covers whole local days", () => {
    const { from, to } = momentsOf({ from: "2026-12-08", to: "2026-12-08" })

    expect(new Date(from!).getTime()).toBe(
      new Date(2026, 11, 8, 0, 0, 0, 0).getTime()
    )
    expect(new Date(to!).getTime()).toBe(
      new Date(2026, 11, 8, 23, 59, 59, 999).getTime()
    )
  })

  it("leaves an open end open", () => {
    expect(momentsOf({})).toEqual({ from: undefined, to: undefined })
  })
})

describe("isFiltered", () => {
  it("is false for an empty filter", () => {
    expect(isFiltered({})).toBe(false)
  })

  it("is true when anything is set", () => {
    expect(isFiltered({ action: "auth.login" })).toBe(true)
  })
})

describe("actionGroups", () => {
  it("groups actions by area, the whole area first", () => {
    expect(
      actionGroups([
        "container.start",
        "access.ListUsers",
        "container.stop",
        "compose_project.deploy",
      ])
    ).toEqual([
      { value: "Access", items: ["access.*", "access.ListUsers"] },
      {
        value: "Compose project",
        items: ["compose_project.*", "compose_project.deploy"],
      },
      {
        value: "Container",
        items: ["container.*", "container.start", "container.stop"],
      },
    ])
  })

  it("names a whole area in words", () => {
    expect(actionLabel("compose_project.*")).toBe(
      "Every compose project action"
    )
    expect(actionLabel("container.start")).toBe("container.start")
  })
})
