import { useRef, useState, type KeyboardEvent } from "react"
import { useQueryClient, useSuspenseQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { FitAddon } from "@xterm/addon-fit"
import { Terminal as Xterm } from "@xterm/xterm"
import {
  PlusIcon,
  RefreshCwIcon,
  TerminalIcon,
  UnplugIcon,
  XIcon,
} from "lucide-react"
import { toast } from "sonner"

import "@xterm/xterm/css/xterm.css"

import {
  API_BASE,
  api,
  isStatus,
  messageOf,
  unwrap,
  type OpenTerminal,
} from "@/api/client"
import { serverQuery, terminalsQuery } from "@/api/queries"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { dateTime } from "@/lib/format"
import { useMountEffect } from "@/lib/use-mount-effect"
import { cn } from "@/lib/utils"

/**
 * How many terminals one user may have open on one server, container
 * shells included. Kaze refuses one more. With an agent that does not keep
 * terminals, it is how many one page may have open.
 */
export const MAX_TABS = 5

/** The most minutes that can be picked: a day. */
const MAX_IDLE_MINUTES = 1440

type Status =
  | { kind: "connecting" }
  | { kind: "open" }
  | { kind: "exited"; code: number }
  | { kind: "closed"; reason: string }
  /** Kept on the server; this window is no longer attached to it. */
  | { kind: "detached"; reason: string }

/** What the tab row shows about a terminal. */
type TabState = "connecting" | "open" | "closing" | "ended" | "detached"

/** The colors of the terminal. Program output assumes a dark background. */
const THEME = {
  background: "#101314",
  foreground: "#f4f6f6",
  cursor: "#b8ef43",
  selectionBackground: "#3a4a1f",
}

/** What differs between a shell in a container and one on a server. */
type Target = {
  serverId: string
  /** The API path of the WebSocket that opens a new shell, without the size. */
  path: string
  /** Whether an open terminal of the server belongs on this page. */
  belongs: (terminal: OpenTerminal) => boolean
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
  keepsTerminals,
  idleMinutes,
}: {
  serverId: string
  containerId: string
  /** Whether the server's agent keeps terminals open across reloads. */
  keepsTerminals: boolean
  /** The server's idle limit of a new terminal, in minutes. */
  idleMinutes: number
}) {
  return (
    <TerminalTabs
      keepsTerminals={keepsTerminals}
      idleMinutes={idleMinutes}
      target={{
        serverId,
        path:
          `/servers/${encodeURIComponent(serverId)}/docker/containers/` +
          `${encodeURIComponent(containerId)}/exec`,
        belongs: (terminal) =>
          terminal.kind === "exec" && terminal.container_id === containerId,
        label: "Container terminal",
        connected: "Connected to /bin/sh. Type exit to close the shell.",
        unopened: `The terminal could not be opened. The container may have stopped, you may have ${MAX_TABS} terminals open on this server already, or you may not be allowed to open one here.`,
      }}
    />
  )
}

/** Shells on the server itself, started by its agent, one per tab. */
export function HostTerminal({
  serverId,
  keepsTerminals,
  idleMinutes,
}: {
  serverId: string
  /** Whether the server's agent keeps terminals open across reloads. */
  keepsTerminals: boolean
  /** The server's idle limit of a new terminal, in minutes. */
  idleMinutes: number
}) {
  return (
    <TerminalTabs
      keepsTerminals={keepsTerminals}
      idleMinutes={idleMinutes}
      target={{
        serverId,
        path: `/servers/${encodeURIComponent(serverId)}/terminal`,
        belongs: (terminal) => terminal.kind === "host",
        label: "Server terminal",
        connected: "Connected. Type exit to close the shell.",
        unopened: `The terminal could not be opened. The server may be offline, its agent may have the terminal turned off, you may have ${MAX_TABS} terminals open on this server already, or you may not be allowed to open one here.`,
      }}
    />
  )
}

type Tab = {
  /** Unique on the page, for keys and element IDs. */
  id: number
  /** "Terminal 2". The lowest number that is free when it opens. */
  number: number
  /** Counts reconnects and "Start again", so the key mounts a fresh session. */
  attempt: number
  /** The shell the server keeps for this tab, once it said which. */
  shellId?: string
  /** The idle limit picked when the tab opened its shell, if it did. */
  idleMinutes?: number
  /** When the server ends the kept shell however busy it is. */
  expiresAt?: string
}

