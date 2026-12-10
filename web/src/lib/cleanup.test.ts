import { describe, expect, it } from "vitest"

import type { CleanupRun } from "@/api/client"
import {
  clockText,
  minuteOf,
  removesText,
  runText,
  scheduleText,
} from "@/lib/cleanup"

describe("the schedule", () => {
  it("writes and reads a time of day", () => {
    expect(clockText(3 * 60 + 5)).toBe("03:05")
    expect(minuteOf("23:59")).toBe(23 * 60 + 59)
    expect(minuteOf("24:00")).toBeUndefined()
    expect(minuteOf("")).toBeUndefined()
  })

  it("says when a plan runs", () => {
    expect(
      scheduleText({ frequency: "daily", minute_of_day: 180, weekday: 2 })
    ).toBe("Every day at 03:00")
    expect(
      scheduleText({ frequency: "weekly", minute_of_day: 90, weekday: 0 })
    ).toBe("Sundays at 01:30")
  })
})

describe("removesText", () => {
  it("names each kind", () => {
    expect(
      removesText({
        container_days: 7,
        image_days: 30,
        all_images: true,
        build_cache_days: 1,
        networks: true,
      })
    ).toBe(
      "Containers stopped for more than 7 days, unused images older than 30 days, build cache unused for a day, unused networks"
    )
    expect(
      removesText({ image_days: 0, all_images: false, networks: false })
    ).toBe("Untagged images")
  })
})

describe("runText", () => {
  const run: CleanupRun = {
    id: "r",
    plan_name: "p",
    server_name: "s",
    trigger: "schedule",
    requested_at: "2026-12-10T03:00:00Z",
    removed: { containers: [], images: [], networks: [], build_cache: 0 },
    space_reclaimed: 0,
    failures: [],
  }

  it("says where a run is", () => {
    expect(runText(run)).toBe("Waiting for the server to be online")
    expect(runText({ ...run, started_at: run.requested_at })).toBe("Running")
  })

  it("counts what was removed", () => {
    const ended = {
      ...run,
      started_at: run.requested_at,
      ended_at: run.requested_at,
    }

    expect(runText(ended)).toBe("Nothing to remove")
    expect(
      runText({
        ...ended,
        removed: {
          containers: ["a"],
          images: ["b", "c"],
          networks: [],
          build_cache: 0,
        },
        space_reclaimed: 1536 * 1024 * 1024,
      })
    ).toBe("Removed 1 container, 2 images, 1.5 GiB freed")
  })
})
