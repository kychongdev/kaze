import { describe, expect, it } from "vitest"

import type { Container } from "@/api/client"

import {
  NO_PULL,
  imageNames,
  imageRows,
  isUnused,
  nextPull,
  pullText,
  totalSize,
  unusedRows,
  type Image,
} from "./images"

function image(id: string, overrides: Partial<Image> = {}): Image {
  return {
    id,
    tags: [],
    digests: [],
    size: 100,
    created_at: "2026-12-01T00:00:00Z",
    containers: -1,
    labels: {},
    ...overrides,
  }
}

function container(name: string, imageId: string): Container {
  return { name, image_id: imageId } as Container
}

describe("imageRows", () => {
  const images = [
    image("sha256:old", { created_at: "2026-01-01T00:00:00Z" }),
    image("sha256:new", { created_at: "2026-12-01T00:00:00Z" }),
  ]

  it("joins the containers and puts the newest first", () => {
    const rows = imageRows(images, [
      container("web", "sha256:new"),
      container("api", "sha256:new"),
    ])

    expect(rows.map((row) => [row.image.id, row.usedBy])).toEqual([
      ["sha256:new", ["api", "web"]],
      ["sha256:old", []],
    ])
    expect(unusedRows(rows).map((row) => row.image.id)).toEqual(["sha256:old"])
  })

  it("falls back to Docker's count without the containers", () => {
    const rows = imageRows(
      [
        image("a", { containers: 0 }),
        image("b", { containers: 2 }),
        image("c"),
      ],
      undefined
    )

    expect(rows.map(isUnused)).toEqual([true, false, false])
  })

  it("adds up the sizes", () => {
    expect(totalSize(imageRows(images, []))).toBe(200)
  })
})

describe("imageNames", () => {
  it("prefers the tags", () => {
    expect(
      imageNames(image("a", { tags: ["nginx:1.27", "nginx:latest"] }))
    ).toEqual(["nginx:1.27", "nginx:latest"])
  })

  it("names an untagged image by its digest's repository", () => {
    expect(
      imageNames(
        image("a", {
          tags: ["<none>:<none>"],
          digests: ["nginx@sha256:1", "nginx@sha256:2"],
        })
      )
    ).toEqual(["nginx"])
  })

  it("has no name without either", () => {
    expect(imageNames(image("a", { digests: ["<none>@<none>"] }))).toEqual([])
  })
})

describe("the pull", () => {
  const progress = (layer: string, status: string) => ({
    layer,
    status,
    current: 0,
    total: 0,
  })

  it("counts the layers that are done", () => {
    let state = nextPull(
      NO_PULL,
      progress("1.27", "Pulling from library/nginx")
    )
    expect(pullText(state)).toBe("Pulling from library/nginx")

    state = nextPull(state, progress("aaa", "Already exists"))
    state = nextPull(state, progress("bbb", "Downloading"))
    state = nextPull(state, progress("ccc", "Pulling fs layer"))
    expect(pullText(state)).toBe("1 of 3 layers")

    state = nextPull(state, progress("bbb", "Pull complete"))
    state = nextPull(state, progress("", "Digest: sha256:abc"))
    expect(pullText(state)).toBe("2 of 3 layers")
    expect(state.status).toBe("Digest: sha256:abc")
  })
})
