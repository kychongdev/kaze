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

/** Where a run is, or what it stored, in a sentence. */
export function runText(run: BackupRun): string {
  if (!run.started_at) {
    return "Waiting for the server to be online"
  }

  if (!run.ended_at) {
    return "Backing up"
  }

  if (run.error) {
    return "Did not finish"
  }

  if (run.size === 0 && run.failures.length > 0) {
    return "Nothing was backed up"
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

  return `Restored ${formatBytes(restore.size)}`
}
