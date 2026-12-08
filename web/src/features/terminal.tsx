import { useEffect, useRef, useState } from "react"
import { FitAddon } from "@xterm/addon-fit"
import { Terminal as Xterm } from "@xterm/xterm"
import { RiRefreshLine } from "@remixicon/react"

import "@xterm/xterm/css/xterm.css"

import { API_BASE } from "@/api/client"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"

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
  const [attempt, setAttempt] = useState(0)

  // A new attempt starts from a clean terminal, which a key does without an effect.
  return (
    <TerminalSession
      key={attempt}
      serverId={serverId}
      containerId={containerId}
      onReconnect={() => setAttempt((count) => count + 1)}
    />
  )
}

function TerminalSession({
  serverId,
  containerId,
  onReconnect,
}: {
  serverId: string
  containerId: string
  onReconnect: () => void
}) {
  const host = useRef<HTMLDivElement>(null)
  const [status, setStatus] = useState<Status>({ kind: "connecting" })

  useEffect(() => {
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
      `${scheme}://${window.location.host}${API_BASE}` +
        `/servers/${encodeURIComponent(serverId)}/docker/containers/` +
        `${encodeURIComponent(containerId)}/exec?cols=${terminal.cols}&rows=${terminal.rows}`
    )

    socket.binaryType = "arraybuffer"

    const encoder = new TextEncoder()
    let hasExited = false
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
        hasExited = true
        setStatus({ kind: "exited", code: message.code ?? 0 })
      }
    }

    socket.onclose = () => {
      if (hasExited) {
        return
      }

      setStatus({
        kind: "closed",
        reason: wasOpen
          ? "The connection was lost."
          : "The terminal could not be opened. The container may have stopped, or you may not be allowed to open one here.",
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
  }, [serverId, containerId])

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
            "Connected to /bin/sh. Type exit to close the shell."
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
        <div ref={host} className="size-full" aria-label="Container terminal" />
      </div>
    </div>
  )
}
