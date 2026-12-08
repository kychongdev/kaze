import { useRef, useState } from "react"
import { RiCheckLine, RiFileCopyLine } from "@remixicon/react"

import { Button } from "@/components/ui/button"
import { useMountEffect } from "@/lib/use-mount-effect"

const CONFIRM_MS = 2000

/** Copies a text and says so for a moment, in words as well as with the icon. */
export function CopyButton({ text, label }: { text: string; label: string }) {
  const [state, setState] = useState<"idle" | "copied" | "failed">("idle")
  const timer = useRef(0)

  useMountEffect(() => () => window.clearTimeout(timer.current))

  // Shows the outcome for a moment. A second click starts the moment over.
  function show(outcome: "copied" | "failed") {
    setState(outcome)
    window.clearTimeout(timer.current)
    timer.current = window.setTimeout(() => setState("idle"), CONFIRM_MS)
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(text)
      show("copied")
    } catch {
      // The browser refused, for example on a page that is not served
      // securely. The text is on screen, so it can still be selected.
      show("failed")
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
