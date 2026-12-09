import { describe, expect, it } from "vitest"

import { dateOfDay, dayOfDate, momentOf, timeOfDate } from "./dates"

describe("dates", () => {
  it("turns a moment into a local day and time and back", () => {
    const moment = new Date(2026, 11, 8, 14, 5, 30)

    expect(dayOfDate(moment)).toBe("2026-12-08")
    expect(timeOfDate(moment)).toBe("14:05:30")
    expect(momentOf("2026-12-08", "14:05:30")?.getTime()).toBe(moment.getTime())
  })

  it("takes a time without seconds", () => {
    expect(momentOf("2026-12-08", "14:05")?.getSeconds()).toBe(0)
  })

  it("refuses days and times that do not exist", () => {
    expect(dateOfDay("2026-02-31")).toBeUndefined()
    expect(dateOfDay("08/12/2026")).toBeUndefined()
    expect(momentOf("2026-12-08", "25:00")).toBeUndefined()
    expect(momentOf("2026-12-08", "")).toBeUndefined()
  })
})
