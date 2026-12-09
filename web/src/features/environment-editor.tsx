import { useState } from "react"
import { PlusIcon, XIcon } from "lucide-react"

import { MASK, RevealButton } from "@/components/hidden-values"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import {
  envRowsOf,
  envRowsProblem,
  envText,
  envTextProblem,
  fitsOnALine,
  type EnvRow,
} from "@/lib/container-edit"

/** Keeps password managers from offering to fill or save the values. */
const NOT_A_LOGIN = {
  autoComplete: "off",
  "data-1p-ignore": true,
  "data-lpignore": "true",
  "data-bwignore": true,
} as const

/** What the editor holds: rows, or the same variables as text. */
export type EnvDraft =
  { mode: "rows"; rows: EnvRow[] } | { mode: "text"; text: string }

/** The variables a draft holds. Text that cannot be read gives its rows as far as they go. */
export function envOfDraft(draft: EnvDraft): EnvRow[] {
  return draft.mode === "rows" ? draft.rows : envRowsOf(draft.text)
}

/** Why a draft cannot be saved, or "" when it can. */
export function envDraftProblem(draft: EnvDraft): string {
  return draft.mode === "rows"
    ? envRowsProblem(draft.rows)
    : envTextProblem(draft.text)
}

/**
 * A container's environment as rows of name and value, or as one text of
 * NAME=value lines. Values are hidden until "Show values"; in text mode the
 * whole text is, as a name can say what a value is.
 */
export function EnvironmentEditor({
  draft,
  onChange,
  isDisabled,
}: {
  draft: EnvDraft
  onChange: (draft: EnvDraft) => void
  isDisabled: boolean
}) {
  const [isShown, setIsShown] = useState(false)
  // The row whose value is being typed. It stays a field until the typing
  // is over: a value that became the mark at its first character took the
  // field away, and every key after the first was lost.
  const [typingAt, setTypingAt] = useState<number | null>(null)
  const problem = envDraftProblem(draft)
  const rows = envOfDraft(draft)
  const canUseText = fitsOnALine(rows)
  const isText = draft.mode === "text"

  const setRows = (next: EnvRow[]) => onChange({ mode: "rows", rows: next })
  const setRow = (index: number, row: EnvRow) =>
    setRows(rows.map((current, at) => (at === index ? row : current)))

  const switchMode = (toText: boolean) =>
    onChange(
      toText ? { mode: "text", text: envText(rows) } : { mode: "rows", rows }
    )

  // Text that cannot be read stays text, so nothing typed is lost.
  const canLeaveText = !isText || problem === ""

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <Field orientation="horizontal" className="w-auto">
          <Checkbox
            id="env-as-text"
            checked={isText}
            disabled={isDisabled || (!isText && !canUseText) || !canLeaveText}
            onCheckedChange={(checked) => switchMode(checked === true)}
          />
          <FieldLabel
            htmlFor="env-as-text"
            className="font-normal tracking-normal normal-case"
          >
            Edit as text
          </FieldLabel>
        </Field>
        <RevealButton
          isShown={isShown}
          onToggle={() => setIsShown(!isShown)}
          what="values"
        />
      </div>

      {isText ? (
        <Field data-invalid={problem !== "" || undefined}>
          <FieldLabel htmlFor="env-text" className="sr-only">
            Environment, one NAME=value per line
          </FieldLabel>
          {isShown ? (
            <Textarea
              id="env-text"
              value={draft.text}
              onChange={(event) =>
                onChange({ mode: "text", text: event.target.value })
              }
              disabled={isDisabled}
              aria-invalid={problem !== "" || undefined}
              spellCheck={false}
              {...NOT_A_LOGIN}
              className="min-h-32 font-mono text-xs md:text-xs"
            />
          ) : (
            <p className="border-b border-input py-3 text-sm text-muted-foreground">
              {rows.length === 1
                ? "1 variable, hidden."
                : `${rows.length} variables, hidden.`}{" "}
              Show the values to edit the text.
            </p>
          )}
          {problem !== "" ? (
            <FieldError>{problem}</FieldError>
          ) : (
            <FieldDescription>One NAME=value per line.</FieldDescription>
          )}
        </Field>
      ) : (
        <>
          {rows.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              No variables. The image's own defaults still apply.
            </p>
          ) : (
            <ul className="flex flex-col gap-2">
              {rows.map((row, index) => (
                // A row has no identity but its place: names can be typed
                // twice, and both are kept until one is fixed.
                <li
                  key={index}
                  className="grid grid-cols-[minmax(0,2fr)_minmax(0,3fr)_auto] items-end gap-2"
                >
                  <Input
                    aria-label={`Name of variable ${index + 1}`}
                    value={row.name}
                    onChange={(event) =>
                      setRow(index, { ...row, name: event.target.value })
                    }
                    disabled={isDisabled}
                    spellCheck={false}
                    autoComplete="off"
                    placeholder="NAME"
                    className="font-mono text-xs md:text-xs"
                  />
                  {isShown || row.value === "" || typingAt === index ? (
                    <Input
                      aria-label={`Value of ${row.name || `variable ${index + 1}`}`}
                      value={row.value}
                      onChange={(event) =>
                        setRow(index, { ...row, value: event.target.value })
                      }
                      onFocus={() => setTypingAt(index)}
                      onBlur={() => setTypingAt(null)}
                      disabled={isDisabled}
                      spellCheck={false}
                      {...NOT_A_LOGIN}
                      placeholder="value"
                      className="font-mono text-xs md:text-xs"
                    />
                  ) : (
                    // The same mark for every value, so its length is not
                    // given away either. Show the values to change one.
                    <span className="flex h-10 items-center border-b border-input font-mono text-xs text-muted-foreground">
                      <span aria-hidden="true">{MASK}</span>
                      <span className="sr-only">
                        Value of {row.name || `variable ${index + 1}`}, hidden
                      </span>
                    </span>
                  )}
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    aria-label={`Remove ${row.name || `variable ${index + 1}`}`}
                    disabled={isDisabled}
                    onClick={() =>
                      setRows(rows.filter((_, at) => at !== index))
                    }
                  >
                    <XIcon />
                  </Button>
                </li>
              ))}
            </ul>
          )}
          {problem !== "" ? (
            <p className="text-sm text-destructive" role="alert">
              {problem}
            </p>
          ) : null}
          <div>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={isDisabled}
              onClick={() => setRows([...rows, { name: "", value: "" }])}
            >
              <PlusIcon data-icon="inline-start" />
              Add variable
            </Button>
          </div>
        </>
      )}

      {!canUseText && !isText ? (
        <p className="text-sm text-muted-foreground">
          A value has a line break in it, so the variables cannot be edited as
          text.
        </p>
      ) : null}
    </div>
  )
}
