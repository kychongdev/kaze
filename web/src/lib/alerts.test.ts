import { describe, expect, it } from "vitest"

import type { AlertRule } from "@/api/client"
import { measuredText, watchStateOf, watchText } from "@/lib/alerts"

function rule(overrides: Partial<AlertRule>): AlertRule {
  return {
    id: crypto.randomUUID(),
    name: "Crashed",
    kind: "container_down",
    duration_seconds: 60,
    is_enabled: true,
    channel_ids: [],
    can_manage: true,
    created_at: "2026-12-11T10:00:00Z",
    updated_at: "2026-12-11T10:00:00Z",
    ...overrides,
  }
}

const web = { serverId: "s1", groupId: "g1", name: "web", project: "shop" }

describe("watchStateOf", () => {
  it("counts the container rules that reach the container", () => {
    const rules = [
      rule({ name: "Everywhere" }),
      rule({ name: "Group", group_id: "g1" }),
      rule({ name: "Other group", group_id: "g2" }),
      rule({ name: "Server", server_id: "s1" }),
      rule({ name: "Other server", server_id: "s2" }),
      rule({ name: "Web", server_id: "s1", container_name: "web" }),
      rule({ name: "Db", server_id: "s1", container_name: "db" }),
      rule({ name: "Shop", server_id: "s1", project: "shop" }),
      rule({ name: "Off", is_enabled: false }),
      rule({ name: "CPU", kind: "cpu", threshold_pct: 90 }),
    ]

    const state = watchStateOf(web, rules, [])

    expect(state.isWatched).toBe(true)
    expect(state.rules.map((item) => item.name)).toEqual([
      "Everywhere",
      "Group",
      "Server",
      "Web",
      "Shop",
    ])
    expect(watchText(state, "container")).toBe("Watched by 5 rules.")
  })

  it("leaves alone what was switched off", () => {
    const rules = [rule({ name: "Everywhere" })]
    const at = "2026-12-11T10:00:00Z"

    const off = watchStateOf(web, rules, [
      { container_name: "web", created_at: at },
    ])
    expect(off).toEqual({ isWatched: false, isOffByProject: false, rules: [] })
    expect(watchText(off, "container")).toBe(
      "Container rules leave this container alone."
    )

    const byProject = watchStateOf(web, rules, [
      { project: "shop", created_at: at },
    ])
    expect(byProject.isOffByProject).toBe(true)
    expect(byProject.isWatched).toBe(false)

    const project = { serverId: "s1", groupId: "g1", project: "shop" }
    expect(
      watchStateOf(project, rules, [{ container_name: "web", created_at: at }])
        .isWatched
    ).toBe(true)
    expect(
      watchStateOf(project, rules, [{ project: "shop", created_at: at }])
        .isWatched
    ).toBe(false)
  })

  it("says when no rule covers it", () => {
    const state = watchStateOf(
      web,
      [rule({ name: "Web", server_id: "s1", container_name: "api" })],
      []
    )

    expect(watchText(state, "container")).toBe(
      "No rule covers this container yet."
    )
    expect(
      watchText(watchStateOf(web, [rule({ name: "Only" })], []), "container")
    ).toBe("Watched by Only.")
  })
})

describe("measuredText", () => {
  it("counts, and says what it could not count", () => {
    expect(measuredText(1, 0)).toBe(
      "Kaze reads 1 running container every 30 seconds for this rule."
    )
    expect(measuredText(12, 2)).toBe(
      "Kaze reads 12 running containers every 30 seconds for this rule. 2 servers are not counted: Kaze has not seen their containers yet."
    )
    expect(measuredText(3, 0, false)).toBe(
      "It covers 3 running containers now."
    )
  })

  it("counts usage rules in the watch state", () => {
    const state = watchStateOf(
      web,
      [rule({ kind: "container_memory", threshold_pct: 90 })],
      []
    )

    expect(state.rules).toHaveLength(1)
  })
})
