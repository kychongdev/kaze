import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Textarea } from "@/components/ui/textarea"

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
        <FieldLabel htmlFor={`${idPrefix}-env`}>.env</FieldLabel>
        <Textarea
          id={`${idPrefix}-env`}
          value={files.env}
          onChange={(event) => onChange({ ...files, env: event.target.value })}
          disabled={isDisabled}
          spellCheck={false}
          autoCapitalize="off"
          autoComplete="off"
          placeholder="TAG=1.29"
          className="min-h-20 font-mono text-base/6 sm:text-xs/5 md:text-xs/5"
        />
        <FieldDescription>
          Variables for the Compose file, such as ${"{TAG}"}. Kaze stores it
          encrypted. Leave it empty for none.
        </FieldDescription>
      </Field>
    </FieldGroup>
  )
}
