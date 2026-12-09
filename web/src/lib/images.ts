import type { Container, Schemas } from "@/api/client"

export type Image = Schemas["Image"]
export type PullProgress = Schemas["PullProgress"]

/** An image with the containers that use it. */
export type ImageRow = {
  image: Image
  /**
   * The names of the containers made from the image, stopped ones
   * included. Undefined when the containers could not be read.
   */
  usedBy: string[] | undefined
}

/**
 * Joins images to the containers made from them, newest image first.
 * Without the containers, each image's own count says whether it is used.
 */
export function imageRows(
  images: Image[],
  containers: Container[] | undefined
): ImageRow[] {
  return images
    .map((image) => ({
      image,
      usedBy: containers
        ?.filter((container) => container.image_id === image.id)
        .map((container) => container.name)
        .sort(),
    }))
    .sort(
      (a, b) =>
        Date.parse(b.image.created_at) - Date.parse(a.image.created_at) ||
        a.image.id.localeCompare(b.image.id)
    )
}

/** Whether no container uses the image. False when nobody knows. */
export function isUnused(row: ImageRow): boolean {
  return row.usedBy === undefined
    ? row.image.containers === 0
    : row.usedBy.length === 0
}

/** The images "Remove unused" removes, as far as the dashboard can tell. */
export function unusedRows(rows: ImageRow[]): ImageRow[] {
  return rows.filter(isUnused)
}

/** Their sizes added up. Layers they share are counted once per image. */
export function totalSize(rows: ImageRow[]): number {
  return rows.reduce((sum, row) => sum + row.image.size, 0)
}

/**
 * The names an image is shown by: its tags, or its digest's name when it
 * has none. An image without either is shown by its ID.
 */
export function imageNames(image: Image): string[] {
  const tags = image.tags.filter((tag) => tag !== "<none>:<none>")

  if (tags.length > 0) {
    return tags
  }

  return image.digests
    .filter((digest) => !digest.startsWith("<none>"))
    .map((digest) => digest.split("@")[0] ?? digest)
    .filter((name, index, all) => all.indexOf(name) === index)
}

/** Where a pull is: the layers Docker named, and how many of them are done. */
export type PullState = {
  layers: Record<string, string>
  /** The last line about the pull as a whole, such as "Digest: …". */
  status: string
}

export const NO_PULL: PullState = { layers: {}, status: "" }

/** Statuses after which Docker does nothing more with a layer. */
const LAYER_DONE = new Set(["Pull complete", "Already exists"])

/** The state after one progress message. */
export function nextPull(state: PullState, progress: PullProgress): PullState {
  // "Pulling from library/nginx" names the tag as its layer.
  if (progress.layer === "" || progress.status.startsWith("Pulling from")) {
    return { ...state, status: progress.status }
  }

  return {
    ...state,
    layers: { ...state.layers, [progress.layer]: progress.status },
  }
}

/** "3 of 7 layers", or Docker's own last line before any layer is named. */
export function pullText(state: PullState): string {
  const statuses = Object.values(state.layers)

  if (statuses.length === 0) {
    return state.status
  }

  const done = statuses.filter((status) => LAYER_DONE.has(status)).length

  return `${done} of ${statuses.length} layers`
}
