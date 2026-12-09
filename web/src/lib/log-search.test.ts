import { describe, expect, it } from "vitest"

import { findMatches, matcherFor, splitAtMatches } from "./log-search"

describe("findMatches", () => {
  it("ignores upper and lower case", () => {
    expect(findMatches("Error: error ERROR", "error")).toEqual([0, 7, 13])
  })

  it("takes the needle as plain text", () => {
    expect(findMatches("a.b axb a*b", "a.b")).toEqual([0])
    expect(findMatches("a.b axb a*b", "a*b")).toEqual([8])
  })

  it("does not overlap matches", () => {
    expect(findMatches("aaaa", "aa")).toEqual([0, 2])
  })

  it("finds nothing for an empty needle", () => {
    expect(findMatches("anything", "")).toEqual([])
  })

  it("keeps offsets of the original text in other alphabets", () => {
    expect(findMatches("İstanbul istanbul", "istanbul")).toEqual([9])
  })
})

describe("splitAtMatches", () => {
  it("marks each match with its number", () => {
    expect(splitAtMatches("an error and an error", [3, 16], 5)).toEqual([
      { text: "an " },
      { text: "error", match: 0 },
      { text: " and an " },
      { text: "error", match: 1 },
    ])
  })

  it("returns the whole text without matches", () => {
    expect(splitAtMatches("quiet", [], 3)).toEqual([{ text: "quiet" }])
  })
})

describe("matcherFor", () => {
  it("finds the matches of every text it is given, from the start", () => {
    const find = matcherFor("err")

    expect(find("an error, an Error")).toEqual([3, 13])
    // The second text is searched from its own start, not from where the
    // first search ended.
    expect(find("err")).toEqual([0])
    expect(find("fine")).toEqual([])
  })

  it("finds nothing for an empty search", () => {
    expect(matcherFor("")("anything")).toEqual([])
  })
})
