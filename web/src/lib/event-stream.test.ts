import { afterEach, describe, expect, it, vi } from "vitest"

import { ApiError } from "@/api/client"

import { readEventStream, type StreamEvent } from "./event-stream"

/** A response whose body arrives in the given pieces. */
function streamOf(chunks: string[], status = 200): Response {
  const encoder = new TextEncoder()
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) {
        controller.enqueue(encoder.encode(chunk))
      }

      controller.close()
    },
  })

  return new Response(body, {
    status,
    headers: { "Content-Type": "text/event-stream" },
  })
}

async function collect(
  response: Response,
  signal = new AbortController().signal
) {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response))

  const events: StreamEvent[] = []

  await readEventStream("/servers/x/docker/events", signal, (event) =>
    events.push(event)
  )

  return events
}

afterEach(() => {
  vi.unstubAllGlobals()
})

describe("readEventStream", () => {
  it("reads named messages", async () => {
    const events = await collect(
      streamOf([
        'event: log\ndata: {"stream":"stdout","text":"hello"}\n\nevent: end\ndata: {}\n\n',
      ])
    )

    expect(events).toEqual([
      { event: "log", data: '{"stream":"stdout","text":"hello"}' },
      { event: "end", data: "{}" },
    ])
  })

  // The network cuts a stream wherever it likes, also inside a message.
  it("puts a message back together that arrived in pieces", async () => {
    const events = await collect(
      streamOf([
        "event: lo",
        'g\ndata: {"text":',
        '"split"}\n',
        "\nevent: log\ndata: 2\n\n",
      ])
    )

    expect(events).toEqual([
      { event: "log", data: '{"text":"split"}' },
      { event: "log", data: "2" },
    ])
  })

  it("skips the pings that keep a quiet stream open", async () => {
    const events = await collect(
      streamOf([": ping\n\n", "event: stats\ndata: 1\n\n", ": ping\n\n"])
    )

    expect(events).toEqual([{ event: "stats", data: "1" }])
  })

  it("leaves out a message that was cut off by the end of the stream", async () => {
    const events = await collect(
      streamOf(["event: log\ndata: 1\n\nevent: log\ndata: 2"])
    )

    expect(events).toEqual([{ event: "log", data: "1" }])
  })

  it("asks the API with the dashboard's own address", async () => {
    await collect(streamOf([]))

    expect(fetch).toHaveBeenCalledWith(
      "/api/v1/servers/x/docker/events",
      expect.objectContaining({ headers: { Accept: "text/event-stream" } })
    )
  })

  // A stream that cannot start is an ordinary error answer, and its
  // sentence is what the user should see.
  it("throws the API's sentence when the stream cannot start", async () => {
    const refusal = new Response(
      JSON.stringify({ status: 503, detail: "The server is offline." }),
      {
        status: 503,
        headers: { "Content-Type": "application/problem+json" },
      }
    )

    await expect(collect(refusal)).rejects.toMatchObject({
      status: 503,
      message: "The server is offline.",
    })
  })

  it("explains a request that never arrived", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockRejectedValue(new TypeError("Failed to fetch"))
    )

    await expect(
      readEventStream("/x", new AbortController().signal, () => undefined)
    ).rejects.toBeInstanceOf(ApiError)
  })

  it("ends quietly when the reader went away", async () => {
    const abort = new AbortController()

    abort.abort()
    vi.stubGlobal(
      "fetch",
      vi.fn().mockRejectedValue(new DOMException("aborted", "AbortError"))
    )

    await expect(
      readEventStream("/x", abort.signal, () => undefined)
    ).resolves.toBeUndefined()
  })

  it("sends a method and a JSON body when asked", async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValue(streamOf(["event: done\ndata: {}\n\n"]))
    vi.stubGlobal("fetch", fetchMock)

    const events: StreamEvent[] = []

    await readEventStream(
      "/servers/x/compose/shop",
      new AbortController().signal,
      (event) => events.push(event),
      { method: "PUT", body: { compose: "services: {}" } }
    )

    expect(events).toEqual([{ event: "done", data: "{}" }])

    const [, init] = fetchMock.mock.calls[0] as [string, RequestInit]
    expect(init.method).toBe("PUT")
    expect(init.body).toBe('{"compose":"services: {}"}')
    expect(init.headers).toMatchObject({ "Content-Type": "application/json" })
  })
})
