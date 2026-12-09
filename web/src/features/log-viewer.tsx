import { Fragment, useMemo, useRef, useState } from "react"
import {
  ChevronDownIcon,
  ChevronUpIcon,
  RefreshCwIcon,
  SearchIcon,
} from "lucide-react"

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
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { readEventStream } from "@/lib/event-stream"
import { matcherFor, splitAtMatches } from "@/lib/log-search"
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
  const searchField = useRef<HTMLInputElement>(null)
  const [query, setQuery] = useState("")
  // The current match as "lineId:offset", so it stays on the same text when
  // new lines arrive or old ones are dropped.
  const [currentMatch, setCurrentMatch] = useState<string | null>(null)
  const [isOnlyMatching, setIsOnlyMatching] = useState(false)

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

  // Every match in the lines on screen, oldest first. Searched again only
  // when the lines or the search change, not when the reader scrolls or
  // moves between matches.
  const { offsetsByLine, matchKeys } = useMemo(() => {
    const offsetsByLine = new Map<number, number[]>()
    const matchKeys: string[] = []

    if (query !== "") {
      const find = matcherFor(query)

      for (const line of lines) {
        const offsets = find(line.text)

        if (offsets.length > 0) {
          offsetsByLine.set(line.id, offsets)
          offsets.forEach((offset) => matchKeys.push(`${line.id}:${offset}`))
        }
      }
    }

    return { offsetsByLine, matchKeys }
  }, [lines, query])

  const currentIndex =
    currentMatch === null ? -1 : matchKeys.indexOf(currentMatch)
  const shownLines =
    query !== "" && isOnlyMatching
      ? lines.filter((line) => offsetsByLine.has(line.id))
      : lines

  /**
   * Moves to the next (1, newer) or previous (-1, older) match. The first
   * move goes to the newest match, next to where a followed log is read.
   * It stops following live, so the match stays in view.
   */
  function goToMatch(step: 1 | -1) {
    if (matchKeys.length === 0) {
      return
    }

    const next =
      currentIndex === -1
        ? matchKeys.length - 1
        : (currentIndex + step + matchKeys.length) % matchKeys.length
    const key = matchKeys[next]

    setCurrentMatch(key)
    setIsAtEnd(false)

    // The log is scrolled, not the page: scrollIntoView would move every
    // scrolling box around the match, the page included.
    const box = scroller.current
    const mark = box?.querySelector(`[data-match="${key}"]`)

    if (box && mark) {
      const boxEdges = box.getBoundingClientRect()
      const markEdges = mark.getBoundingClientRect()

      box.scrollTop +=
        markEdges.top +
        markEdges.height / 2 -
        (boxEdges.top + box.clientHeight / 2)
      box.scrollLeft +=
        markEdges.left +
        markEdges.width / 2 -
        (boxEdges.left + box.clientWidth / 2)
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
              <RefreshCwIcon data-icon="inline-start" />
              Open again
            </Button>
          ) : null}
        </div>
      </div>

      <search className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <div className="relative w-full max-w-xs">
          <SearchIcon
            aria-hidden="true"
            className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground"
          />
          <Input
            ref={searchField}
            type="search"
            aria-label="Search the log"
            placeholder="Search the log"
            value={query}
            onChange={(event) => {
              setQuery(event.target.value)
              setCurrentMatch(null)
            }}
            onKeyDown={(event) => {
              if (event.key === "Enter") {
                event.preventDefault()
                goToMatch(event.shiftKey ? -1 : 1)
              } else if (event.key === "Escape" && query !== "") {
                event.preventDefault()
                setQuery("")
                setCurrentMatch(null)
              }
            }}
            className="pl-8"
          />
        </div>
        {query !== "" ? (
          <>
            <div className="flex items-center gap-1">
              <Button
                variant="outline"
                size="icon-sm"
                aria-label="Previous match"
                title="Previous match (Shift+Enter)"
                disabled={matchKeys.length === 0}
                onClick={() => goToMatch(-1)}
              >
                <ChevronUpIcon />
              </Button>
              <Button
                variant="outline"
                size="icon-sm"
                aria-label="Next match"
                title="Next match (Enter)"
                disabled={matchKeys.length === 0}
                onClick={() => goToMatch(1)}
              >
                <ChevronDownIcon />
              </Button>
            </div>
            <p className="text-sm text-muted-foreground tabular-nums">
              {/* Only the matches are announced. The number of lines grows
                  with every line of a live log, and would be read out each
                  time. */}
              <span aria-live="polite">
                {matchKeys.length === 0
                  ? "No matches"
                  : `${currentIndex === -1 ? "–" : currentIndex + 1} of ${matchKeys.length} ${matchKeys.length === 1 ? "match" : "matches"}`}
              </span>
              {matchKeys.length === 0 ? " in " : ", in "}
              {`${lines.length} ${lines.length === 1 ? "line" : "lines"}`}
            </p>
            <Field orientation="horizontal" className="w-auto">
              <Checkbox
                id="only-matching"
                checked={isOnlyMatching}
                onCheckedChange={(checked) =>
                  setIsOnlyMatching(checked === true)
                }
              />
              <FieldLabel
                htmlFor="only-matching"
                className="font-normal tracking-normal normal-case"
              >
                Only matching lines
              </FieldLabel>
            </Field>
          </>
        ) : null}
      </search>

      {status === "failed" ? (
        <Alert variant="destructive">
          <AlertTitle>The log could not be followed</AlertTitle>
          <AlertDescription>{messageOf(error)}</AlertDescription>
          <AlertAction>
            <Button variant="outline" size="sm" onClick={onReconnect}>
              <RefreshCwIcon data-icon="inline-start" />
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
          // "/" jumps to the search field, as in many log and code viewers.
          onKeyDown={(event) => {
            if (event.key === "/") {
              event.preventDefault()
              searchField.current?.focus()
            }
          }}
          tabIndex={0}
          role="log"
          aria-label="Container log"
          aria-live="off"
          // "relative" keeps the screen-reader labels of the lines, which are
          // positioned absolutely, inside the scroller. Without it they
          // stretch the whole page to the length of the log.
          className="relative h-[60svh] min-h-64 overflow-auto bg-background p-3 font-mono text-xs/5 text-foreground [color-scheme:dark]"
        >
          {lines.length === 0 && status !== "connecting" ? (
            <p className="text-muted-foreground">
              This container has not written anything yet.
            </p>
          ) : null}
          {shownLines.map((line, index) => (
            <div
              key={line.id}
              ref={index === shownLines.length - 1 ? keepAtEnd : undefined}
              className={cn(
                isWrapping ? "break-all whitespace-pre-wrap" : "whitespace-pre",
                // Error output is marked by weight as well as by color.
                line.stream === "stderr" && "font-semibold text-destructive"
              )}
            >
              {line.stream === "stderr" ? (
                <span className="sr-only">Error output: </span>
              ) : null}
              <LineText
                text={line.text}
                lineId={line.id}
                offsets={offsetsByLine.get(line.id)}
                length={query.length}
                currentMatch={currentMatch}
              />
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

/** One line of the log, with the search's matches marked. */
function LineText({
  text,
  lineId,
  offsets,
  length,
  currentMatch,
}: {
  text: string
  lineId: number
  offsets: number[] | undefined
  length: number
  currentMatch: string | null
}) {
  if (!offsets) {
    return text || " "
  }

  return splitAtMatches(text, offsets, length).map((part, index) => {
    if (part.match === undefined) {
      return <Fragment key={index}>{part.text}</Fragment>
    }

    const key = `${lineId}:${offsets[part.match]}`
    const isCurrent = key === currentMatch

    return (
      <mark
        key={index}
        data-match={key}
        aria-current={isCurrent ? "true" : undefined}
        className={cn(
          "text-foreground",
          // The current match is solid and outlined; the others a tint.
          isCurrent
            ? "bg-warning text-background outline-2 outline-foreground"
            : "bg-warning/35"
        )}
      >
        {part.text}
      </mark>
    )
  })
}
