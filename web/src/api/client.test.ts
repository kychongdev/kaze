import { describe, expect, it } from "vitest"

import {
  ApiError,
  can,
  detailOf,
  isStatus,
  messageOf,
  unwrap,
  type Me,
} from "./client"

function me(access: Partial<Me["access"]>): Me {
  return {
    user: {
      id: "00000000-0000-7000-8000-000000000001",
      email: "someone@example.test",
      name: "Someone",
      is_superadmin: false,
      disabled: false,
      ready: true,
      created_at: "2026-12-08T00:00:00Z",
    },
    access: { superadmin: false, all_groups: [], groups: [], ...access },
    kaze_version: "1.0.0",
    has_setup_script: false,
  }
}

const GROUP_A = "00000000-0000-7000-8000-00000000000a"
const GROUP_B = "00000000-0000-7000-8000-00000000000b"

describe("can", () => {
  it("lets a superadmin do everything", () => {
    expect(can(me({ superadmin: true }), "container.exec", GROUP_A)).toBe(true)
    expect(can(me({ superadmin: true }), "anything.at_all")).toBe(true)
  })

  it("applies a permission held for every group to each group", () => {
    const user = me({ all_groups: ["container.view"] })

    expect(can(user, "container.view", GROUP_A)).toBe(true)
    expect(can(user, "container.view")).toBe(true)
    expect(can(user, "container.exec", GROUP_A)).toBe(false)
  })

  it("keeps a permission for one group inside that group", () => {
    const user = me({
      groups: [{ group_id: GROUP_A, permissions: ["container.exec"] }],
    })

    expect(can(user, "container.exec", GROUP_A)).toBe(true)
    expect(can(user, "container.exec", GROUP_B)).toBe(false)
    // Without a group the question is "anywhere?".
    expect(can(user, "container.exec")).toBe(true)
  })

  it("refuses someone with no access at all", () => {
    expect(can(me({}), "server.view")).toBe(false)
    expect(can(me({}), "server.view", GROUP_A)).toBe(false)
  })
})

describe("unwrap", () => {
  const answer = (status: number) => new Response(null, { status })

  it("returns the data of a success", async () => {
    await expect(
      unwrap(Promise.resolve({ data: { ok: 1 }, response: answer(200) }))
    ).resolves.toEqual({
      ok: 1,
    })
  })

  it("throws the API's own sentence for a refusal", async () => {
    const request = Promise.resolve({
      error: { status: 409, detail: "Another server already has this name." },
      response: answer(409),
    })

    await expect(unwrap(request)).rejects.toMatchObject({
      status: 409,
      message: "Another server already has this name.",
    })
  })

  it("still says something when the answer has no detail", async () => {
    const request = Promise.resolve({
      error: "<html>bad gateway</html>",
      response: answer(502),
    })

    await expect(unwrap(request)).rejects.toMatchObject({
      status: 502,
      message: "The server answered 502.",
    })
  })

  it("explains a request that never arrived", async () => {
    await expect(
      unwrap(Promise.reject(new TypeError("Failed to fetch")))
    ).rejects.toMatchObject({
      status: 0,
      message: "Kaze could not be reached. Check your connection.",
    })
  })
})

describe("error helpers", () => {
  it("reads the detail of a problem document", () => {
    expect(detailOf({ detail: "No such server." })).toBe("No such server.")
    expect(detailOf({ detail: 42 })).toBe("")
    expect(detailOf(null)).toBe("")
    expect(detailOf("text")).toBe("")
  })

  it("never shows a raw technical error to a person", () => {
    expect(messageOf(new ApiError(404, "No such server."))).toBe(
      "No such server."
    )
    expect(messageOf(new TypeError("x is not a function"))).toBe(
      "Something went wrong. Try again."
    )
    expect(messageOf("boom")).toBe("Something went wrong. Try again.")
  })

  it("matches a status", () => {
    expect(isStatus(new ApiError(401, ""), 401)).toBe(true)
    expect(isStatus(new ApiError(403, ""), 401)).toBe(false)
    expect(isStatus(new Error("401"), 401)).toBe(false)
  })
})
