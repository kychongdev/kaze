import { describe, expect, it } from "vitest"

import { dayOf, isFiltered, momentsOf } from "@/lib/audit"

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
