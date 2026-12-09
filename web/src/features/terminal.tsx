import { useRef, useState, type KeyboardEvent } from "react"
import { FitAddon } from "@xterm/addon-fit"
import { Terminal as Xterm } from "@xterm/xterm"
import { PlusIcon, RefreshCwIcon, TerminalIcon, XIcon } from "lucide-react"

import "@xterm/xterm/css/xterm.css"

import { API_BASE } from "@/api/client"
import { Button } from "@/components/ui/button"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { useMountEffect } from "@/lib/use-mount-effect"
import { cn } from "@/lib/utils"

/** How many terminals one page may have open. */
export const MAX_TABS = 5

type Status =
  | { kind: "connecting" }
  | { kind: "open" }
  | { kind: "exited"; code: number }
  | { kind: "closed"; reason: string }

/** What the tab row shows about a terminal. */
type TabState = "connecting" | "open" | "closing" | "ended"

/** The colors of the terminal. Program output assumes a dark background. */
const THEME = {
  background: "#101314",
  foreground: "#f4f6f6",
  cursor: "#b8ef43",
  selectionBackground: "#3a4a1f",
}

/** What differs between a shell in a container and one on a server. */
type Target = {
  /** The API path of the WebSocket, without the size. */
  path: string
  /** What the terminal is called for screen readers. */
  label: string
  /** The line shown while the shell is open. */
  connected: string
  /** Why it most likely could not be opened. The browser is not told. */
  unopened: string
}

/**
 * Shells inside a container, one per tab. Keystrokes and output travel over
 * one WebSocket per shell as raw bytes; the terminal's size is sent
 * whenever it changes.
 */
export function ContainerTerminal({
  serverId,
  containerId,
}: {
  serverId: string
  containerId: string
}) {
  return (
    <TerminalTabs
      target={{
        path:
          `/servers/${encodeURIComponent(serverId)}/docker/containers/` +
          `${encodeURIComponent(containerId)}/exec`,
        label: "Container terminal",
        connected: "Connected to /bin/sh. Type exit to close the shell.",
        unopened:
          "The terminal could not be opened. The container may have stopped, or you may not be allowed to open one here.",
      }}
    />
  )
}

/** Shells on the server itself, started by its agent, one per tab. */
export function HostTerminal({ serverId }: { serverId: string }) {
  return (
    <TerminalTabs
      target={{
        path: `/servers/${encodeURIComponent(serverId)}/terminal`,
        label: "Server terminal",
        connected: "Connected. Type exit to close the shell.",
        unopened:
          "The terminal could not be opened. The server may be offline, its agent may have the terminal turned off or be too old, or you may not be allowed to open one here.",
      }}
    />
  )
}

type Tab = {
  /** Unique on the page, for keys and element IDs. */
  id: number
  /** "Terminal 2". The lowest number that is free when it opens. */
  number: number
  /** Counts "Start again", so the key mounts a fresh shell. */
  attempt: number
}

/**
 * A row of tabs, one shell each. Tabs that are not shown stay mounted and
 * connected; closing a tab ends its shell.
 */
