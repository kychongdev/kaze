import { useState } from "react"

import { RevealButton } from "@/components/hidden-values"
import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Textarea } from "@/components/ui/textarea"
import { lineCount } from "@/lib/environment"

export type ComposeFiles = { compose: string; env: string }

/** The Compose file and the .env file, as two plain text fields. */
export function ComposeEditor({
  files,
  onChange,
  isDisabled,
  idPrefix,
}: {
  files: ComposeFiles
  onChange: (files: ComposeFiles) => void
  isDisabled?: boolean
  idPrefix: string
}) {
  // The .env file may hold passwords, so it starts hidden. An empty one
  // has nothing to hide, and typing in it counts as showing it, so it does
  // not vanish under the cursor. The files can arrive after the first
  // render, which is why this is not decided once when the page opens.
  const [isEnvRevealed, setIsEnvRevealed] = useState(false)
  const isEnvShown = isEnvRevealed || files.env === ""

  return (
    <FieldGroup>
      <Field>
        <FieldLabel htmlFor={`${idPrefix}-compose`}>compose.yaml</FieldLabel>
        <Textarea
          id={`${idPrefix}-compose`}
          value={files.compose}
          onChange={(event) =>
            onChange({ ...files, compose: event.target.value })
          }
          disabled={isDisabled}
          spellCheck={false}
          autoCapitalize="off"
          autoComplete="off"
          placeholder={
            'services:\n  web:\n    image: nginx:1.29\n    ports:\n      - "8080:80"'
          }
          className="min-h-64 font-mono text-base/6 sm:text-xs/5 md:text-xs/5"
        />
        <FieldDescription>
          Images are pulled, never built: a service with a build section is
          refused. Relative paths point into the project's folder on the server.
        </FieldDescription>
      </Field>
      <Field>
        <div className="flex items-center justify-between gap-2">
          {/* While the file is hidden there is no field to point at. */}
          <FieldLabel htmlFor={isEnvShown ? `${idPrefix}-env` : undefined}>
            .env
          </FieldLabel>
          {files.env !== "" ? (
            <RevealButton
              isShown={isEnvShown}
              onToggle={() => setIsEnvRevealed(!isEnvRevealed)}
              what=".env"
            />
          ) : null}
        </div>
        {isEnvShown ? (
          <Textarea
            id={`${idPrefix}-env`}
            value={files.env}
            onChange={(event) => {
              setIsEnvRevealed(true)
              onChange({ ...files, env: event.target.value })
            }}
            disabled={isDisabled}
            spellCheck={false}
            autoCapitalize="off"
            autoComplete="off"
            placeholder="TAG=1.29"
            className="min-h-20 font-mono text-base/6 sm:text-xs/5 md:text-xs/5"
          />
        ) : (
          <p className="flex min-h-20 items-center border border-dashed px-3 text-sm text-muted-foreground">
            {`Hidden: ${lineCount(files.env)} ${lineCount(files.env) === 1 ? "line" : "lines"}, which may hold passwords. Show it to read or change it.`}
          </p>
        )}
        <FieldDescription>
          Variables for the Compose file, such as ${"{TAG}"}. Kaze stores it
          encrypted. Leave it empty for none.
        </FieldDescription>
      </Field>
    </FieldGroup>
  )
}
