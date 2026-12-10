import {
  Fragment,
  useMemo,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
} from "react"
import { flushSync } from "react-dom"
import {
  ArrowDownIcon,
  ArrowUpIcon,
  ChevronDownIcon,
  ChevronUpIcon,
  RefreshCwIcon,
  SearchIcon,
} from "lucide-react"

import { messageOf } from "@/api/client"
import { DatePicker } from "@/components/date-picker"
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
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { dayOfDate, momentOf, timeOfDate } from "@/lib/dates"
import { readEventStream } from "@/lib/event-stream"
import { matcherFor, splitAtMatches } from "@/lib/log-search"
import {
  DEFAULT_LINES,
  LINE_CHOICES,
  MAX_LINES,
  PAGE_LINES,
  splitStamp,
  stampText,
  withoutShown,
  type LogLine,
  type LogView,
} from "@/lib/log-view"
import { useMountEffect } from "@/lib/use-mount-effect"
import { cn } from "@/lib/utils"

/** How close to the end counts as "at the end", in pixels. */
const NEAR_END = 40

type Status = "connecting" | "live" | "ended" | "done" | "failed"
type Range = { since: string; until: string }
type Page = { lines: Omit<LogLine, "id">[]; isCut: boolean }

const LINE_ITEMS = LINE_CHOICES.map((count) => ({
  value: String(count),
  label: count.toLocaleString("en"),
}))

const MODE_ITEMS = [
  { value: "live", label: "Live" },
  { value: "between", label: "Between two times" },
]

const lineTime = new Intl.DateTimeFormat("en", {
  dateStyle: "medium",
  timeStyle: "medium",
})

/**
 * The log of a container: the newest lines followed live, or the lines
 * between two times. What is shown lives in the page's address, so a view
 * can be shared.
 */
export function LogViewer({
  serverId,
  containerId,
  view,
  onViewChange,
}: {
  serverId: string
  containerId: string
  view: LogView
  onViewChange: (view: LogView) => void
}) {
  const [attempt, setAttempt] = useState(0)
  const lineCount = view.lines ?? DEFAULT_LINES
  const range: Range | undefined =
    view.since !== undefined && view.until !== undefined
      ? { since: view.since, until: view.until }
      : undefined

  return (
    <div className="flex flex-col gap-3">
      {/* A changed view resets the fields to it. */}
      <LogToolbar
        key={`${view.since}/${view.until}`}
        view={view}
        onViewChange={onViewChange}
      />
      {/* Another container, view or attempt reads the log afresh: the key
          mounts a new stream instead of an effect starting one over. */}
      <LogStream
        key={`${serverId}/${containerId}/${lineCount}/${view.since}/${view.until}/${attempt}`}
        serverId={serverId}
        containerId={containerId}
        lineCount={lineCount}
        range={range}
        isShowingStamps={view.stamps !== false}
        onStampsChange={(stamps) =>
          onViewChange({ ...view, stamps: stamps ? undefined : false })
        }
        onReconnect={() => setAttempt((count) => count + 1)}
      />
    </div>
  )
}