function TerminalTabs({ target }: { target: Target }) {
  const nextId = useRef(2)
  const [tabs, setTabs] = useState<Tab[]>([{ id: 1, number: 1, attempt: 0 }])
  const [activeId, setActiveId] = useState(1)
  const [states, setStates] = useState<Record<number, TabState>>({})
  const tabButtons = useRef(new Map<number, HTMLButtonElement>())

  function open() {
    const used = new Set(tabs.map((tab) => tab.number))
    let number = 1

    while (used.has(number)) {
      number++
    }

    const id = nextId.current++

    setTabs([...tabs, { id, number, attempt: 0 }])
    setActiveId(id)
  }

  function close(id: number) {
    const index = tabs.findIndex((tab) => tab.id === id)
    const rest = tabs.filter((tab) => tab.id !== id)

    setTabs(rest)

    if (id === activeId && rest.length > 0) {
      // The neighbour to the right, or to the left at the end of the row.
      setActiveId(rest[Math.min(index, rest.length - 1)].id)
    }
  }

  function startAgain(id: number) {
    setTabs(
      tabs.map((tab) =>
        tab.id === id ? { ...tab, attempt: tab.attempt + 1 } : tab
      )
    )
  }

  // Arrow keys move between tabs, as in every tab row.
  function onKeyDown(event: KeyboardEvent, index: number) {
    const moves: Record<string, number> = {
      ArrowLeft: index - 1,
      ArrowRight: index + 1,
      Home: 0,
      End: tabs.length - 1,
    }
    const next = moves[event.key]

    if (next === undefined) {
      return
    }

    event.preventDefault()

    const tab = tabs[(next + tabs.length) % tabs.length]

    setActiveId(tab.id)
    tabButtons.current.get(tab.id)?.focus()
  }

  if (tabs.length === 0) {
    return (
      <Empty className="border">
        <EmptyHeader>
          <EmptyTitle>No terminal open</EmptyTitle>
          <EmptyDescription>
            Every terminal on this page was closed, and its shell ended.
          </EmptyDescription>
        </EmptyHeader>
        <EmptyContent>
          <Button onClick={open}>
            <TerminalIcon data-icon="inline-start" />
            Open a terminal
          </Button>
        </EmptyContent>
      </Empty>
    )
  }

  const isFull = tabs.length >= MAX_TABS

  return (
    <div className="flex flex-col gap-3">
      {/* On a phone the row scrolls sideways; the page does not. The line
          under the row belongs to the box around it: the shown tab's
          underline lies on that line, and inside the scrolling row it stuck
          out below and brought a scrollbar. */}
      <div className="border-b">
        <div className="-mb-px flex items-end gap-2 overflow-x-auto pb-px">
          <div
            role="tablist"
            aria-label="Terminals"
            className="flex shrink-0 items-end"
          >
            {tabs.map((tab, index) => {
              const isActive = tab.id === activeId
              const state = states[tab.id] ?? "connecting"
              const name = `Terminal ${tab.number}`

              return (
                <div
                  key={tab.id}
                  className={cn(
                    "relative flex items-center",
                    // The shown tab is underlined, as the page's own tabs are.
                    isActive &&
                      "after:absolute after:inset-x-0 after:-bottom-px after:h-0.5 after:bg-foreground"
                  )}
                >
                  <button
                    ref={(node) => {
                      if (node) {
                        tabButtons.current.set(tab.id, node)
                      } else {
                        tabButtons.current.delete(tab.id)
                      }
                    }}
                    type="button"
                    role="tab"
                    id={`terminal-tab-${tab.id}`}
                    aria-selected={isActive}
                    aria-controls={`terminal-panel-${tab.id}`}
                    tabIndex={isActive ? 0 : -1}
                    onClick={() => setActiveId(tab.id)}
                    onKeyDown={(event) => onKeyDown(event, index)}
                    className={cn(
                      "flex h-10 items-center gap-2 pr-1 pl-3 text-xs font-semibold tracking-wider whitespace-nowrap uppercase outline-none hover:text-foreground focus-visible:ring-[3px] focus-visible:ring-ring/50 max-sm:h-11",
                      isActive ? "text-foreground" : "text-foreground/60"
                    )}
                  >
                    {name}
                    <TabMark state={state} />
                  </button>
                  <Button
                    variant="ghost"
                    size="icon-xs"
                    className="mr-1"
                    aria-label={`Close ${name}`}
                    title="Close this terminal and end its shell"
                    onClick={() => close(tab.id)}
                  >
                    <XIcon />
                  </Button>
                </div>
              )
            })}
          </div>
          <Button
            variant="ghost"
            size="icon-sm"
            className="mb-1 shrink-0"
            aria-label="Open another terminal"
            title={
              isFull
                ? `At most ${MAX_TABS} terminals can be open on this page.`
                : "Open another terminal"
            }
            disabled={isFull}
            onClick={open}
          >
            <PlusIcon />
          </Button>
        </div>
      </div>

      {tabs.map((tab) => (
        <div
          key={tab.id}
          role="tabpanel"
          id={`terminal-panel-${tab.id}`}
          aria-labelledby={`terminal-tab-${tab.id}`}
          hidden={tab.id !== activeId}
        >
          <TerminalSession
            key={tab.attempt}
            target={target}
            isShown={tab.id === activeId}
            onStateChange={(state) =>
              setStates((current) => ({ ...current, [tab.id]: state }))
            }
            onStartAgain={() => startAgain(tab.id)}
          />
        </div>
      ))}
    </div>
  )
}

