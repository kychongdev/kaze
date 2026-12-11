import { describe, expect, it } from "vitest"

import type { UptimeCheck } from "@/api/client"
import {
  callsText,
  chartPoints,
  certOf,
  certView,
  expectsText,
  intervalText,
  lastedText,
  responseText,
  stateOf,
  stateView,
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
  calls_24h: 0,
  calls_30d: 0,
  failures_in_row: 0,
  is_stale: false,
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
      text: "Runs out in 8 hours",
      tone: "bad",
    })
    expect(certView("2026-12-10T12:30:00Z", now)).toEqual({
      text: "Runs out within the hour",
      tone: "bad",
    })
    expect(certView("2026-12-01T00:00:00Z", now)).toEqual({
      text: "Ran out",
      tone: "bad",
    })
  })
})

describe("certOf", () => {
  it("says a certificate failed rather than show an old date", () => {
    expect(certOf({}, 0)).toBeUndefined()
    expect(
      certOf({
        cert_expires_at: "2027-01-30T12:00:00Z",
        cert_problem: "the certificate is for another name",
      })
    ).toEqual({ text: "Not valid", tone: "bad" })
  })
})

describe("stateOf", () => {
  it("tells off and not yet checked apart", () => {
    expect(stateOf(check)).toBe("unknown")
    expect(stateOf({ ...check, state: "down" })).toBe("down")
    expect(stateOf({ ...check, state: "up", is_enabled: false })).toBe("off")
  })

  it("says a check fails before it is down", () => {
    const failing = {
      ...check,
      failures_to_down: 10,
      failures_in_row: 3,
      last_result: { at: "2026-12-10T10:01:00Z", is_up: false },
    }

    expect(stateOf(failing)).toBe("failing")
    expect(stateView(failing)).toEqual({
      state: "failing",
      tone: "warn",
      text: "Failing, 3 of 10",
    })
  })

  it("does not call a check up that Kaze stopped calling", () => {
    expect(stateOf({ ...check, state: "up", is_stale: true })).toBe("stale")
    expect(stateView({ ...check, state: "up", is_stale: true }).text).toBe(
      "Not checked yet"
    )
    expect(
      stateView({
        ...check,
        state: "up",
        is_stale: true,
        last_result: { at: "2026-12-10T10:01:00Z", is_up: true },
      }).text
    ).toMatch(/^Not checked since /)
  })
})

describe("callsText", () => {
  it("says what the percent is of", () => {
    expect(callsText(1412, 86_400, 60)).toBe("of 1,412 calls")
    expect(callsText(60, 86_400, 60)).toBe(
      "of 60 calls, checked for part of the time"
    )
    expect(callsText(1, 86_400, 60)).toBe(
      "of 1 call, checked for part of the time"
    )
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

describe("chartPoints", () => {
  const at = (minutes: number) =>
    new Date(Date.UTC(2026, 11, 11, 10, minutes)).toISOString()

  it("breaks the line where the check did not run", () => {
    const points = chartPoints(
      [
        { at: at(0), uptime_pct: 100, response_ms: 120 },
        { at: at(1), uptime_pct: 0, response_ms: 80 },
        { at: at(10), uptime_pct: 100, response_ms: 90 },
      ],
      2 * 60_000 + 10_000
    )

    expect(points.map((point) => point.ms)).toEqual([120, 80, null, 90])
    expect(points[1].pct).toBe(0)
    expect(points[2].t).toBe(Date.parse(at(1)) + 1)
  })

  it("keeps points close together joined", () => {
    const points = chartPoints(
      [
        { at: at(0), uptime_pct: 100, response_ms: 120 },
        { at: at(2), uptime_pct: 100 },
      ],
      2 * 60_000 + 10_000
    )

    expect(points.map((point) => point.ms)).toEqual([120, null])
  })
})
