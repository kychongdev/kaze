import { useEffect, useState } from "react"
import { RiCheckLine, RiFileCopyLine } from "@remixicon/react"

import { Button } from "@/components/ui/button"

const CONFIRM_MS = 2000

/** Copies a text and says so for a moment, in words as well as with the icon. */
export function CopyButton({ text, label }: { text: string; label: string }) {
  const [state, setState] = useState<"idle" | "copied" | "failed">("idle")

  useEffect(() => {
    if (state === "idle") {
      return undefined
    }

    const timer = window.setTimeout(() => setState("idle"), CONFIRM_MS)

    return () => window.clearTimeout(timer)
  }, [state])

  async function copy() {
    try {
      await navigator.clipboard.writeText(text)
      setState("copied")
    } catch {
      // The browser refused, for example on a page that is not served
      // securely. The text is on screen, so it can still be selected.
      setState("failed")
    }
  }

  return (
    <Button
      type="button"
      variant="outline"
      size="xs"
      onClick={copy}
      aria-label={label}
    >
      {state === "copied" ? (
        <RiCheckLine data-icon="inline-start" />
      ) : (
        <RiFileCopyLine data-icon="inline-start" />
      )}
      <span aria-live="polite">
        {state === "copied"
          ? "Copied"
          : state === "failed"
            ? "Select it by hand"
            : "Copy"}
      </span>
    </Button>
  )
}
