import type {
  AlertEvent,
  AuditEntry,
  ComposeRun,
  Schemas,
  Server,
} from "@/api/client"
import type { CertView, CheckState } from "@/lib/uptime"
import { cn } from "@/lib/utils"

type AgentUpgradeProgress = Schemas["AgentUpgradeProgress"]

type Tone = "good" | "bad" | "warn" | "idle"

const DOT: Record<Tone, string> = {
  good: "bg-brand",
  bad: "bg-destructive",
  warn: "bg-warning",
  idle: "bg-muted-foreground/60",
}

/**
 * A state as a word with a mark in front of it. The word carries the
 * meaning; the mark only makes a column of states quick to scan, and its
 * shape differs with the tone so it does not rely on color alone.
 */
function Status({ tone, children }: { tone: Tone; children: string }) {
  return (
    <span className="inline-flex items-center gap-2 text-sm whitespace-nowrap">
      <span
        aria-hidden="true"
        className={cn(
          "size-2 shrink-0",
          tone === "good" ? "rounded-full" : "rounded-none",
          tone === "idle" &&
            "bg-transparent ring-1 ring-muted-foreground/70 ring-inset",
          tone !== "idle" && DOT[tone]
        )}
      />
      {children}
    </span>
  )
}

export function ServerStatus({ status }: { status: Server["status"] }) {
  switch (status) {
    case "online":
      return <Status tone="good">Online</Status>
    case "agent_outdated":
      return <Status tone="warn">Agent needs upgrade</Status>
    default:
      return <Status tone="idle">Offline</Status>
  }
}

/**
 * The version of a server's agent. One that is not Kaze's own says so in
 * words: Kaze cannot tell which of two builds is newer.
 */
export function AgentVersion({
  version,
  kazeVersion,
}: {
  version: string
  kazeVersion: string
}) {
  if (version === "" || version === kazeVersion) {
    return <span className="text-sm text-muted-foreground">{version}</span>
  }

  // The column is narrow, so the words are for the pointer and for screen
  // readers; the square amber mark sets it apart from a current version,
  // which has none.
  return (
    <span title={`Not Kaze's version, ${kazeVersion}`}>
      <Status tone="warn">{version}</Status>
      <span className="sr-only">, not Kaze&apos;s version</span>
    </span>
  )
}

/** Where "Upgrade agents" is with one server. */
export function AgentProgress({
  status,
}: {
  status: AgentUpgradeProgress["status"]
}) {
  switch (status) {
    case "upgrading":
      return <Status tone="idle">Upgrading</Status>
    case "upgraded":
      return <Status tone="good">Upgraded</Status>
    case "failed":
      return <Status tone="bad">Failed</Status>
    case "unreachable":
      return <Status tone="warn">Not connected</Status>
  }
}

/**
 * Docker's state word for a container, such as running or exited. A
 * container that started again by itself 3 times in 10 minutes, and still
 * runs or waits to start again, is marked as in a restart loop beside it.
 */
export function ContainerState({
  state,
  isRestartLoop = false,
}: {
  state: string
  isRestartLoop?: boolean
}) {
  if (!isRestartLoop) {
    return <DockerState state={state} />
  }

  return (
    <span className="inline-flex flex-wrap items-center gap-x-3 gap-y-1">
      <DockerState state={state} />
      <span title="Started again by itself 3 times or more in 10 minutes">
        <Status tone="bad">Restart loop</Status>
      </span>
    </span>
  )
}

function DockerState({ state }: { state: string }) {
  const label = state ? state[0].toUpperCase() + state.slice(1) : "Unknown"

  switch (state) {
    case "running":
      return <Status tone="good">{label}</Status>
    case "restarting":
    case "paused":
      return <Status tone="warn">{label}</Status>
    case "dead":
      return <Status tone="bad">{label}</Status>
    default:
      return <Status tone="idle">{label}</Status>
  }
}

/** How an audited action ended. */
export function AuditResult({ result }: { result: AuditEntry["result"] }) {
  switch (result) {
    case "ok":
      return <Status tone="good">Done</Status>
    case "denied":
      return <Status tone="warn">Refused</Status>
    default:
      return <Status tone="bad">Failed</Status>
  }
}

/**
 * How much of a Compose project runs, counted from its containers. A
 * project whose server could not be asked is "Unknown", not "Down".
 */
export function ComposeState({
  running,
  total,
  isKnown,
}: {
  running: number
  total: number
  isKnown: boolean
}) {
  if (!isKnown) {
    return <Status tone="idle">Unknown</Status>
  }

  if (total === 0) {
    return <Status tone="idle">Down</Status>
  }

  if (running === total) {
    return <Status tone="good">Running</Status>
  }

  if (running === 0) {
    return <Status tone="idle">Stopped</Status>
  }

  return <Status tone="warn">{`${running} of ${total} running`}</Status>
}

/** How the deploy of a Compose version ended. */
export function DeployResult({
  exitCode,
  source,
}: {
  exitCode?: number
  source: string
}) {
  if (exitCode === undefined) {
    return (
      <Status tone="idle">
        {source === "import" ? "Imported" : "Not finished"}
      </Status>
    )
  }

  return exitCode === 0 ? (
    <Status tone="good">Deployed</Status>
  ) : (
    <Status tone="bad">{`Failed (exit ${exitCode})`}</Status>
  )
}

/** Where a run of a Compose project is: waiting, running, or how it ended. */
export function RunResult({ run }: { run: ComposeRun }) {
  if (!run.started_at) {
    return <Status tone="idle">Waiting</Status>
  }

  if (!run.ended_at) {
    return <Status tone="warn">Running</Status>
  }

  if (run.exit_code === 0) {
    return <Status tone="good">Succeeded</Status>
  }

  return (
    <Status tone="bad">
      {run.exit_code === undefined
        ? "Failed"
        : `Failed (exit ${run.exit_code})`}
    </Status>
  )
}

/** Whether an alert still holds. */
export function AlertState({ event }: { event: AlertEvent }) {
  switch (event.resolution) {
    case undefined:
      return <Status tone="bad">Firing</Status>
    case "recovered":
      return <Status tone="good">Recovered</Status>
    default:
      return <Status tone="idle">Closed</Status>
  }
}

/** Whether an uptime check answers. */
export function UptimeState({ state }: { state: CheckState }) {
  switch (state) {
    case "up":
      return <Status tone="good">Up</Status>
    case "down":
      return <Status tone="bad">Down</Status>
    case "off":
      return <Status tone="idle">Off</Status>
    default:
      return <Status tone="idle">Not checked yet</Status>
  }
}

/** How soon the certificate of a check's address runs out. */
export function CertState({ cert }: { cert: CertView }) {
  return <Status tone={cert.tone}>{cert.text}</Status>
}
