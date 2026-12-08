import { useCallback, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"

import { ApiError, messageOf, type ComposeVersion } from "@/api/client"
import { Spinner } from "@/components/ui/spinner"
import { readEventStream, type StreamRequest } from "@/lib/event-stream"
import { useMountEffect } from "@/lib/use-mount-effect"
import { cn } from "@/lib/utils"

type OutputLine = { id: number; text: string; isStderr: boolean }

export type RunState =
  | { status: "idle" }
  | { status: "running"; label: string }
  | { status: "done"; label: string; version?: ComposeVersion }
  | { status: "failed"; label: string; message: string }
  // The answer broke off. The action goes on at the server, so this is not
  // a failure, and nobody here knows how it ended.
  | { status: "lost"; label: string }

/** This close to the bottom of the log counts as being at its end. */
const AT_END_PX = 24

/** The log keeps this many lines; a large pull prints far more. */
const MAX_LINES = 5000

/**
 * Runs one Compose action that answers with a stream (deploy, rollback,
 * pull, restart, down, delete) and keeps what it printed.
 *
 * Leaving the page stops the reading, not the action: Kaze lets a deploy
 * run to its end on the server.
 *
 * onDone runs after a successful action and before the server's data is
 * fetched again, for a page that has to leave first.
 */
export function useComposeRun(serverId: string) {
  const queryClient = useQueryClient()
  const [lines, setLines] = useState<OutputLine[]>([])
  const [state, setState] = useState<RunState>({ status: "idle" })
  const abort = useRef<AbortController | null>(null)
  const nextId = useRef(0)

  // Leaving the page stops the reading. The action itself goes on.
  useMountEffect(() => () => abort.current?.abort())

  const run = useCallback(
    async (
      label: string,
      path: string,
      request: StreamRequest,
      onDone?: () => Promise<unknown>
    ): Promise<RunState> => {
      abort.current?.abort()
      const controller = new AbortController()
      abort.current = controller

      setLines([])
      setState({ status: "running", label })

      // Until a "done" or an "error" arrives, an answer that ends is one
      // that broke off.
      let ended: RunState = { status: "lost", label }

      // A piece of output can end in the middle of a line. The rest of
      // that line waits here, per stream, for the piece that finishes it.
      const unfinished = { stdout: "", stderr: "" }

      const addLines = (texts: string[], isStderr: boolean) => {
        if (texts.length === 0) {
          return
        }

        const added = texts.map((text) => ({
          id: nextId.current++,
          text,
          isStderr,
        }))

        setLines((current) => [...current, ...added].slice(-MAX_LINES))
      }

      try {
        await readEventStream(
          path,
          controller.signal,
          ({ event, data }) => {
            let payload: unknown

            try {
              payload = JSON.parse(data)
            } catch {
              // One message that cannot be read is skipped, not the run.
              return
            }

            if (event === "output") {
              const piece = payload as { stream: string; text: string }
              const stream = piece.stream === "stderr" ? "stderr" : "stdout"
              const { whole, rest } = takeLines(unfinished[stream] + piece.text)

              unfinished[stream] = rest
              addLines(whole, stream === "stderr")
            } else if (event === "done") {
              const version =
                typeof payload === "object" &&
                payload !== null &&
                "version" in payload
                  ? (payload as ComposeVersion)
                  : undefined

              ended = { status: "done", label, version }
            } else if (event === "error") {
              const detail = (payload as { detail?: string }).detail

              ended = {
                status: "failed",
                label,
                message: detail ?? "The action failed.",
              }
            }
          },
          request
        )
      } catch (error) {
        // An answer from Kaze that says no is a failure with a reason. A
        // connection that broke says nothing about the action.
        ended =
          error instanceof ApiError
            ? { status: "failed", label, message: messageOf(error) }
            : { status: "lost", label }
      }

      // What was printed last may not have ended with a line break.
      addLines(unfinished.stdout === "" ? [] : [unfinished.stdout], false)
      addLines(unfinished.stderr === "" ? [] : [unfinished.stderr], true)

      if (controller.signal.aborted) {
        return ended
      }

      setState(ended)
      // The callback above sets ended, which TypeScript does not follow.
      if ((ended as RunState).status === "done" && onDone) {
        await onDone()
      }
      await queryClient.invalidateQueries({
        queryKey: ["servers", serverId],
      })

      return ended
    },
    [queryClient, serverId]
  )

  return { run, lines, state, isRunning: state.status === "running" }
}

/**
 * Splits printed text into its finished lines and what is left of an
 * unfinished one at the end. A carriage return ends a line too: progress
 * that would overwrite itself in a terminal becomes lines here.
 */
export function takeLines(text: string): { whole: string[]; rest: string } {
  const parts = text.split(/\r\n|\n|\r/)
  const rest = parts.pop() ?? ""

  return { whole: parts, rest }
}

/**
 * What a Compose action printed, as it prints it. Dark in both themes, like
 * a log, because program output assumes a dark background.
 */
export function ComposeOutput({
  lines,
  state,
}: {
  lines: OutputLine[]
  state: RunState
}) {
  // Whether the log is at its end. New lines keep it there; someone who
  // scrolled up to read is left where they are.
  const isAtEnd = useRef(true)

  // A run starts from a button that may be screens away, and that button
  // is disabled while it runs. The status line of a new run is a new
  // element (see its key), so this runs once per run: it brings the line
  // into view and gives it the focus the button gave up.
  const takeFocus = (node: HTMLParagraphElement | null) => {
    if (node && state.status === "running") {
      isAtEnd.current = true
      node.scrollIntoView({ block: "nearest" })
      node.focus({ preventScroll: true })
    }
  }

  // The newest line is a new element each time one is printed, so this
  // runs for every new line.
  const keepAtEnd = (node: HTMLDivElement | null) => {
    const log = node?.parentElement
    if (log && isAtEnd.current) {
      log.scrollTop = log.scrollHeight
    }
  }

  if (state.status === "idle") {
    return null
  }

  // Refused before docker compose ran, such as a file Kaze does not accept:
  // an empty log would only suggest it ran.
  const isLogShown = lines.length > 0 || state.status !== "failed"

  return (
    <div className="flex flex-col gap-2">
      <p
        key={state.status === "running" ? "running" : "ended"}
        ref={takeFocus}
        tabIndex={-1}
        className="flex scroll-mt-16 items-center gap-2 text-sm text-muted-foreground"
        role="status"
      >
        {state.status === "running" ? (
          <>
            <Spinner />
            {state.label}… It goes on if you leave this page.
          </>
        ) : state.status === "done" ? (
          `${state.label}: done.`
        ) : state.status === "lost" ? (
          `The connection to Kaze broke off. ${state.label} goes on at the server; the project's page shows how it ended.`
        ) : (
          <span className="text-destructive">
            {state.label} failed. {state.message}
          </span>
        )}
      </p>
      {isLogShown ? (
        <div className="dark">
          <div
            onScroll={(event) => {
              const element = event.currentTarget

              isAtEnd.current =
                element.scrollHeight -
                  element.scrollTop -
                  element.clientHeight <
                AT_END_PX
            }}
            tabIndex={0}
            role="log"
            aria-label="Output of docker compose"
            className="max-h-[50svh] min-h-32 overflow-auto bg-background p-3 font-mono text-xs/5 text-foreground [color-scheme:dark]"
          >
            {lines.length === 0 ? (
              <p className="text-muted-foreground">
                {state.status === "running"
                  ? "Waiting for docker compose to print something."
                  : "docker compose printed nothing."}
              </p>
            ) : null}
            {lines.map((line, index) => (
              <div
                key={line.id}
                ref={index === lines.length - 1 ? keepAtEnd : undefined}
                className={cn(
                  "break-all whitespace-pre-wrap",
                  // Compose prints its progress on stderr, so stderr is not
                  // marked as an error here.
                  line.isStderr && "text-muted-foreground"
                )}
              >
                {line.text || " "}
              </div>
            ))}
          </div>
        </div>
      ) : null}
    </div>
  )
}
