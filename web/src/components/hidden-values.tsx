import { useState } from "react"
import { EyeIcon, EyeOffIcon } from "lucide-react"

import { Button } from "@/components/ui/button"
import { splitEnvEntry } from "@/lib/environment"

/**
 * What stands in for a hidden value. Always the same length, so it says
 * nothing about the value.
 */
export const MASK = "••••••"

/**
 * The button that shows or hides values that may be secret. Hidden is
 * where every page starts: the choice is never remembered.
 */
export function RevealButton({
  isShown,
  onToggle,
  what,
}: {
  isShown: boolean
  onToggle: () => void
  /** Finishes "Show …" and "Hide …", such as "values" or ".env". */
  what: string
}) {
  return (
    <Button
      type="button"
      variant="outline"
      size="sm"
      // No aria-pressed: the label already changes with the state, and
      // "Hide values, pressed" says it twice, in two ways.
      onClick={onToggle}
    >
      {isShown ? (
        <EyeOffIcon data-icon="inline-start" />
      ) : (
        <EyeIcon data-icon="inline-start" />
      )}
      {isShown ? `Hide ${what}` : `Show ${what}`}
    </Button>
  )
}

/**
 * A container's environment, "NAME=value" entries. The names are shown;
 * the values only after "Show values", so they are not read over a
 * shoulder or in a shared screen.
 */
export function EnvironmentList({ entries }: { entries: string[] }) {
  const [isShown, setIsShown] = useState(false)

  if (entries.length === 0) {
    return <span className="text-muted-foreground">None</span>
  }

  return (
    <div className="flex flex-col items-start gap-2">
      <ul className="flex flex-col gap-1">
        {entries.map((entry, index) => {
          const { name, value } = splitEnvEntry(entry)

          return (
            // Names can repeat in a broken environment; the position cannot.
            <li
              key={`${index}:${name}`}
              className="font-mono text-xs break-all"
            >
              {name}
              {value === undefined ? null : isShown ? (
                `=${value}`
              ) : (
                <>
                  =<span aria-hidden="true">{MASK}</span>
                  <span className="sr-only">hidden</span>
                </>
              )}
            </li>
          )
        })}
      </ul>
      <RevealButton
        isShown={isShown}
        onToggle={() => setIsShown(!isShown)}
        what="values"
      />
    </div>
  )
}
