import { describe, expect, it } from "vitest"

import {
  addLive,
  byteTicks,
  formatBytes,
  formatRate,
  keepLive,
  liveAxis,
  share,
  spanWords,
  viewOfHistory,
  viewOfSamples,
  withGaps,
  type MetricsHistory,
  type MetricsPoint,
  type MetricsSample,
} from "./metrics"

function sample(
  at: string,
  cpu: number,
  extra: Partial<MetricsSample> = {}
): MetricsSample {
  return {
    at,
    cpu_percent: cpu,
    load1: 0.5,
    load5: 0.4,
    load15: 0.3,
    mem_used: 1024,
    mem_total: 4096,
    swap_used: 0,
    swap_total: 0,
    disks: [{ mount: "/", used: 10, total: 100 }],
    nets: [
      { iface: "eth0", rx_bps: 100, tx_bps: 10 },
      { iface: "eth1", rx_bps: 50, tx_bps: 5 },
    ],
    ...extra,
  }
}

describe("viewOfSamples", () => {
  it("is empty without samples", () => {
    const view = viewOfSamples([])
    expect(view.points).toEqual([])
    expect(view.latest).toBeNull()
  })

  it("adds up the traffic of every interface and keeps the newest values", () => {
    const view = viewOfSamples([
      sample("2026-12-08T10:00:00Z", 10, {
        disks: [{ mount: "/", used: 40, total: 100 }],
      }),
      sample("2026-12-08T10:00:05Z", 30),
    ])

    expect(view.points).toHaveLength(2)
    expect(view.points[1]).toMatchObject({ cpu: 30, rx: 150, tx: 15 })
    expect(view.latest?.cpu).toBe(30)
    expect(view.disks).toEqual([
      { mount: "/", used: 10, usedMax: 40, total: 100 },
    ])
  })

  it("has no traffic for a server without interfaces", () => {
    const view = viewOfSamples([
      sample("2026-12-08T10:00:00Z", 10, { nets: [] }),
    ])
    expect(view.points[0]).toMatchObject({ rx: null, tx: null })
  })
})

describe("viewOfHistory", () => {
  const history: MetricsHistory = {
    resolution: "minute",
    from: "2026-12-08T09:00:00Z",
    to: "2026-12-08T10:00:00Z",
    host: ["09:00", "09:01"].map((time, index) => ({
      at: `2026-12-08T${time}:00Z`,
      cpu_percent: 10 + index,
      cpu_percent_max: 50 + index,
      load1: 1,
      load1_max: 2,
      load5: 1,
      load15: 1,
      mem_used: 100,
      mem_used_max: 200,
      mem_total: 400,
      swap_used: 0,
      swap_used_max: 0,
      swap_total: 0,
    })),
    disks: [
      {
        mount: "/",
        points: [
          { at: "2026-12-08T09:00:00Z", used: 10, used_max: 30, total: 100 },
          { at: "2026-12-08T09:01:00Z", used: 20, used_max: 25, total: 100 },
        ],
      },
    ],
    nets: [
      {
        iface: "eth0",
        points: [
          {
            at: "2026-12-08T09:01:00Z",
            rx_bps: 7,
            rx_bps_max: 9,
            tx_bps: 3,
            tx_bps_max: 4,
          },
        ],
      },
    ],
  }

  it("reads averages, maximums and the end of each disk", () => {
    const view = viewOfHistory(history)

    expect(view.step).toBe(60_000)
    expect(view.points[0]).toMatchObject({ cpu: 10, cpuMax: 50, rx: null })
    expect(view.points[1]).toMatchObject({ cpu: 11, rx: 7, tx: 3 })
    expect(view.disks).toEqual([
      { mount: "/", used: 20, usedMax: 30, total: 100 },
    ])
    expect(view.latest?.cpu).toBe(11)
  })

  it("is empty for a range without data", () => {
    const view = viewOfHistory({
      ...history,
      resolution: "hour",
      host: [],
      disks: [],
      nets: [],
    })
    expect(view.points).toEqual([])
    expect(view.step).toBe(3_600_000)
  })
})

