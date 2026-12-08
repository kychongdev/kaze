import { useState, type FormEvent } from "react"
import { useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import { RiUploadCloud2Line } from "@remixicon/react"

import { can } from "@/api/client"
import { meQuery, serverQuery } from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { Button } from "@/components/ui/button"
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { ComposeBreadcrumb } from "@/features/compose-breadcrumb"
import { ComposeEditor, type ComposeFiles } from "@/features/compose-editor"
import { ComposeOutput, useComposeRun } from "@/features/compose-run"
import { usePageTitle } from "@/lib/use-page-title"

/** What Docker Compose accepts as a project name. */
const PROJECT_NAME = /^[a-z0-9][a-z0-9_-]{0,62}$/

/** A new Compose project: a name and its files, deployed at once. */
export function ComposeNewPage({ serverId }: { serverId: string }) {
  const { data: me } = useSuspenseQuery(meQuery)
  const server = useQuery(serverQuery(serverId))
  const navigate = useNavigate()
  const deploy = useComposeRun(serverId)

  const [name, setName] = useState("")
  const [files, setFiles] = useState<ComposeFiles>({ compose: "", env: "" })
  const [isNameChecked, setIsNameChecked] = useState(false)

  usePageTitle("New Compose project")

  if (server.data && !can(me, "compose.deploy", server.data.group_id)) {
    return (
      <>
        <ComposeBreadcrumb
          serverId={serverId}
          serverName={server.data.name}
          page="New project"
        />
        <NotAllowed>
          Your account may not deploy Compose projects on this server. Ask a
          superadmin if you need to.
        </NotAllowed>
      </>
    )
  }

  const isNameValid = PROJECT_NAME.test(name)
  const canSubmit =
    isNameValid && files.compose.trim() !== "" && !deploy.isRunning

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    setIsNameChecked(true)

    if (!canSubmit) {
      return
    }

    const ended = await deploy.run(
      `Deploying ${name}`,
      `/servers/${serverId}/compose/${name}`,
      { method: "PUT", body: { compose: files.compose, env: files.env } }
    )

    // A project that was saved has a page of its own, even when its first
    // deploy failed: the version is kept there.
    if (ended.status === "done") {
      void navigate({
        to: "/servers/$serverId/compose/$name",
        params: { serverId, name },
      })
    }
  }

  return (
    <>
      <ComposeBreadcrumb
        serverId={serverId}
        serverName={server.data?.name}
        page="New project"
      />
      <PageHeader
        title="New Compose project"
        description="Kaze saves the files as version 1, sends them to the server and runs docker compose up."
      />
      <form className="flex max-w-3xl flex-col gap-6" onSubmit={submit}>
        <FieldGroup>
          <Field data-invalid={isNameChecked && !isNameValid}>
            <FieldLabel htmlFor="project-name">Name</FieldLabel>
            <Input
              id="project-name"
              value={name}
              onChange={(event) => setName(event.target.value)}
              onBlur={() => setIsNameChecked(name !== "")}
              aria-invalid={isNameChecked && !isNameValid}
              disabled={deploy.isRunning}
              autoComplete="off"
              spellCheck={false}
              placeholder="shop"
              className="max-w-sm font-mono"
            />
            {isNameChecked && !isNameValid ? (
              <FieldError>
                Use lower-case letters, digits, dashes and underscores, starting
                with a letter or a digit.
              </FieldError>
            ) : (
              <FieldDescription>
                Also the name of the project's folder on the server, and the
                start of its container names.
              </FieldDescription>
            )}
          </Field>
        </FieldGroup>
        <ComposeEditor
          files={files}
          onChange={setFiles}
          isDisabled={deploy.isRunning}
          idPrefix="new"
        />
        <div>
          <Button type="submit" disabled={!canSubmit}>
            {deploy.isRunning ? (
              <Spinner data-icon="inline-start" />
            ) : (
              <RiUploadCloud2Line data-icon="inline-start" />
            )}
            Deploy
          </Button>
        </div>
        <ComposeOutput lines={deploy.lines} state={deploy.state} />
        {deploy.state.status === "failed" ? (
          <p className="text-sm text-muted-foreground">
            When the files were saved before the deploy failed, the project is
            in the{" "}
            <Link
              to="/servers/$serverId/compose"
              params={{ serverId }}
              className="underline underline-offset-4"
            >
              list of projects
            </Link>{" "}
            now, where it can be fixed and deployed again.
          </p>
        ) : null}
      </form>
    </>
  )
}
