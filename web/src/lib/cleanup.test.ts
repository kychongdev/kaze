import { describe, expect, it } from "vitest"

import type { CleanupRun } from "@/api/client"
import {
  clockText,
  minuteOf,
  removesText,
  isPreviewOld,
  planGapText,
  runText,
  startedText,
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
    expect(runText(run)).toBe(
      "Waiting for the server to be online and free of other jobs"
    )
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

  it("says what a run that did not finish removed", () => {
    const failed = {
      ...run,
      started_at: run.requested_at,
      ended_at: run.requested_at,
      error: "The server went offline during the run.",
    }

    expect(runText(failed)).toBe("Did not finish")
    expect(
      runText({
        ...failed,
        removed: { ...failed.removed, images: ["b"] },
        space_reclaimed: 2048,
      })
    ).toBe("Did not finish. Removed 1 image, 2 KiB freed")
  })
})

describe("planGapText", () => {
  const ready = {
    hasName: true,
    hasTime: true,
    hasRemoval: true,
    areDaysValid: true,
  }

  it("says the first thing missing", () => {
    expect(planGapText(ready)).toBe("")
    expect(planGapText({ ...ready, hasName: false, hasTime: false })).toBe(
      "Enter a name to save the plan."
    )
    expect(planGapText({ ...ready, areDaysValid: false })).toBe(
      "Each number of days is a whole number from 0 to 3650."
    )
  })
})

describe("isPreviewOld", () => {
  it("allows five minutes", () => {
    const lookedAt = "2026-12-11T03:00:00Z"
    const at = new Date(lookedAt).getTime()

    expect(isPreviewOld(lookedAt, at + 4 * 60 * 1000)).toBe(false)
    expect(isPreviewOld(lookedAt, at + 6 * 60 * 1000)).toBe(true)
  })
})

describe("startedText", () => {
  const base = {
    id: "r",
    plan_name: "p",
    server_name: "s",
    trigger: "manual" as const,
    requested_at: "2026-12-10T03:00:00Z",
    removed: { containers: [], images: [], networks: [], build_cache: 0 },
    space_reclaimed: 0,
    failures: [],
  }

  it("counts running and waiting apart", () => {
    const runs = [
      { ...base, id: "1", server_id: "a" },
      { ...base, id: "2", server_id: "b" },
      { ...base, id: "3", server_id: "c" },
    ]

    expect(startedText("Weekly", { runs, waiting_server_ids: [] })).toBe(
      "Weekly is running on 3 servers"
    )
    expect(startedText("Weekly", { runs, waiting_server_ids: ["b"] })).toBe(
      "Weekly is running on 2 servers, and waiting on 1 server for another job to end"
    )
    expect(startedText("Weekly", { runs: [], waiting_server_ids: [] })).toBe(
      "Weekly already waits to run on these servers"
    )
  })
})
