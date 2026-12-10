import { describe, expect, it } from "vitest"

import type { UptimeCheck } from "@/api/client"
import {
  certView,
  expectsText,
  intervalText,
  lastedText,
  responseText,
  stateOf,
  uptimeText,
} from "@/lib/uptime"

const check: UptimeCheck = {
  id: "c1",
  group_id: "g1",
  name: "Shop",
  kind: "http",
  target: "https://shop.example.com",
  url: "https://shop.example.com",
  method: "GET",
  status_min: 200,
  status_max: 399,
  timeout_seconds: 10,
  interval_seconds: 60,
  failures_to_down: 2,
  is_enabled: true,
  can_manage: true,
  created_at: "2026-12-10T10:00:00Z",
  updated_at: "2026-12-10T10:00:00Z",
}

describe("uptimeText", () => {
  it("rounds down, so one failure never reads 100%", () => {
    expect(uptimeText(100)).toBe("100%")
    expect(uptimeText(99.999)).toBe("99.99%")
    expect(uptimeText(99.954)).toBe("99.95%")
    expect(uptimeText(50)).toBe("50.00%")
    expect(uptimeText(undefined)).toBe("")
  })
})

describe("responseText", () => {
  it("uses milliseconds under a second", () => {
    expect(responseText(240)).toBe("240 ms")
    expect(responseText(1240)).toBe("1.2 s")
    expect(responseText(undefined)).toBe("")
  })
})

describe("intervalText", () => {
  it("says the interval the way people do", () => {
    expect(intervalText(30)).toBe("Every 30 seconds")
    expect(intervalText(60)).toBe("Every minute")
    expect(intervalText(300)).toBe("Every 5 minutes")
    expect(intervalText(90)).toBe("Every 90 seconds")
    expect(intervalText(3600)).toBe("Every hour")
  })
})

describe("lastedText", () => {
  it("picks one unit", () => {
    expect(lastedText(45_000)).toBe("45 seconds")
    expect(lastedText(60_000)).toBe("1 minute")
    expect(lastedText(3 * 3_600_000)).toBe("3 hours")
    expect(lastedText(5 * 86_400_000)).toBe("5 days")
  })
})

describe("certView", () => {
  const now = Date.parse("2026-12-10T12:00:00Z")

  it("warns within 14 days", () => {
    expect(certView("2027-01-30T12:00:00Z", now)).toEqual({
      text: "51 days left",
      tone: "good",
    })
    expect(certView("2026-12-19T13:00:00Z", now)).toEqual({
      text: "9 days left",
      tone: "warn",
    })
    expect(certView("2026-12-10T20:00:00Z", now)).toEqual({
      text: "Runs out today",
      tone: "bad",
    })
    expect(certView("2026-12-01T00:00:00Z", now)).toEqual({
      text: "Ran out",
      tone: "bad",
    })
  })
})

describe("stateOf", () => {
  it("tells off and not yet checked apart", () => {
    expect(stateOf(check)).toBe("unknown")
    expect(stateOf({ ...check, state: "down" })).toBe("down")
    expect(stateOf({ ...check, state: "up", is_enabled: false })).toBe("off")
  })
})

describe("expectsText", () => {
  it("says what counts as up", () => {
    expect(expectsText(check)).toBe("GET, status 200 to 399")
    expect(expectsText({ ...check, must_contain: "ok" })).toBe(
      "GET, status 200 to 399, contains “ok”"
    )
    expect(expectsText({ ...check, kind: "tcp" })).toBe("Accepts a connection")
  })
})
