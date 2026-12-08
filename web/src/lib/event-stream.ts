import { API_BASE, ApiError, detailOf } from "@/api/client"

export type StreamEvent = { event: string; data: string }

/** How to ask for a stream that is not a plain GET, such as a deploy. */
export type StreamRequest = {
  method?: "GET" | "POST" | "PUT" | "DELETE"
  /** Sent as JSON. */
  body?: unknown
}

/**
 * Reads a server-sent event stream of the API until it ends or `signal`
 * aborts it, and hands every message to `onEvent`.
 *
 * It uses fetch instead of EventSource for two reasons: a stream that could
 * not start is a normal error answer whose message is worth showing, and an
 * EventSource reconnects by itself, which would replay a log from the top.
 */
export async function readEventStream(
  path: string,
  signal: AbortSignal,
  onEvent: (event: StreamEvent) => void,
  request: StreamRequest = {}
): Promise<void> {
  let response: Response

  const hasBody = request.body !== undefined

  try {
    response = await fetch(API_BASE + path, {
      signal,
      method: request.method ?? "GET",
      headers: hasBody
        ? { Accept: "text/event-stream", "Content-Type": "application/json" }
        : { Accept: "text/event-stream" },
      body: hasBody ? JSON.stringify(request.body) : undefined,
    })
  } catch {
    if (signal.aborted) {
      return
    }

    throw new ApiError(0, "Kaze could not be reached. Check your connection.")
  }

  if (!response.ok || response.body === null) {
    const problem: unknown = await response.json().catch(() => null)
    throw new ApiError(response.status, detailOf(problem))
  }

  const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
  let buffer = ""

  try {
    for (;;) {
      const { value, done } = await reader.read()
      if (done) {
        return
      }

      buffer += value

      // Messages are separated by a blank line.
      let end = buffer.indexOf("\n\n")
      while (end !== -1) {
        const message = parseMessage(buffer.slice(0, end))
        buffer = buffer.slice(end + 2)

        if (message !== null) {
          onEvent(message)
        }

        end = buffer.indexOf("\n\n")
      }
    }
  } catch {
    if (signal.aborted) {
      return
    }

    throw new ApiError(0, "The connection to Kaze was lost.")
  }
}

/** Parses one message. Comment lines, which the API sends as pings, give null. */
function parseMessage(raw: string): StreamEvent | null {
  let event = "message"
  const data: string[] = []

  for (const line of raw.split("\n")) {
    if (line.startsWith("event:")) {
      event = line.slice(6).trim()
    } else if (line.startsWith("data:")) {
      data.push(line.slice(5).trimStart())
    }
  }

  if (data.length === 0) {
    return null
  }

  return { event, data: data.join("\n") }
}