describe("withGaps", () => {
  const point = (t: number): MetricsPoint => ({
    t,
    cpu: 1,
    cpuMax: 1,
    memUsed: 1,
    memUsedMax: 1,
    memTotal: 1,
    rx: 1,
    tx: 1,
  })

  it("breaks the line where points are missing", () => {
    const result = withGaps([point(0), point(5), point(10), point(100)], 5)

    expect(result.map((item) => item.t)).toEqual([0, 5, 10, 15, 100])
    expect(result[3].cpu).toBeNull()
  })
})

describe("addLive", () => {
  it("skips a sample sent again after a reconnect", () => {
    const first = sample("2026-12-08T10:00:00Z", 1)
    const second = sample("2026-12-08T10:00:05Z", 2)

    let samples = addLive([], first)
    samples = addLive(samples, second)
    samples = addLive(samples, first)

    expect(samples.map((item) => item.cpu_percent)).toEqual([1, 2])
  })
})

describe("keepLive", () => {
  it("keeps the last 10 minutes", () => {
    const now = Date.parse("2026-12-08T10:20:00Z")
    const kept = keepLive(
      [sample("2026-12-08T10:00:00Z", 1), sample("2026-12-08T10:15:00Z", 2)],
      now
    )

    expect(kept.map((item) => item.cpu_percent)).toEqual([2])
  })
})

describe("formatBytes", () => {
  it.each([
    [0, "0 B"],
    [512, "512 B"],
    [1536, "1.5 KiB"],
    [15 * 1024 * 1024, "15 MiB"],
    [15.25 * 1024 * 1024, "15.3 MiB"],
    [512 * 1024 ** 3, "512 GiB"],
    [-5, "0 B"],
  ])("%d is %s", (value, expected) => {
    expect(formatBytes(value)).toBe(expected)
  })

  it("names rates per second", () => {
    expect(formatRate(2048)).toBe("2 KiB/s")
  })
})

describe("byteTicks", () => {
  const GiB = 1024 ** 3

  it("steps in whole binary units", () => {
    expect(byteTicks(16 * GiB)).toEqual([0, 4, 8, 12, 16].map((n) => n * GiB))
    expect(byteTicks(13.2 * GiB)).toEqual([0, 4, 8, 12, 16].map((n) => n * GiB))
    expect(byteTicks(1.53 * 1024 ** 2)).toEqual(
      [0, 512, 1024, 1536, 2048].map((n) => n * 1024)
    )
  })

  it("has at most five steps and works for nothing at all", () => {
    expect(byteTicks(999 * GiB).length).toBeLessThanOrEqual(6)
    expect(byteTicks(0)).toEqual([0, 1024])
  })
})

describe("share", () => {
  it("is a percentage, and 0 without a total", () => {
    expect(share(25, 100)).toBe(25)
    expect(share(5, 0)).toBe(0)
  })
})

describe("liveAxis", () => {
  const now = Date.parse("2026-12-08T10:00:00Z")

  it("ends at the browser's clock for a server in step", () => {
    expect(liveAxis(now, now - 3_000, now - 1_000)).toEqual({
      to: now,
      behindMs: null,
    })
  })

  it("keeps a sample that is ahead of the browser's clock on the chart", () => {
    expect(liveAxis(now, now + 4_000, now)).toEqual({
      to: now + 4_000,
      behindMs: null,
    })
  })

  it("follows a server whose clock is minutes behind", () => {
    const newest = now - 11 * 60_000

    expect(liveAxis(now, newest, now - 2_000)).toEqual({
      to: newest,
      behindMs: 11 * 60_000,
    })
  })

  it("shows the gap of a server that stopped sending", () => {
    const newest = now - 5 * 60_000

    // Its last sample arrived five minutes ago, in step with its time.
    expect(liveAxis(now, newest, newest)).toEqual({ to: now, behindMs: null })
  })
})

describe("spanWords", () => {
  it.each([
    [1_000, "1 second"],
    [40_000, "40 seconds"],
    [11 * 60_000, "11 minutes"],
    [-11 * 60_000, "11 minutes"],
    [60 * 60_000, "60 minutes"],
    [3 * 3_600_000, "3 hours"],
  ])("says %d ms as %s", (ms, words) => {
    expect(spanWords(ms)).toBe(words)
  })
})
