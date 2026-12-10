import { describe, expect, it } from "vitest"

import {
  logViewOf,
  splitStamp,
  stampText,
  withoutShown,
  type LogLine,
} from "@/lib/log-view"

describe("logViewOf", () => {
  it("keeps a usable view", () => {
    expect(
      logViewOf({
        lines: "1000",
        since: "2026-12-08T14:00:00.000Z",
        until: "2026-12-08T14:10:00.000Z",
        stamps: "false",
      })
    ).toEqual({
      lines: 1000,
      since: "2026-12-08T14:00:00.000Z",
      until: "2026-12-08T14:10:00.000Z",
      stamps: false,
    })
  })

  it("drops what is not usable", () => {
    expect(logViewOf({ lines: 7, stamps: "yes" })).toEqual({})
  })

  it("drops a range that is half there or backwards", () => {
    expect(logViewOf({ since: "2026-12-08T14:00:00Z" }).since).toBeUndefined()
    expect(
      logViewOf({
        since: "2026-12-08T14:10:00Z",
        until: "2026-12-08T14:00:00Z",
      }).since
    ).toBeUndefined()
  })
})

describe("splitStamp", () => {
  it("splits Docker's timestamp from the text", () => {
    expect(splitStamp("2026-12-08T14:00:00.123456789Z hello world")).toEqual({
      at: "2026-12-08T14:00:00.123456789Z",
      text: "hello world",
    })
  })

  it("keeps an empty line empty", () => {
    expect(splitStamp("2026-12-08T14:00:00.1Z")).toEqual({
      at: "2026-12-08T14:00:00.1Z",
      text: "",
    })
  })

  it("leaves a line without a timestamp as it is", () => {
    expect(splitStamp("hello world")).toEqual({ at: "", text: "hello world" })
  })
})

describe("withoutShown", () => {
  const line = (id: number, at: string, text: string): LogLine => ({
    id,
    stream: "stdout",
    at,
    text,
  })

  it("drops the lines at the edge that are on screen already", () => {
    const shown = [line(1, "t2", "b"), line(2, "t3", "c")]
    const page = [line(10, "t1", "a"), line(11, "t2", "b")]

    expect(withoutShown(page, shown, "t2")).toEqual([line(10, "t1", "a")])
  })

  it("keeps a line that was written twice at the same moment once more", () => {
    const shown = [line(1, "t2", "x")]
    const page = [line(10, "t2", "x"), line(11, "t2", "x")]

    expect(withoutShown(page, shown, "t2")).toEqual([line(11, "t2", "x")])
  })
})

describe("stampText", () => {
  it("shows a timestamp in local time", () => {
    const at = new Date(2026, 11, 8, 14, 5, 30, 123).toISOString()

    expect(stampText(at)).toBe("2026-12-08 14:05:30.123")
  })

  it("is empty without a timestamp", () => {
    expect(stampText("")).toBe("")
  })
})
