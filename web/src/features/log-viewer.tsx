import { useRef, useState } from "react"
import { RiRefreshLine } from "@remixicon/react"

import { messageOf } from "@/api/client"
import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
} from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Field, FieldLabel } from "@/components/ui/field"
import { Spinner } from "@/components/ui/spinner"
import { readEventStream } from "@/lib/event-stream"
import { useMountEffect } from "@/lib/use-mount-effect"
import { cn } from "@/lib/utils"

/** How many of the newest lines are asked for when the log opens. */
const TAIL = 500
/** How many lines are kept on screen. Older ones are dropped. */
const MAX_LINES = 5000
/** How close to the end counts as "at the end", in pixels. */
const NEAR_END = 40

type Line = { id: number; stream: "stdout" | "stderr"; text: string }
type Status = "connecting" | "live" | "ended" | "failed"

/**
 * The log of a container, followed live. It stays at the newest line until
 * the reader scrolls up, and then stays where the reader is.
 */
export function LogViewer({
  serverId,
  containerId,
}: {
  serverId: string
  containerId: string
}) {
  const [attempt, setAttempt] = useState(0)

  // Another container or a new attempt starts from an empty log: the key
  // mounts a fresh stream instead of an effect starting one over.
  return (
    <LogStream
      key={`${serverId}/${containerId}/${attempt}`}
      serverId={serverId}
      containerId={containerId}
      onReconnect={() => setAttempt((count) => count + 1)}
    />
  )
}

function LogStream({
  serverId,
  containerId,
  onReconnect,
}: {
  serverId: string
  containerId: string
  onReconnect: () => void
}) {
  const [lines, setLines] = useState<Line[]>([])
  const [status, setStatus] = useState<Status>("connecting")
  const [error, setError] = useState<unknown>(null)
  const [isWrapping, setIsWrapping] = useState(true)
  const [isAtEnd, setIsAtEnd] = useState(true)
  const scroller = useRef<HTMLDivElement>(null)

  useMountEffect(() => {
    const abort = new AbortController()
    const path =
      `/servers/${encodeURIComponent(serverId)}/docker/containers/` +
      `${encodeURIComponent(containerId)}/logs?follow=true&tail=${TAIL}`

    // Lines arrive in bursts. They are collected and shown once per frame,
    // so a chatty container does not make the page render per line.
    let pending: Line[] = []
    let nextId = 0
    let frame = 0

    const flush = () => {
      frame = 0

      const batch = pending
      pending = []

      setLines((current) => {
        const merged = current.concat(batch)

        return merged.length > MAX_LINES
          ? merged.slice(merged.length - MAX_LINES)
          : merged
      })
    }

    readEventStream(path, abort.signal, (event) => {
      if (event.event === "log") {
        const line = JSON.parse(event.data) as {
          stream: Line["stream"]
          text: string
        }

        pending.push({ id: nextId++, stream: line.stream, text: line.text })
        setStatus("live")

        if (frame === 0) {
          frame = requestAnimationFrame(flush)
        }
      } else if (event.event === "error") {
        const problem = JSON.parse(event.data) as { detail?: string }

        setError(new Error(problem.detail || "The log stream failed."))
        setStatus("failed")
      }
    })
      .then(() => {
        if (!abort.signal.aborted) {
          // The stream closed by itself: the container stopped.
          setStatus((current) => (current === "failed" ? current : "ended"))
        }
      })
      .catch((reason: unknown) => {
        if (!abort.signal.aborted) {
          setError(reason)
          setStatus("failed")
        }
      })

    return () => {
      abort.abort()
      cancelAnimationFrame(frame)
    }
  })

  // Keeps the view on the newest line while the reader is at the end. A
  // new function each render, so React calls it after every render: new
  // lines, "Jump to newest" and wrapping on or off.
  const keepAtEnd = (node: HTMLDivElement | null) => {
    const element = scroller.current

    if (node && element && isAtEnd) {
      element.scrollTop = element.scrollHeight
    }
  }

  function onScroll() {
    const element = scroller.current

    if (element) {
      const distance =
        element.scrollHeight - element.scrollTop - element.clientHeight

      setIsAtEnd(distance < NEAR_END)
    }
  }

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2">
        <p
          className="flex items-center gap-2 text-sm text-muted-foreground"
          role="status"
        >
          {status === "connecting" ? (
            <>
              <Spinner /> Opening the log
            </>
          ) : status === "live" ? (
            `Following live, ${lines.length} ${lines.length === 1 ? "line" : "lines"} shown`
          ) : status === "ended" ? (
            "The log ended. The container is not running."
          ) : (
            "The log stopped."
          )}
        </p>
        <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
          <Field orientation="horizontal" className="w-auto">
            <Checkbox
              id="wrap-lines"
              checked={isWrapping}
              onCheckedChange={(checked) => setIsWrapping(checked === true)}
            />
            <FieldLabel
              htmlFor="wrap-lines"
              className="font-normal tracking-normal normal-case"
            >
              Wrap long lines
            </FieldLabel>
          </Field>
          {status === "ended" ? (
            <Button variant="outline" size="sm" onClick={onReconnect}>
              <RiRefreshLine data-icon="inline-start" />
              Open again
            </Button>
          ) : null}
        </div>
      </div>

      {status === "failed" ? (
        <Alert variant="destructive">
          <AlertTitle>The log could not be followed</AlertTitle>
          <AlertDescription>{messageOf(error)}</AlertDescription>
          <AlertAction>
            <Button variant="outline" size="sm" onClick={onReconnect}>
              <RiRefreshLine data-icon="inline-start" />
              Try again
            </Button>
          </AlertAction>
        </Alert>
      ) : null}

      {/* A log is read like a terminal, so it is dark in both themes. */}
      <div className="dark relative">
        <div
          ref={scroller}
          onScroll={onScroll}
          tabIndex={0}
          role="log"
          aria-label="Container log"
          aria-live="off"
          className="h-[60svh] min-h-64 overflow-auto bg-background p-3 font-mono text-xs/5 text-foreground [color-scheme:dark]"
        >
          {lines.length === 0 && status !== "connecting" ? (
            <p className="text-muted-foreground">
              This container has not written anything yet.
            </p>
          ) : null}
          {lines.map((line, index) => (
            <div
              key={line.id}
              ref={index === lines.length - 1 ? keepAtEnd : undefined}
              className={cn(
                isWrapping ? "break-all whitespace-pre-wrap" : "whitespace-pre",
                // Error output is marked by weight as well as by color.
                line.stream === "stderr" && "font-semibold text-destructive"
              )}
            >
              {line.stream === "stderr" ? (
                <span className="sr-only">Error output: </span>
              ) : null}
              {line.text || " "}
            </div>
          ))}
        </div>
        {!isAtEnd && lines.length > 0 ? (
          <Button
            size="sm"
            className="absolute right-4 bottom-4"
            onClick={() => setIsAtEnd(true)}
          >
            Jump to newest
          </Button>
        ) : null}
      </div>
    </div>
  )
}
