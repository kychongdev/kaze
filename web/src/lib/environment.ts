/**
 * Splits a Docker environment entry, "NAME=value", at its first "=". An
 * entry without one is a name alone, which Docker passes through from its
 * own environment.
 */
export function splitEnvEntry(entry: string): {
  name: string
  value: string | undefined
} {
  const at = entry.indexOf("=")

  return at === -1
    ? { name: entry, value: undefined }
    : { name: entry.slice(0, at), value: entry.slice(at + 1) }
}

/** How many lines a text has, not counting a final empty one. */
export function lineCount(text: string): number {
  if (text === "") {
    return 0
  }

  return text.replace(/\n$/, "").split("\n").length
}