/** What the tab says about its shell, beside its name. */
function TabMark({ state }: { state: TabState }) {
  if (state === "ended") {
    return (
      <span className="flex items-center gap-1.5 font-normal tracking-normal text-muted-foreground normal-case">
        <span
          aria-hidden="true"
          className="size-2 rounded-full border border-muted-foreground"
        />
        ended
      </span>
    )
  }

  if (state === "closing") {
    return (
      // Amber marks it, as states do elsewhere; the words stay readable.
      <span className="flex items-center gap-1.5 font-normal tracking-normal text-muted-foreground normal-case">
        <span aria-hidden="true" className="size-2 rounded-full bg-warning" />
        closing soon
      </span>
    )
  }

  return null
}

function TerminalSession({
  target,
  isShown,
  onStateChange,
  onStartAgain,
}: {
  target: Target
  isShown: boolean
  onStateChange: (state: TabState) => void
  onStartAgain: () => void
}) {
  const { path, unopened } = target
  const host = useRef<HTMLDivElement>(null)
  const [status, setStatus] = useState<Status>({ kind: "connecting" })
  // Once Kaze warned that the shell closes for lack of activity: the
  // seconds it gave, and how many of them are left.
  const [warning, setWarning] = useState<{
    total: number
    left: number
  } | null>(null)
  const xterm = useRef<Xterm | null>(null)

  useMountEffect(() => {
    const element = host.current
    if (!element) {
      return undefined
    }

    onStateChange("connecting")

    const terminal = new Xterm({
      fontFamily:
        "ui-monospace, 'SF Mono', Menlo, Consolas, 'Liberation Mono', monospace",
      fontSize: 13,
      // A blinking cursor is motion with no information in it.
      cursorBlink: false,
      scrollback: 5000,
      theme: THEME,
    })
    const fit = new FitAddon()

    xterm.current = terminal
    terminal.loadAddon(fit)
    terminal.open(element)

    // A hidden tab has no size. Fitting it then would tell the shell its
    // terminal is two columns wide.
    const fitIfShown = () => {
      if (element.clientWidth > 0 && element.clientHeight > 0) {
        fit.fit()
      }
    }

    fitIfShown()

    const scheme = window.location.protocol === "https:" ? "wss" : "ws"
    const socket = new WebSocket(
      `${scheme}://${window.location.host}${API_BASE}${path}` +
        `?cols=${terminal.cols}&rows=${terminal.rows}`
    )

    socket.binaryType = "arraybuffer"

    const encoder = new TextEncoder()
    // Set when the server said why it is closing, so the close that
    // follows is not reported as a lost connection.
    let hasEnded = false
    let wasOpen = false
    // Kept here too, so output does not cause a render per piece.
    let isWarned = false
    // Counts the seconds of the warning down on screen.
    let countdown: number | undefined

    const stopWarning = () => {
      isWarned = false
      window.clearInterval(countdown)
      setWarning(null)
    }

    // Typing and output both keep the shell open; the warning goes.
    const clearWarning = () => {
      if (isWarned) {
        stopWarning()
        onStateChange("open")
      }
    }

    const end = (next: Status) => {
      hasEnded = true
      stopWarning()
      setStatus(next)
      onStateChange("ended")
    }

    socket.onopen = () => {
      wasOpen = true
      setStatus({ kind: "open" })
      onStateChange("open")

      if (element.clientWidth > 0) {
        terminal.focus()
      }
    }

    socket.onmessage = (event: MessageEvent<ArrayBuffer | string>) => {
      if (typeof event.data !== "string") {
        clearWarning()
        terminal.write(new Uint8Array(event.data))

        return
      }

      // Text messages are about the session itself, not output.
      const message = JSON.parse(event.data) as {
        type?: string
        code?: number
        seconds?: number
      }

      if (message.type === "exit") {
        end({ kind: "exited", code: message.code ?? 0 })
      } else if (message.type === "idle") {
        end({
          kind: "closed",
          reason:
            "Closed because nothing happened in it for a long time. An open shell that nobody watches is a risk.",
        })
      } else if (message.type === "idle_warning") {
        const total = message.seconds ?? 60
        // Worked out from the clock: a browser slows the timers of a page
        // that is not in front.
        const closesAt = Date.now() + total * 1000

        isWarned = true
        window.clearInterval(countdown)
        setWarning({ total, left: total })
        countdown = window.setInterval(() => {
          const left = Math.ceil((closesAt - Date.now()) / 1000)

          setWarning({ total, left: Math.max(1, left) })
        }, 1000)
        onStateChange("closing")
      }
    }

    socket.onclose = () => {
      if (hasEnded) {
        return
      }

      end({
        kind: "closed",
        reason: wasOpen ? "The connection was lost." : unopened,
      })
    }

    const typed = terminal.onData((data) => {
      if (socket.readyState === WebSocket.OPEN) {
        clearWarning()
        socket.send(encoder.encode(data))
      }
    })

    const resized = terminal.onResize(({ cols, rows }) => {
      if (socket.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify({ type: "resize", cols, rows }))
      }
    })

    // Also fires when a hidden tab is shown again.
    const observer = new ResizeObserver(fitIfShown)
    observer.observe(element)

    return () => {
      window.clearInterval(countdown)
      observer.disconnect()
      typed.dispose()
      resized.dispose()
      socket.onclose = null
      socket.close()
      terminal.dispose()
      xterm.current = null
    }
  })

  const isOver = status.kind === "exited" || status.kind === "closed"

  return (
    <div className="flex flex-col gap-3">
      {/* As tall as the warning, so the terminal does not move when the
          warning takes the place of the line about the shell. */}
      <div className="flex min-h-9 flex-wrap items-center justify-between gap-x-6 gap-y-2">
        {warning !== null ? (
          // Above the terminal, not over it: there it hid a line of output.
          // Inside the frame it would change the terminal's size, and a
          // new size counts as activity.
          <p
            // A hidden tab does not speak up.
            role={isShown ? "alert" : undefined}
            // Dark text on the dark theme's brighter amber, in both themes.
            className="dark w-full bg-warning px-3 py-2 text-sm font-medium text-background"
            // A click on the notice is not a key; the terminal keeps focus.
            onMouseDown={(event) => {
              event.preventDefault()
              xterm.current?.focus()
            }}
          >
            {/* Read out once, with the seconds Kaze gave: the seconds
                counting down would be read out every second. */}
            <span className="sr-only">
              {`Closing in ${secondsText(warning.total)}. `}
            </span>
            <span aria-hidden="true">
              {`Closing in ${secondsText(warning.left)}. `}
            </span>
            Press any key to keep it open.
          </p>
        ) : (
          <p
            className="flex items-center gap-2 text-sm text-muted-foreground"
            // A hidden tab does not speak up.
            role={isShown ? "status" : undefined}
          >
            {status.kind === "connecting" ? (
              <>
                <Spinner /> Opening a shell
              </>
            ) : status.kind === "open" ? (
              target.connected
            ) : status.kind === "exited" ? (
              `The shell ended with exit code ${status.code}.`
            ) : (
              status.reason
            )}
          </p>
        )}
        {isOver ? (
          <Button variant="outline" size="sm" onClick={onStartAgain}>
            <RefreshCwIcon data-icon="inline-start" />
            Start again
          </Button>
        ) : null}
      </div>
      <div
        className="terminal-frame h-[60svh] min-h-64 overflow-hidden p-2"
        style={{ backgroundColor: THEME.background }}
      >
        <div ref={host} className="size-full" aria-label={target.label} />
      </div>
    </div>
  )
}

/** "1 second", "30 seconds". */
function secondsText(count: number): string {
  return count === 1 ? "1 second" : `${count} seconds`
}
