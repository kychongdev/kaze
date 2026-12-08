import { describe, expect, it } from "vitest"

import type { User } from "@/api/client"

import { userState } from "./user-state"

const base: User = {
  id: "00000000-0000-7000-8000-000000000001",
  email: "someone@example.test",
  name: "Someone",
  is_superadmin: false,
  disabled: false,
  ready: true,
  created_at: "2026-12-08T00:00:00Z",
}

describe("userState", () => {
  it("names the three states an account can be in", () => {
    expect(userState(base)).toBe("Active")
    expect(userState({ ...base, ready: false })).toBe("Waiting for setup")
    expect(userState({ ...base, disabled: true })).toBe("Disabled")
  })

  // Disabled wins: such an account cannot sign in, set up or not.
  it("says disabled even when setup was never finished", () => {
    expect(userState({ ...base, ready: false, disabled: true })).toBe(
      "Disabled"
    )
  })
})