function TerminalTabs({
  target,
  keepsTerminals,
  idleMinutes,
}: {
  target: Target
  keepsTerminals: boolean
  idleMinutes: number
}) {
  // Read once: a server that drops and comes back must not swap the tabs.
  const [isKept] = useState(keepsTerminals)

  if (!isKept) {
    return (
      <div className="flex flex-col gap-3">
        <p className="text-sm text-muted-foreground">
          This server&apos;s agent ends a terminal when the page reloads or the
          connection drops. Upgrade the agent to keep terminals open.
        </p>
        <TabRow
          target={target}
          kept={[]}
          elsewhere={0}
          isKept={false}
          defaultMinutes={idleMinutes}
        />
      </div>
    )
  }

  return <KeptTabs target={target} idleMinutes={idleMinutes} />
}

/** The tabs of a server whose agent keeps terminals: yours come back. */
function KeptTabs({
  target,
  idleMinutes,
}: {
  target: Target
  idleMinutes: number
}) {
  // Read once, fresh, when the page opens: the tabs then follow their own
  // shells.
  const { data } = useSuspenseQuery({
    ...terminalsQuery(target.serverId),
    staleTime: 0,
    gcTime: 0,
  })
  const kept = data.filter(target.belongs)

  return (
    <TabRow
      target={target}
      kept={kept}
      elsewhere={data.length - kept.length}
      isKept
      defaultMinutes={idleMinutes}
    />
  )
}

/**
 * A row of tabs, one shell each. Tabs that are not shown stay mounted and
 * connected; closing a tab ends its shell. When the server keeps shells,
 * leaving the page or reloading it does not.
 */
function TabRow({
  target,
  kept,
  elsewhere,
  isKept,
  defaultMinutes,
}: {
  target: Target
  /** Your open shells that belong on this page, oldest first. */
  kept: OpenTerminal[]
  /** How many of your open shells on this server belong elsewhere. */
  elsewhere: number
  isKept: boolean
  /** The server's idle limit, which the field starts with. */
  defaultMinutes: number
}) {
  const nextId = useRef(kept.length + 2)
  const [tabs, setTabs] = useState<Tab[]>(() =>
    kept.length > 0
      ? kept.map((terminal, index) => ({
          id: index + 1,
          number: index + 1,
          attempt: 0,
          shellId: terminal.id,
          expiresAt: terminal.expires_at,
        }))
      : // None opens by itself: the idle limit is picked first.
        []
  )
  // Typed as text, so a half-typed number stays as it is. It starts with
  // the server's own limit, read once: what is typed stays.
  const [minutes, setMinutes] = useState(String(defaultMinutes))
  const pickedMinutes = parseMinutes(minutes)
  const [activeId, setActiveId] = useState(1)
  const [states, setStates] = useState<Record<number, TabState>>({})
  // Whether a tab was closed here, for what the empty page says.
  const [hasClosed, setHasClosed] = useState(false)
  const tabButtons = useRef(new Map<number, HTMLButtonElement>())
  // Tabs closed by the user: their shells end. Any other unmount, such as
  // leaving the page, only lets go of a kept shell.
  const closed = useRef(new Set<number>())

  function open() {
    const used = new Set(tabs.map((tab) => tab.number))
    let number = 1

    while (used.has(number)) {
      number++
    }

    if (pickedMinutes === undefined) {
      return
    }

    const id = nextId.current++

    setTabs([...tabs, { id, number, attempt: 0, idleMinutes: pickedMinutes }])
    setActiveId(id)
  }

  function close(id: number) {
    const index = tabs.findIndex((tab) => tab.id === id)
    const rest = tabs.filter((tab) => tab.id !== id)

    closed.current.add(id)
    setTabs(rest)
    setHasClosed(true)

    if (id === activeId && rest.length > 0) {
      // The neighbour to the right, or to the left at the end of the row.
      setActiveId(rest[Math.min(index, rest.length - 1)].id)
    }
  }

  /** A fresh shell in the tab, or, with isReconnect, the same one again. */
  function restart(id: number, isReconnect: boolean) {
    setTabs((current) =>
      current.map((tab) =>
        tab.id === id
          ? {
              ...tab,
              attempt: tab.attempt + 1,
              shellId: isReconnect ? tab.shellId : undefined,
              expiresAt: isReconnect ? tab.expiresAt : undefined,
            }
          : tab
      )
    )
  }

  function onOpened(
    id: number,
    shellId: string | undefined,
    expiresAt: string | undefined
  ) {
    setTabs((current) =>
      current.map((tab) =>
        tab.id === id
          ? { ...tab, shellId, expiresAt: expiresAt ?? tab.expiresAt }
          : tab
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
            {hasClosed ? (
              "Every terminal on this page was closed, and its shell ended."
            ) : isKept ? (
              <>
                Pick how many minutes it may go without typing or output, then
                open one. <KeptOpen /> After 24 hours it ends in any case.
              </>
            ) : (
              "Open one to start a shell."
            )}
          </EmptyDescription>
        </EmptyHeader>
        <EmptyContent>
          <div className="flex flex-wrap items-end justify-center gap-4">
            {isKept ? (
              <IdleMinutesField value={minutes} onChange={setMinutes} />
            ) : null}
            <Button
              onClick={open}
              disabled={elsewhere >= MAX_TABS || pickedMinutes === undefined}
            >
              <TerminalIcon data-icon="inline-start" />
              Open a terminal
            </Button>
          </div>
          {isKept && pickedMinutes === undefined ? <MinutesError /> : null}
          {elsewhere >= MAX_TABS ? (
            <Elsewhere serverId={target.serverId} count={elsewhere} />
          ) : null}
        </EmptyContent>
      </Empty>
    )
  }

  const isFull = tabs.length + elsewhere >= MAX_TABS
  const fullTitle = isKept
    ? elsewhere > 0
      ? `Close one of your open terminals on this server first. ${elsewhere} of them ${elsewhere === 1 ? "is" : "are"} on other pages of this server.`
      : "Close one of your open terminals on this server first."
    : `At most ${MAX_TABS} terminals can be open on this page.`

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
            title={isFull ? fullTitle : "Open another terminal"}
            disabled={isFull || pickedMinutes === undefined}
            onClick={open}
          >
            <PlusIcon />
          </Button>
          {isKept ? (
            <IdleMinutesField
              className="mb-1 ml-auto"
              value={minutes}
              onChange={setMinutes}
            />
          ) : null}
        </div>
      </div>

      {isKept && pickedMinutes === undefined ? <MinutesError /> : null}

      {isFull && elsewhere > 0 ? (
        <Elsewhere serverId={target.serverId} count={elsewhere} />
      ) : null}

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
            shellId={tab.shellId}
            idleMinutes={isKept ? tab.idleMinutes : undefined}
            expiresAt={tab.expiresAt}
            isShown={tab.id === activeId}
            isClosed={() => closed.current.has(tab.id)}
            onOpened={(shellId, expiresAt) =>
              onOpened(tab.id, shellId, expiresAt)
            }
            onStateChange={(state) =>
              setStates((current) => ({ ...current, [tab.id]: state }))
            }
            onStartAgain={() => restart(tab.id, false)}
            onReconnect={() => restart(tab.id, true)}
          />
        </div>
      ))}
    </div>
  )
}

