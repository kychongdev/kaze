import { describe, expect, it } from "vitest"

import { takeLines } from "@/features/compose-run"

describe("takeLines", () => {
  it("gives the finished lines and keeps the unfinished one", () => {
    expect(takeLines("one\ntwo\nthr")).toEqual({
      whole: ["one", "two"],
      rest: "thr",
    })
  })

  it("joins a line that came in two pieces", () => {
    const first = takeLines("Pulling ng")

    expect(first).toEqual({ whole: [], rest: "Pulling ng" })
    expect(takeLines(first.rest + "inx\n")).toEqual({
      whole: ["Pulling nginx"],
      rest: "",
    })
  })

  it("keeps empty lines", () => {
    expect(takeLines("a\n\nb\n")).toEqual({ whole: ["a", "", "b"], rest: "" })
  })

  it("takes Windows line ends and carriage returns as line ends", () => {
    expect(takeLines("a\r\nb\rc")).toEqual({ whole: ["a", "b"], rest: "c" })
  })

  it("has nothing for nothing", () => {
    expect(takeLines("")).toEqual({ whole: [], rest: "" })
  })
})
