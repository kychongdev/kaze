import { describe, expect, it } from "vitest"

import type { Access } from "@/api/client"

import { fingerprint, keyOf } from "./access"

const ROLE_A = "00000000-0000-7000-8000-0000000000a1"
const ROLE_B = "00000000-0000-7000-8000-0000000000b1"
const GROUP = "00000000-0000-7000-8000-00000000000c"

describe("keyOf", () => {
  it("tells the same thing for one group from the same thing for all groups", () => {
    expect(keyOf(ROLE_A, GROUP)).not.toBe(keyOf(ROLE_A, undefined))
    expect(keyOf(ROLE_A, GROUP)).toBe(keyOf(ROLE_A, GROUP))
    expect(keyOf(ROLE_A, GROUP)).not.toBe(keyOf(ROLE_B, GROUP))
  })
})

// The editor offers "Save" only when the fingerprint of what is on screen
// differs from the fingerprint of what is stored.
describe("fingerprint", () => {
  const stored: Access = {
    roles: [{ role_id: ROLE_A, group_id: GROUP }, { role_id: ROLE_B }],
    permissions: [
      { permission: "container.exec" },
      { permission: "container.logs", group_id: GROUP },
    ],
  }

  it("is the same whatever order the entries are in", () => {
    const reordered: Access = {
      roles: [...stored.roles].reverse(),
      permissions: [...stored.permissions].reverse(),
    }

    expect(fingerprint(reordered)).toBe(fingerprint(stored))
  })

  it("changes when an entry is added or removed", () => {
    expect(fingerprint({ ...stored, roles: stored.roles.slice(1) })).not.toBe(
      fingerprint(stored)
    )
    expect(
      fingerprint({
        ...stored,
        permissions: [...stored.permissions, { permission: "image.pull" }],
      })
    ).not.toBe(fingerprint(stored))
  })

  it("changes when the same role moves from one group to all groups", () => {
    const widened: Access = {
      ...stored,
      roles: [{ role_id: ROLE_A }, { role_id: ROLE_B }],
    }

    expect(fingerprint(widened)).not.toBe(fingerprint(stored))
  })

  it("does not mix up a role and a permission", () => {
    const asRole: Access = { roles: [{ role_id: "x" }], permissions: [] }
    const asPermission: Access = {
      roles: [],
      permissions: [{ permission: "x" }],
    }

    expect(fingerprint(asRole)).not.toBe(fingerprint(asPermission))
  })
})
