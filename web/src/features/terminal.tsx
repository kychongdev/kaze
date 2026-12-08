import { useRef, useState } from "react"
import { FitAddon } from "@xterm/addon-fit"
import { Terminal as Xterm } from "@xterm/xterm"
import { RiRefreshLine } from "@remixicon/react"

import "@xterm/xterm/css/xterm.css"

import { API_BASE } from "@/api/client"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { useMountEffect } from "@/lib/use-mount-effect"

type Status =
  | { kind: "connecting" }
  | { kind: "open" }
  | { kind: "exited"; code: number }
  | { kind: "closed"; reason: string }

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
 * A shell inside a container. Keystrokes and output travel over one
 * WebSocket as raw bytes; the terminal's size is sent whenever it changes.
 */
export function ContainerTerminal({
  serverId,
  containerId,
}: {
  serverId: string
  containerId: string
}) {
  return (
    <Reopenable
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

/** A shell on the server itself, started by its agent. */
export function HostTerminal({ serverId }: { serverId: string }) {
  return (
    <Reopenable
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

function Reopenable({ target }: { target: Target }) {
  const [attempt, setAttempt] = useState(0)

  // Another shell or a new attempt starts from a clean terminal: the key
  // mounts a fresh session instead of an effect starting one over.
  return (
    <TerminalSession
      key={`${target.path}/${attempt}`}
      target={target}
      onReconnect={() => setAttempt((count) => count + 1)}
    />
  )
}

function TerminalSession({
  target,
  onReconnect,
}: {
  target: Target
  onReconnect: () => void
}) {
  const { path, unopened } = target
  const host = useRef<HTMLDivElement>(null)
  const [status, setStatus] = useState<Status>({ kind: "connecting" })

  useMountEffect(() => {
    const element = host.current
    if (!element) {
      return undefined
    }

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

    terminal.loadAddon(fit)
    terminal.open(element)
    fit.fit()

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

    socket.onopen = () => {
      wasOpen = true
      setStatus({ kind: "open" })
      terminal.focus()
    }

    socket.onmessage = (event: MessageEvent<ArrayBuffer | string>) => {
      if (typeof event.data !== "string") {
        terminal.write(new Uint8Array(event.data))

        return
      }

      // Text messages are about the session itself, not output.
      const message = JSON.parse(event.data) as { type?: string; code?: number }
      if (message.type === "exit") {
        hasEnded = true
        setStatus({ kind: "exited", code: message.code ?? 0 })
      } else if (message.type === "idle") {
        hasEnded = true
        setStatus({
          kind: "closed",
          reason:
            "Closed because nothing was typed for a long time. An open shell that nobody watches is a risk.",
        })
      }
    }

    socket.onclose = () => {
      if (hasEnded) {
        return
      }

      setStatus({
        kind: "closed",
        reason: wasOpen ? "The connection was lost." : unopened,
      })
    }

    const typed = terminal.onData((data) => {
      if (socket.readyState === WebSocket.OPEN) {
        socket.send(encoder.encode(data))
      }
    })

    const resized = terminal.onResize(({ cols, rows }) => {
      if (socket.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify({ type: "resize", cols, rows }))
      }
    })

    const observer = new ResizeObserver(() => fit.fit())
    observer.observe(element)

    return () => {
      observer.disconnect()
      typed.dispose()
      resized.dispose()
      socket.onclose = null
      socket.close()
      terminal.dispose()
    }
  })

  const isOver = status.kind === "exited" || status.kind === "closed"

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2">
        <p
          className="flex items-center gap-2 text-sm text-muted-foreground"
          role="status"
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
        {isOver ? (
          <Button variant="outline" size="sm" onClick={onReconnect}>
            <RiRefreshLine data-icon="inline-start" />
            Open a new shell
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
