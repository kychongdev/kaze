import { describe, expect, it } from "vitest"

import { safePath } from "./safe-path"

describe("safePath", () => {
  it("keeps a path inside the dashboard", () => {
    expect(safePath("/servers/abc/containers/web?tab=terminal")).toBe(
      "/servers/abc/containers/web?tab=terminal"
    )
  })

  it("falls back to the servers when there is nothing to go back to", () => {
    expect(safePath(undefined)).toBe("/servers")
    expect(safePath("")).toBe("/servers")
  })

  // A link like /login?redirect=https://evil.example must not work as a
  // way to send someone to another site after they sign in.
  it.each([
    "https://evil.example",
    "//evil.example",
    "/\\evil.example",
    "javascript:alert(1)",
    "evil.example/servers",
  ])("refuses %s", (target) => {
    expect(safePath(target)).toBe("/servers")
  })

  it("does not send a signed-in user back to the sign-in page", () => {
    expect(safePath("/login?redirect=%2Fservers")).toBe("/servers")
  })
})