/** A whole number of minutes from 1 to a day, or undefined. */
function parseMinutes(text: string): number | undefined {
  if (!/^\d+$/.test(text.trim())) {
    return undefined
  }

  const minutes = Number(text)

  return minutes >= 1 && minutes <= MAX_IDLE_MINUTES ? minutes : undefined
}

/**
 * The idle limit of the terminals opened next on the page. A terminal that
 * is open keeps the one it was opened with.
 */
function IdleMinutesField({
  value,
  onChange,
  className,
}: {
  value: string
  onChange: (value: string) => void
  className?: string
}) {
  const isValid = parseMinutes(value) !== undefined

  return (
    <label
      className={cn(
        "flex shrink-0 items-center gap-2 text-sm whitespace-nowrap text-muted-foreground",
        className
      )}
      title="How long a new terminal may go without typing or output before it ends, with a window connected to it or not."
    >
      Idle limit
      <Input
        type="number"
        inputMode="numeric"
        min={1}
        max={MAX_IDLE_MINUTES}
        step={1}
        value={value}
        aria-label="Idle limit of a new terminal, in minutes"
        aria-describedby="terminal-idle-hint"
        aria-invalid={!isValid || undefined}
        onChange={(event) => onChange(event.target.value)}
        className="h-8 w-16 text-right text-foreground max-sm:h-11"
      />
      min
      <span id="terminal-idle-hint" className="sr-only">
        How long a new terminal may go without typing or output before it ends,
        with a window connected to it or not. From 1 to {MAX_IDLE_MINUTES}. Open
        terminals keep theirs.
      </span>
    </label>
  )
}

/** Under the field: why no terminal can be opened with what is in it. */
function MinutesError() {
  return (
    <p className="text-sm text-destructive">
      The idle limit is a whole number of minutes from 1 to {MAX_IDLE_MINUTES}{" "}
      (a day).
    </p>
  )
}

/**
 * Says why no terminal can be opened here, and where the ones in the way
 * are: the button's own hint only shows to a mouse.
 */
