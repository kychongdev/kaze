import type { AuditEntry, Server } from "@/api/client"
import { cn } from "@/lib/utils"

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

/** Docker's state word for a container, such as running or exited. */
export function ContainerState({ state }: { state: string }) {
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
