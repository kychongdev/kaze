import { describe, expect, it } from "vitest"

import type { BackupRestore, BackupRun } from "@/api/client"
import {
  keepText,
  modeText,
  restoreText,
  runOutcome,
  runText,
  whatText,
} from "@/lib/backups"

const run: BackupRun = {
  id: "r",
  plan_name: "Shop",
  server_name: "web-1",
  trigger: "schedule",
  requested_at: "2026-12-10T03:00:00Z",
  size: 0,
  volumes: 0,
  failures: [],
  retention_failures: [],
}

describe("plans", () => {
  it("says what a plan backs up", () => {
    expect(whatText({ project: "shop" })).toBe("The volumes of shop")
    expect(whatText({ volumes: ["a"] })).toBe("a")
    expect(whatText({ volumes: ["a", "b"] })).toBe("a and b")
    expect(whatText({ volumes: ["a", "b", "c", "d"] })).toBe("a, b and 2 more")
  })

  it("says how long backups are kept", () => {
    expect(keepText({ keep_daily: 7, keep_weekly: 4, keep_monthly: 6 })).toBe(
      "Keeps 7 daily, 4 weekly and 6 monthly"
    )
    expect(keepText({ keep_daily: 3, keep_weekly: 0, keep_monthly: 0 })).toBe(
      "Keeps 3 daily"
    )
    expect(keepText({ keep_daily: 0, keep_weekly: 0, keep_monthly: 0 })).toBe(
      "Keeps the newest backup"
    )
  })

  it("says what happens to the containers", () => {
    expect(modeText({ mode: "stop" })).toBe(
      "Stops the containers while copying"
    )
    expect(modeText({ mode: "command", command_container: "db" })).toBe(
      "Runs a command in db first"
    )
  })
})

describe("runs and restores", () => {
  it("says where a run is", () => {
    expect(runText(run)).toBe("Waiting for the server to be online")
    expect(runText({ ...run, started_at: run.requested_at })).toBe("Backing up")
    expect(
      runText({
        ...run,
        started_at: run.requested_at,
        ended_at: run.requested_at,
        size: 2048,
      })
    ).toBe("Stored 2 KiB")
    expect(
      runText({
        ...run,
        started_at: run.requested_at,
        ended_at: run.requested_at,
        failures: ["db: no such volume"],
      })
    ).toBe("Nothing was backed up")
    expect(
      runText({
        ...run,
        started_at: run.requested_at,
        ended_at: run.requested_at,
        size: 4096,
        volumes: 3,
        failures: ["db: no such volume"],
      })
    ).toBe("2 of 3 volumes stored, 4 KiB")
    expect(runText({ ...run, waiting_for: "busy" })).toMatch(
      /^Waiting for another backup/
    )
  })

  it("tells a run that partly failed from one that failed", () => {
    const ended = {
      ...run,
      started_at: run.requested_at,
      ended_at: run.requested_at,
    }

    expect(runOutcome({ ...ended, size: 10, volumes: 1 })).toBe("ok")
    expect(
      runOutcome({ ...ended, size: 10, volumes: 2, failures: ["b: gone"] })
    ).toBe("partly")
    expect(runOutcome({ ...ended, volumes: 1, failures: ["b: gone"] })).toBe(
      "failed"
    )
    expect(runOutcome({ ...ended, error: "The command failed" })).toBe("failed")
    expect(
      runOutcome({
        ...ended,
        size: 10,
        volumes: 1,
        retention_failures: ["An old backup of b was not deleted"],
      })
    ).toBe("ok")
  })

  it("says how a restore went", () => {
    const restore: BackupRestore = {
      id: "x",
      from_volume: "db",
      from_server: "web-1",
      server_name: "web-2",
      volume: "db",
      overwrite: false,
      started_at: "2026-12-10T03:00:00Z",
      size: 0,
    }

    expect(restoreText(restore)).toBe("Restoring")
    expect(
      restoreText({ ...restore, ended_at: restore.started_at, error: "x" })
    ).toBe("Failed")
  })
})
