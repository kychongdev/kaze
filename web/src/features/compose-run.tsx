import { useCallback, useEffect, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"

import { messageOf, type ComposeVersion } from "@/api/client"
import { Spinner } from "@/components/ui/spinner"
import { readEventStream, type StreamRequest } from "@/lib/event-stream"
import { cn } from "@/lib/utils"

type OutputLine = { id: number; text: string; isStderr: boolean }

export type RunState =
  | { status: "idle" }
  | { status: "running"; label: string }
  | { status: "done"; label: string; version?: ComposeVersion }
  | { status: "failed"; label: string; message: string }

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

  useEffect(() => () => abort.current?.abort(), [])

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

      let ended: RunState = {
        status: "failed",
        label,
        message:
          "The answer ended before the action did. Look at the project again in a moment.",
      }

      try {
        await readEventStream(
          path,
          controller.signal,
          ({ event, data }) => {
            const payload: unknown = JSON.parse(data)

            if (event === "output") {
              const piece = payload as { stream: string; text: string }
              const added = splitLines(piece.text).map((text) => ({
                id: nextId.current++,
                text,
                isStderr: piece.stream === "stderr",
              }))

              setLines((current) => [...current, ...added])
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
        ended = { status: "failed", label, message: messageOf(error) }
      }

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

/** Compose prints whole lines, but a piece may end in the middle of one. */
function splitLines(text: string): string[] {
  const lines = text.split("\n")
  if (lines.at(-1) === "") {
    lines.pop()
  }

  return lines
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
  const scroller = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const element = scroller.current
    if (element) {
      element.scrollTop = element.scrollHeight
    }
  }, [lines])

  if (state.status === "idle") {
    return null
  }

  // Refused before docker compose ran, such as a file Kaze does not accept:
  // an empty log would only suggest it ran.
  const isLogShown = lines.length > 0 || state.status !== "failed"

  return (
    <div className="flex flex-col gap-2">
      <p
        className="flex items-center gap-2 text-sm text-muted-foreground"
        role="status"
      >
        {state.status === "running" ? (
          <>
            <Spinner />
            {state.label}… It goes on if you leave this page.
          </>
        ) : state.status === "done" ? (
          `${state.label}: done.`
        ) : (
          <span className="text-destructive">
            {state.label} failed. {state.message}
          </span>
        )}
      </p>
      {isLogShown ? (
        <div className="dark">
          <div
            ref={scroller}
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
            {lines.map((line) => (
              <div
                key={line.id}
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
