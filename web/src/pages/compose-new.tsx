import { useState, type FormEvent } from "react"
import { useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { Link, useBlocker, useNavigate } from "@tanstack/react-router"
import { RiUploadCloud2Line } from "@remixicon/react"

import { can } from "@/api/client"
import { composeProjectsQuery, meQuery, serverQuery } from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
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
  const existing = useQuery(composeProjectsQuery(serverId))

  const [name, setName] = useState("")
  const [files, setFiles] = useState<ComposeFiles>({ compose: "", env: "" })
  const [isNameChecked, setIsNameChecked] = useState(false)

  usePageTitle("New Compose project")

  // Leaving with a file that was typed and not deployed asks first. A
  // deploy that ended well has saved it; one that is running goes on.
  const hasUnsavedText =
    files.compose.trim() !== "" &&
    deploy.state.status !== "done" &&
    !deploy.isRunning

  useBlocker({
    shouldBlockFn: () =>
      hasUnsavedText &&
      !window.confirm("The project was not deployed. Leave and lose the file?"),
    enableBeforeUnload: () => hasUnsavedText,
  })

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
  // Deploying under a name that is taken would replace that project's
  // files with these. This page only makes new ones.
  const isNameTaken = (existing.data ?? []).some(
    (project) => project.name === name
  )
  const isOnline = server.data?.status === "online"
  const canSubmit =
    isNameValid &&
    !isNameTaken &&
    isOnline &&
    existing.isSuccess &&
    files.compose.trim() !== "" &&
    !deploy.isRunning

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
          <Field data-invalid={isNameTaken || (isNameChecked && !isNameValid)}>
            <FieldLabel htmlFor="project-name">Name</FieldLabel>
            <Input
              id="project-name"
              value={name}
              onChange={(event) => setName(event.target.value)}
              onBlur={() => setIsNameChecked(name !== "")}
              aria-invalid={isNameTaken || (isNameChecked && !isNameValid)}
              disabled={deploy.isRunning}
              autoComplete="off"
              spellCheck={false}
              placeholder="shop"
              className="max-w-sm font-mono"
            />
            {isNameTaken ? (
              <FieldError>
                This server already has a project named {name}. Open it from the{" "}
                <Link
                  to="/servers/$serverId/compose"
                  params={{ serverId }}
                  className="underline underline-offset-4"
                >
                  list of projects
                </Link>{" "}
                to change it, or pick another name.
              </FieldError>
            ) : isNameChecked && !isNameValid ? (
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
        {server.data && !isOnline ? (
          <Alert>
            <AlertTitle>The server cannot be reached</AlertTitle>
            <AlertDescription>
              A project can be deployed once the server's agent is connected
              again. What you typed stays here until then.
            </AlertDescription>
          </Alert>
        ) : null}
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
