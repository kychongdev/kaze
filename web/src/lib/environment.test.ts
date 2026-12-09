import { describe, expect, it } from "vitest"

import { lineCount, splitEnvEntry } from "./environment"

describe("splitEnvEntry", () => {
  it("splits at the first =", () => {
    expect(splitEnvEntry("URL=postgres://a:b@c/d?x=1")).toEqual({
      name: "URL",
      value: "postgres://a:b@c/d?x=1",
    })
  })

  it("keeps an empty value", () => {
    expect(splitEnvEntry("EMPTY=")).toEqual({ name: "EMPTY", value: "" })
  })

  it("takes an entry without = as a name alone", () => {
    expect(splitEnvEntry("HOME")).toEqual({ name: "HOME", value: undefined })
  })
})

describe("lineCount", () => {
  it.each([
    ["", 0],
    ["A=1", 1],
    ["A=1\n", 1],
    ["A=1\nB=2", 2],
    ["A=1\n\nB=2\n", 3],
  ])("counts %j as %i", (text, count) => {
    expect(lineCount(text)).toBe(count)
  })
})