function Elsewhere({ serverId, count }: { serverId: string; count: number }) {
  return (
    <p className="text-sm text-muted-foreground">
      An account may have {MAX_TABS} terminals open on one server, and {count}{" "}
      of yours {count === 1 ? "is" : "are"} on other pages.{" "}
      <Link
        to="/servers/$serverId"
        params={{ serverId }}
        className="text-foreground underline underline-offset-4"
      >
        See your open terminals
      </Link>{" "}
      to go to one or end it.
    </p>
  )
}

/** Ends a shell the server keeps. One that has ended already is fine. */
async function endShell(serverId: string, shellId: string) {
  try {
    await unwrap(
      api.DELETE("/servers/{id}/terminals/{tid}", {
        params: { path: { id: serverId, tid: shellId } },
      })
    )
  } catch (error) {
    if (!isStatus(error, 404)) {
      toast.error("The terminal's shell could not be ended", {
        description: `${messageOf(error)} It goes on running on the server until it times out.`,
      })
    }
  }
}

/** What the tab says about its shell, beside its name. */
function TabMark({ state }: { state: TabState }) {
  if (state === "detached") {
    return (
      <span className="flex items-center gap-1.5 font-normal tracking-normal text-muted-foreground normal-case">
        <UnplugIcon aria-hidden="true" className="size-3" />
        not connected
      </span>
    )
  }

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
  shellId,
  idleMinutes,
  expiresAt,
  isShown,
  isClosed,
  onOpened,
  onStateChange,
  onStartAgain,
  onReconnect,
}: {
  target: Target
  /** A shell the server keeps, to reconnect to; none opens a new one. */
  shellId: string | undefined
  /** The idle limit to open a new shell with; none for the server's own. */
  idleMinutes: number | undefined
  /** When the server ends the kept shell however busy it is. */
  expiresAt: string | undefined
  isShown: boolean
  /** Whether the tab was closed, so its shell must end when this goes. */
  isClosed: () => boolean
  /** The server opened the shell; shellId is set when it keeps it. */
  onOpened: (shellId: string | undefined, expiresAt: string | undefined) => void
  onStateChange: (state: TabState) => void
  onStartAgain: () => void
  onReconnect: () => void
}) {
  const { serverId, unopened } = target
  const path =
    shellId === undefined
      ? target.path
      : `/servers/${encodeURIComponent(serverId)}/terminals/` +
        `${encodeURIComponent(shellId)}/attach`
  const host = useRef<HTMLDivElement>(null)
  const queryClient = useQueryClient()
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
        `?cols=${terminal.cols}&rows=${terminal.rows}` +
        (shellId === undefined && idleMinutes !== undefined
          ? `&idle_minutes=${idleMinutes}`
          : "")
    )

    socket.binaryType = "arraybuffer"

    const encoder = new TextEncoder()
    // Set when the server said why it is closing, so the close that
    // follows is not reported as a lost connection.
    let hasEnded = false
    let wasOpen = false
    // Set once this goes, for what is still under way then.
    let isGone = false
    // The shell the server keeps, once it said so. It survives this
    // connection.
    let keptId = shellId
    // Set when the shell is over, or goes on in another window: closing
    // the tab then has nothing to end.
    let isOutOfHands = false
    // A shell that is reconnected to first prints its latest output again.
    // Programs asked the terminal things in it, such as where the cursor
    // is, and the terminal answers again, as if typed. Until the server
    // says that the old output is through, nothing is sent to the shell.
    let isReplaying = shellId !== undefined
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
      onStateChange(next.kind === "detached" ? "detached" : "ended")
    }

    // The browser is not told why a WebSocket could not be opened. With
    // the server offline the shell may well be running, so the tab keeps
    // it and offers to reconnect.
    const endFailedReconnect = async () => {
      let isOnline = false

      try {
        const server = await queryClient.fetchQuery({
          ...serverQuery(serverId),
          staleTime: 0,
        })

        isOnline = server.status === "online"
      } catch {
        // Kaze cannot be reached either.
      }

      if (isGone) {
        return
      }

      end(
        isOnline
          ? {
              kind: "closed",
              reason:
                "This terminal could not be reconnected. Its shell may have ended.",
            }
          : {
              kind: "detached",
              reason:
                "This terminal could not be reconnected: the server cannot be reached. Its shell may still be running there.",
            }
      )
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
        id?: string
        kept?: boolean
        expires_at?: string
      }

      if (message.type === "opened") {
        keptId = message.kept ? message.id : undefined
        onOpened(keptId, message.expires_at)
      } else if (message.type === "replayed") {
        // Written after the old output, so this runs once the terminal
        // has worked through all of it.
        terminal.write("", () => {
          isReplaying = false
        })
      } else if (message.type === "ended") {
        isOutOfHands = true
        end({
          kind: "closed",
          reason:
            "The shell was ended elsewhere: closed in another window, by an administrator, or because your access changed.",
        })
      } else if (message.type === "taken_over") {
        isOutOfHands = true
        end({
          kind: "detached",
          reason:
            "This terminal was opened in another window and goes on there.",
        })
      } else if (message.type === "exit") {
        isOutOfHands = true
        end({ kind: "exited", code: message.code ?? 0 })
      } else if (message.type === "idle") {
        isOutOfHands = true
        end({
          kind: "closed",
          reason:
            "Closed because nothing happened in it for a long time. An open shell that nobody watches is a risk.",
        })
      } else if (message.type === "expired") {
        isOutOfHands = true
        end({
          kind: "closed",
          reason:
            "Closed because it was open for 24 hours, the longest a terminal may run. Start again for a new shell.",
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

      if (wasOpen && keptId !== undefined) {
        end({
          kind: "detached",
          reason:
            "The connection was lost. The shell goes on running on the server.",
        })

        return
      }

      if (!wasOpen && shellId !== undefined) {
        void endFailedReconnect()

        return
      }

      end({
        kind: "closed",
        reason: wasOpen ? "The connection was lost." : unopened,
      })
    }

    const typed = terminal.onData((data) => {
      if (isReplaying) {
        return
      }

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
      isGone = true
      window.clearInterval(countdown)
      observer.disconnect()
      typed.dispose()
      resized.dispose()
      socket.onclose = null
      terminal.dispose()
      xterm.current = null

      // Leaving the page only lets go of a kept shell. Closing the tab ends
      // it, also when the tab had lost its connection to it: the shell
      // would run on with no tab. One that another window took over is
      // left to that window.
      const mustEnd = isClosed() && !isOutOfHands

      if (!mustEnd || keptId !== undefined || hasEnded) {
        socket.onmessage = null
        socket.close()

        if (mustEnd && keptId !== undefined) {
          void endShell(serverId, keptId)
        }

        return
      }

      // Closed before the server said which shell it is: wait for that,
      // so a kept shell is not left running with no tab.
      socket.onmessage = (event: MessageEvent<ArrayBuffer | string>) => {
        if (typeof event.data !== "string") {
          return
        }

        const message = JSON.parse(event.data) as {
          type?: string
          id?: string
          kept?: boolean
        }

        if (message.type === "opened") {
          socket.onmessage = null
          socket.close()

          if (message.kept && message.id !== undefined) {
            void endShell(serverId, message.id)
          }
        }
      }
    }
  })

  const isOver =
    status.kind === "exited" ||
    status.kind === "closed" ||
    status.kind === "detached"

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
                <Spinner />
                {shellId === undefined ? "Opening a shell" : "Reconnecting"}
              </>
            ) : status.kind === "open" ? (
              <span>
                {target.connected}{" "}
                <Limits idleMinutes={idleMinutes} expiresAt={expiresAt} />
              </span>
            ) : status.kind === "exited" ? (
              `The shell ended with exit code ${status.code}.`
            ) : (
              status.reason
            )}
          </p>
        )}
        {status.kind === "detached" ? (
          <Button variant="outline" size="sm" onClick={onReconnect}>
            <RefreshCwIcon data-icon="inline-start" />
            Reconnect here
          </Button>
        ) : isOver ? (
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

/**
 * What the idle limit does not end: output counts as activity, so a program
 * that never stops printing holds its terminal open.
 */
function KeptOpen() {
  return (
    <>
      A program that keeps printing, such as{" "}
      <span className="font-mono">top</span>, keeps it open.
    </>
  )
}

/**
 * When the open shell ends on its own: after its idle limit, which a
 * program that keeps printing never reaches, and a day after it opened in
 * any case.
 */
function Limits({
  idleMinutes,
  expiresAt,
}: {
  idleMinutes: number | undefined
  expiresAt: string | undefined
}) {
  const end = dateTime(expiresAt)

  if (end === "") {
    return null
  }

  return (
    <>
      {idleMinutes === undefined
        ? "It ends when nothing is typed or printed for as long as its idle limit."
        : `It ends after ${minutesText(idleMinutes)} without typing or output.`}{" "}
      <KeptOpen /> After 24 hours it ends in any case: {end}.
    </>
  )
}

/** "1 minute", "90 minutes". */
function minutesText(count: number): string {
  return count === 1 ? "1 minute" : `${count} minutes`
}

/** "1 second", "30 seconds". */
function secondsText(count: number): string {
  return count === 1 ? "1 second" : `${count} seconds`
}
