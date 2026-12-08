import { describe, expect, it } from "vitest"

import { dateTime, shortId, timeAgo } from "./format"

const NOW = Date.parse("2026-12-08T12:00:00Z")

describe("timeAgo", () => {
  it.each([
    ["2026-12-08T11:59:30Z", "30 seconds ago"],
    ["2026-12-08T11:57:00Z", "3 minutes ago"],
    ["2026-12-08T09:00:00Z", "3 hours ago"],
    ["2026-12-07T12:00:00Z", "yesterday"],
    ["2026-11-08T12:00:00Z", "last month"],
    ["2024-12-08T12:00:00Z", "2 years ago"],
  ])("%s is %s", (value, expected) => {
    expect(timeAgo(value, NOW)).toBe(expected)
  })

  it("is empty for a missing or broken date", () => {
    expect(timeAgo(undefined, NOW)).toBe("")
    expect(timeAgo("not a date", NOW)).toBe("")
  })
})

describe("dateTime", () => {
  it("is empty for a missing or broken date", () => {
    expect(dateTime(undefined)).toBe("")
    expect(dateTime("0001-01-01T00:00:00Zxx")).toBe("")
  })

  it("formats a real date", () => {
    expect(dateTime("2026-12-08T12:00:00Z")).toContain("2026")
  })
})

describe("shortId", () => {
  it("shows an ID the way the Docker CLI does", () => {
    expect(shortId("sha256:96ceb0e7444c1234567890abcdef")).toBe("96ceb0e7444c")
    expect(shortId("96ceb0e7444c1234567890abcdef")).toBe("96ceb0e7444c")
    expect(shortId(undefined)).toBe("")
  })
})