/** How many lines, and live or between two times. */
function LogToolbar({
  view,
  onViewChange,
}: {
  view: LogView
  onViewChange: (view: LogView) => void
}) {
  const hasRange = view.since !== undefined && view.until !== undefined
  const [mode, setMode] = useState(hasRange ? "between" : "live")
  // Opens on the last hour when no range is shown yet.
  const [from, setFrom] = useState(() =>
    partsOf(view.since ?? new Date(Date.now() - 3_600_000).toISOString())
  )
  const [to, setTo] = useState(() =>
    partsOf(view.until ?? new Date().toISOString())
  )
  const [rangeError, setRangeError] = useState<string | null>(null)

  function showRange(event: FormEvent) {
    event.preventDefault()

    const since = momentOf(from.day, from.time)
    const until = momentOf(to.day, to.time)

    if (!since || !until) {
      setRangeError("Pick a day and a time for both ends.")
    } else if (since >= until) {
      setRangeError("The start must be before the end.")
    } else {
      setRangeError(null)
      onViewChange({
        ...view,
        since: since.toISOString(),
        until: until.toISOString(),
      })
    }
  }

  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-end gap-x-4 gap-y-3">
        <Field className="w-28 gap-1">
          <FieldLabel htmlFor="log-lines">Lines</FieldLabel>
          <Select
            items={LINE_ITEMS}
            value={String(view.lines ?? DEFAULT_LINES)}
            onValueChange={(value) => {
              const lines = Number(value)

              onViewChange({
                ...view,
                lines: lines === DEFAULT_LINES ? undefined : lines,
              })
            }}
          >
            <SelectTrigger id="log-lines" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                {LINE_ITEMS.map((item) => (
                  <SelectItem key={item.value} value={item.value}>
                    {item.label}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        </Field>
        <Field className="w-48 gap-1">
          <FieldLabel htmlFor="log-mode">Show</FieldLabel>
          <Select
            items={MODE_ITEMS}
            value={mode}
            onValueChange={(value) => {
              setMode(value as string)

              // Live starts at once; a range waits for its times.
              if (value === "live" && hasRange) {
                onViewChange({ ...view, since: undefined, until: undefined })
              }
            }}
          >
            <SelectTrigger id="log-mode" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                {MODE_ITEMS.map((item) => (
                  <SelectItem key={item.value} value={item.value}>
                    {item.label}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
        </Field>

        {mode === "between" ? (
          <form
            onSubmit={showRange}
            className="flex flex-wrap items-end gap-x-4 gap-y-3"
          >
            <MomentField
              id="log-from"
              label="From"
              value={from}
              onChange={setFrom}
            />
            <MomentField id="log-to" label="To" value={to} onChange={setTo} />
            <Button type="submit" variant="outline">
              Show
            </Button>
          </form>
        ) : null}
      </div>
      {rangeError ? (
        <p role="alert" className="text-sm text-destructive">
          {rangeError}
        </p>
      ) : null}
    </div>
  )
}

type Moment = { day: string; time: string }

/** A moment as the fields hold it: a local day and a time of day. */
function partsOf(iso: string): Moment {
  const date = new Date(iso)

  return { day: dayOfDate(date), time: timeOfDate(date) }
}

/** A day in the calendar and a time of day, to the second. */
function MomentField({
  id,
  label,
  value,
  onChange,
}: {
  id: string
  label: string
  value: Moment
  onChange: (value: Moment) => void
}) {
  return (
    <Field className="w-auto gap-1">
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <div className="flex flex-wrap gap-x-3 gap-y-1">
        <div className="flex flex-col gap-0.5">
          <span aria-hidden className="text-xs text-muted-foreground">
            Date
          </span>
          <DatePicker
            id={id}
            className="w-36"
            value={value.day}
            onChange={(day) => onChange({ ...value, day: day ?? "" })}
          />
        </div>
        <div className="flex flex-col gap-0.5">
          <span aria-hidden className="text-xs text-muted-foreground">
            Time
          </span>
          {/* shadcn's time picker: typed to the second, without the
              browser's clock button. */}
          <Input
            type="time"
            step={1}
            aria-label={`${label}, time of day`}
            className="w-32 appearance-none bg-background [&::-webkit-calendar-picker-indicator]:hidden [&::-webkit-calendar-picker-indicator]:appearance-none"
            value={value.time}
            onChange={(event) =>
              onChange({ ...value, time: event.target.value })
            }
          />
        </div>
      </div>
    </Field>
  )
}

/** Reads one page of the log to its end. */
async function readPage(path: string, signal: AbortSignal): Promise<Page> {
  const page: Page = { lines: [], isCut: false }
  let failure: string | null = null

  await readEventStream(path, signal, (event) => {
    if (event.event === "log") {
      page.lines.push(parseLine(event.data))
    } else if (event.event === "end") {
      page.isCut = (JSON.parse(event.data) as { cut?: boolean }).cut === true
    } else if (event.event === "error") {
      failure =
        (JSON.parse(event.data) as { detail?: string }).detail ||
        "The log could not be read."
    }
  })

  if (failure !== null) {
    throw new Error(failure)
  }

  return page
}

function parseLine(data: string): Omit<LogLine, "id"> {
  const line = JSON.parse(data) as { stream: LogLine["stream"]; text: string }

  return { stream: line.stream, ...splitStamp(line.text) }
}

function LogStream({
  serverId,
  containerId,
  lineCount,
  range,
  isShowingStamps,
  onStampsChange,
  onReconnect,
}: {
  serverId: string
  containerId: string
  lineCount: number
  range: Range | undefined
  isShowingStamps: boolean
  onStampsChange: (isShowing: boolean) => void
  onReconnect: () => void
}) {
  const isLive = range === undefined
  const [lines, setLines] = useState<LogLine[]>([])
  const [status, setStatus] = useState<Status>("connecting")
  const [error, setError] = useState<unknown>(null)
  // Whether the line limit cut the range short.
  const [isCut, setIsCut] = useState(false)
  const [paging, setPaging] = useState<"older" | "newer" | null>(null)
  const [pageError, setPageError] = useState<unknown>(null)
  // The first line of the whole log and the newest one written, once a
  // page has reached them. Lines dropped from the screen undo this, as the
  // line on screen is then another one.
  const [startId, setStartId] = useState<number | null>(null)
  const [newestId, setNewestId] = useState<number | null>(null)
  const [isWrapping, setIsWrapping] = useState(true)
  const [isAtEnd, setIsAtEnd] = useState(isLive)
  const scroller = useRef<HTMLDivElement>(null)
  const searchField = useRef<HTMLInputElement>(null)
  const nextId = useRef(0)
  // Pages stop being read when the stream's view goes away.
  const signal = useRef<AbortSignal | null>(null)
  const [query, setQuery] = useState("")
  // The current match as "lineId:offset", so it stays on the same text when
  // new lines arrive or old ones are dropped.
  const [currentMatch, setCurrentMatch] = useState<string | null>(null)
  const [isOnlyMatching, setIsOnlyMatching] = useState(false)

  const basePath =
    `/servers/${encodeURIComponent(serverId)}/docker/containers/` +
    `${encodeURIComponent(containerId)}/logs`

  useMountEffect(() => {
    const abort = new AbortController()

    signal.current = abort.signal

    // Docker's timestamps are always asked for: paging starts at a line's
    // own time. Whether they are shown is up to the reader.
    const params = new URLSearchParams({ timestamps: "true" })

    if (range) {
      params.set("since", range.since)
      params.set("until", range.until)
      params.set("limit", String(lineCount))
    } else {
      params.set("follow", "true")
      params.set("tail", String(lineCount))
    }

    // Lines arrive in bursts. They are collected and shown once per frame,
    // so a chatty container does not make the page render per line.
    let pending: LogLine[] = []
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

    readEventStream(`${basePath}?${params}`, abort.signal, (event) => {
      if (event.event === "log") {
        pending.push({ id: nextId.current++, ...parseLine(event.data) })

        if (isLive) {
          setStatus("live")
        }

        if (frame === 0) {
          frame = requestAnimationFrame(flush)
        }
      } else if (event.event === "end") {
        setIsCut((JSON.parse(event.data) as { cut?: boolean }).cut === true)
      } else if (event.event === "error") {
        const problem = JSON.parse(event.data) as { detail?: string }

        setError(new Error(problem.detail || "The log stream failed."))
        setStatus("failed")
      }
    })
      .then(() => {
        if (!abort.signal.aborted) {
          cancelAnimationFrame(frame)
          flush()
          // A live log that closes by itself means the container stopped;
          // a range is complete.
          setStatus((current) =>
            current === "failed" ? current : isLive ? "ended" : "done"
          )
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

  /**
   * Adds the PAGE_LINES lines before the oldest one shown, or after the
   * newest. The screen stays on the lines the reader was looking at.
   */
  async function loadPage(direction: "older" | "newer") {
    const edge = direction === "older" ? lines[0] : lines[lines.length - 1]

    if (!edge?.at || !signal.current) {
      return
    }

    const params = new URLSearchParams({ timestamps: "true" })

    if (direction === "older") {
      params.set("until", edge.at)
      params.set("tail", String(PAGE_LINES))
    } else {
      params.set("since", edge.at)
      params.set("limit", String(PAGE_LINES))
    }

    setPaging(direction)
    setPageError(null)

    let page: Page

    try {
      page = await readPage(`${basePath}?${params}`, signal.current)
    } catch (reason) {
      if (!signal.current.aborted) {
        setPageError(reason)
        setPaging(null)
      }

      return
    }

    // New lines only arrive at the newest end, so the lines at the edge
    // of the page are still the ones on screen.
    const fresh = withoutShown(
      page.lines.map((line) => ({ ...line, id: nextId.current++ })),
      lines,
      edge.at
    )
    // The oldest line on screen, and where it and the view are now: after
    // the older lines are added above it, the view moves down by as much as
    // this line did.
    const box = scroller.current
    const anchor = box?.firstElementChild
    const anchorBefore =
      anchor instanceof HTMLElement ? anchor.offsetTop : undefined
    const scrollBefore = box?.scrollTop ?? 0

    // Rendered at once, so the scroll position can be kept below.
    flushSync(() => {
      setLines((current) => {
        if (direction === "older") {
          // A range drops the newest lines past the limit; a live log does
          // not page back that far.
          return [...fresh, ...current].slice(0, MAX_LINES)
        }

        const merged = [...current, ...fresh]

        return merged.slice(Math.max(0, merged.length - MAX_LINES))
      })
    })

    // Set, not added to what the view has now: most browsers have already
    // moved it to keep the same lines in sight, unless it was at the very
    // top. Adding to that put the reader a page further down.
    if (
      direction === "older" &&
      box &&
      anchor instanceof HTMLElement &&
      anchor.isConnected &&
      anchorBefore !== undefined
    ) {
      box.scrollTop = scrollBefore + (anchor.offsetTop - anchorBefore)
    }

    // The note about the cut range is answered once Next has added lines.
    if (direction === "newer") {
      setIsCut(false)
    }

    // Without a cut the page reached the start or the newest line.
    if (!page.isCut) {
      if (direction === "older") {
        setStartId(fresh[0]?.id ?? edge.id)
      } else {
        setNewestId(fresh.at(-1)?.id ?? edge.id)
      }
    }

    setPaging(null)
  }

  // Keeps the view on the newest line while the reader is at the end of a
  // live log. A new function each render, so React calls it after every
  // render: new lines, "Jump to newest" and wrapping on or off.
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

  const isAtStart = startId !== null && lines[0]?.id === startId
  const isAtNewest = newestId !== null && lines.at(-1)?.id === newestId
  const isFull = isLive && lines.length + PAGE_LINES > MAX_LINES
  const isReady = status !== "connecting" && lines.length > 0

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

    if (element && isLive) {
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
            `Following live, ${linesText(lines.length)} shown`
          ) : status === "ended" ? (
            "The log ended. The container is not running."
          ) : status === "done" ? (
            spanText(lines)
          ) : (
            "The log stopped."
          )}
        </p>
        <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
          <Field orientation="horizontal" className="w-auto">
            <Checkbox
              id="log-stamps"
              checked={isShowingStamps}
              onCheckedChange={(checked) => onStampsChange(checked === true)}
            />
            <FieldLabel
              htmlFor="log-stamps"
              className="font-normal tracking-normal normal-case"
            >
              Timestamps
            </FieldLabel>
          </Field>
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
              {linesText(lines.length)}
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
          <AlertTitle>The log could not be read</AlertTitle>
          <AlertDescription>{messageOf(error)}</AlertDescription>
          <AlertAction>
            <Button variant="outline" size="sm" onClick={onReconnect}>
              <RefreshCwIcon data-icon="inline-start" />
              Try again
            </Button>
          </AlertAction>
        </Alert>
      ) : null}

      {isReady ? (
        <PageBar>
          {isAtStart ? (
            <span>This is the start of the log.</span>
          ) : isFull ? (
            <span>
              {`At most ${MAX_LINES.toLocaleString("en")} lines are kept on screen. Pick a range to read further back.`}
            </span>
          ) : (
            <Button
              variant="outline"
              size="sm"
              disabled={paging !== null}
              onClick={() => void loadPage("older")}
            >
              {paging === "older" ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <ArrowUpIcon data-icon="inline-start" />
              )}
              {`Previous ${PAGE_LINES.toLocaleString("en")}`}
            </Button>
          )}
          {isCut && !isLive ? (
            <span>
              {`The range has more than ${linesText(lineCount)}. Next ${PAGE_LINES.toLocaleString("en")} adds the lines after these.`}
            </span>
          ) : null}
        </PageBar>
      ) : null}

      {pageError !== null ? (
        <p role="alert" className="text-sm text-destructive">
          {`More lines could not be read: ${messageOf(pageError)}`}
        </p>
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
              {isLive
                ? "This container has not written anything yet."
                : "Nothing was written between these times."}
            </p>
          ) : null}
          {shownLines.map((line, index) => (
            <div
              key={line.id}
              ref={
                isLive && index === shownLines.length - 1
                  ? keepAtEnd
                  : undefined
              }
              className={cn(
                isWrapping ? "break-all whitespace-pre-wrap" : "whitespace-pre",
                // Error output is marked by weight as well as by color.
                line.stream === "stderr" && "font-semibold text-destructive"
              )}
            >
              {isShowingStamps && line.at ? (
                <span className="font-normal text-muted-foreground">
                  {`${stampText(line.at)} `}
                </span>
              ) : null}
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
        {isLive && !isAtEnd && lines.length > 0 ? (
          <Button
            size="sm"
            className="absolute right-4 bottom-4"
            onClick={() => setIsAtEnd(true)}
          >
            Jump to newest
          </Button>
        ) : null}
      </div>

      {/* A live log already has the newest lines. */}
      {isReady && !isLive ? (
        <PageBar>
          {isAtNewest ? (
            <span>This is the newest line. Pick Live to follow the log.</span>
          ) : (
            <Button
              variant="outline"
              size="sm"
              disabled={paging !== null}
              onClick={() => void loadPage("newer")}
            >
              {paging === "newer" ? (
                <Spinner data-icon="inline-start" />
              ) : (
                <ArrowDownIcon data-icon="inline-start" />
              )}
              {`Next ${PAGE_LINES.toLocaleString("en")}`}
            </Button>
          )}
        </PageBar>
      ) : null}
    </div>
  )
}

function PageBar({ children }: { children: ReactNode }) {
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-2 text-sm text-muted-foreground">
      {children}
    </div>
  )
}

function linesText(count: number): string {
  return `${count.toLocaleString("en")} ${count === 1 ? "line" : "lines"}`
}

/** "1,000 lines, from 8 Dec 2026, 14:00:01 to 8 Dec 2026, 14:09:58". */
function spanText(lines: LogLine[]): string {
  const first = lines[0]?.at
  const last = lines.at(-1)?.at

  if (!first || !last) {
    return `${linesText(lines.length)} shown`
  }

  return `${linesText(lines.length)}, from ${lineTime.format(Date.parse(first))} to ${lineTime.format(Date.parse(last))}`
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
