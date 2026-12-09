/**
 * Where needle occurs in text, ignoring upper and lower case: the offset
 * of each match, without overlaps. Plain text: characters such as "." or
 * "*" mean themselves.
 */
export function findMatches(text: string, needle: string): number[] {
  return matcherFor(needle)(text)
}

/**
 * The same search as findMatches, prepared once for many texts: a log is
 * thousands of lines, and all of them are searched for the same needle.
 */
export function matcherFor(needle: string): (text: string) => number[] {
  if (needle === "") {
    return () => []
  }

  // A regular expression with the "i" flag keeps the offsets of the
  // original text, which lowercasing both sides would not for every
  // alphabet.
  const pattern = new RegExp(escapeRegExp(needle), "giu")

  return (text) => Array.from(text.matchAll(pattern), (match) => match.index)
}

/**
 * Cuts text into the parts between matches and the matches themselves, for
 * highlighting. Each match is length characters long.
 */
export function splitAtMatches(
  text: string,
  offsets: number[],
  length: number
): { text: string; match?: number }[] {
  const parts: { text: string; match?: number }[] = []
  let from = 0

  offsets.forEach((offset, match) => {
    if (offset > from) {
      parts.push({ text: text.slice(from, offset) })
    }

    parts.push({ text: text.slice(offset, offset + length), match })
    from = offset + length
  })

  if (from < text.length) {
    parts.push({ text: text.slice(from) })
  }

  return parts
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
}
