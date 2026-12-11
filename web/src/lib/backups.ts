import type {
  BackupMode,
  BackupPlanRequest,
  BackupRestore,
  BackupRun,
} from "@/api/client"
import { formatBytes } from "@/lib/metrics"

export const MODES: { value: BackupMode; label: string; help: string }[] = [
  {
    value: "running",
    label: "While the containers run",
    help: "Nothing stops. Fine for files that do not change while they are copied.",
  },
  {
    value: "stop",
    label: "Stop the containers first",
    help: "The containers that use the volumes stop while they are copied, then start again. The safe choice for a database.",
  },
  {
    value: "command",
    label: "Run a command first",
    help: "Such as a database dump into the volume. The containers keep running.",
  },
]

/** What a plan backs up, in a few words. */
export function whatText(
  plan: Pick<BackupPlanRequest, "project" | "volumes">
): string {
  if (plan.project) {
    return `The volumes of ${plan.project}`
  }

  const volumes = plan.volumes ?? []

  if (volumes.length <= 2) {
    return volumes.join(" and ")
  }

  return `${volumes.slice(0, 2).join(", ")} and ${volumes.length - 2} more`
}

/** "Stops the containers" for a plan's mode. */
export function modeText(
  plan: Pick<BackupPlanRequest, "mode" | "command_container">
): string {
  switch (plan.mode) {
    case "stop":
      return "Stops the containers while copying"
    case "command":
      return `Runs a command in ${plan.command_container ?? "a container"} first`
    default:
      return "Copies while the containers run"
  }
}

/** "Keeps 7 daily, 4 weekly and 6 monthly". */
export function keepText(
  plan: Pick<BackupPlanRequest, "keep_daily" | "keep_weekly" | "keep_monthly">
): string {
  const parts = [
    plan.keep_daily > 0 ? `${plan.keep_daily} daily` : "",
    plan.keep_weekly > 0 ? `${plan.keep_weekly} weekly` : "",
    plan.keep_monthly > 0 ? `${plan.keep_monthly} monthly` : "",
  ].filter(Boolean)

  if (parts.length === 0) {
    return "Keeps the newest backup"
  }

  const last = parts.pop()

  return `Keeps ${parts.length > 0 ? `${parts.join(", ")} and ${last}` : last}`
}

/**
 * The failures of a run that are about one volume: "db: no such volume".
 * Others, such as volumes of a project left out, name no single volume.
 */
export function volumeFailures(run: Pick<BackupRun, "failures">): string[] {
  return run.failures.filter((failure) =>
    /^[a-zA-Z0-9][a-zA-Z0-9_.-]*: /.test(failure)
  )
}

/** How a run went: "ok", "partly" when some volumes failed, or "failed". */
export type RunOutcome = "waiting" | "running" | "ok" | "partly" | "failed"

export function runOutcome(run: BackupRun): RunOutcome {
  if (!run.started_at) {
    return "waiting"
  }

  if (!run.ended_at) {
    return "running"
  }

  const failed = volumeFailures(run).length

  if (run.error) {
    return run.size > 0 ? "partly" : "failed"
  }

  if (failed > 0 && run.size === 0) {
    return "failed"
  }

  return failed > 0 || run.failures.length > 0 ? "partly" : "ok"
}

/** Where a run is, or what it stored, in a sentence. */
export function runText(run: BackupRun): string {
  if (!run.started_at) {
    return run.waiting_for === "busy"
      ? "Waiting for another backup, a restore, a cleanup or a Compose action on the server to end"
      : "Waiting for the server to be online"
  }

  if (!run.ended_at) {
    return "Backing up"
  }

  const failed = volumeFailures(run).length
  const stored = Math.max(0, run.volumes - failed)

  if (run.error) {
    return run.size > 0
      ? `Did not finish; stored ${formatBytes(run.size)}`
      : "Did not finish"
  }

  if (run.size === 0 && failed > 0) {
    return "Nothing was backed up"
  }

  if (failed > 0 && run.volumes > 0) {
    return `${stored} of ${run.volumes} volumes stored, ${formatBytes(run.size)}`
  }

  return `Stored ${formatBytes(run.size)}`
}

/** Where a restore is, or how it went. */
export function restoreText(restore: BackupRestore): string {
  if (!restore.ended_at) {
    return "Restoring"
  }

  if (restore.error) {
    return "Failed"
  }

  // Whether a volume was really replaced is not recorded: "overwrite" only
  // says replacing was allowed, so the words do not claim it.
  return `Restored ${formatBytes(restore.size)}`
}
