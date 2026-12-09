import { useState, type FormEvent, type ReactNode } from "react"
import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { Link, useBlocker, useNavigate } from "@tanstack/react-router"
import { PlusIcon, SaveIcon, XIcon } from "lucide-react"
import { toast } from "sonner"

import { api, can, isStatus, messageOf, unwrap } from "@/api/client"
import {
  containerQuery,
  meQuery,
  serverQuery,
  type ContainerDetails,
} from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { ServerUnreachable } from "@/components/server-unreachable"
import { LoadError } from "@/components/states"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import { Button, buttonVariants } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import {
  EnvironmentEditor,
  envDraftProblem,
  envOfDraft,
  type EnvDraft,
} from "@/features/environment-editor"
import {
  MOUNT_TYPES,
  PROTOCOLS,
  RESTART_NAMES,
  canEditMounts,
  composeProjectOf,
  editOf,
  formOf,
  isEmptyEdit,
  isMaxRetriesValid,
  isPublicAddress,
  mountProblem,
  portProblem,
  type ContainerEdit,
  type EditForm,
  type MountRow,
  type MountType,
  type PortRow,
  type Protocol,
  type RestartName,
} from "@/lib/container-edit"
import { usePageTitle } from "@/lib/use-page-title"

const RESTART_LABELS: Record<RestartName, string> = {
  no: "Never",
  always: "Always",
  "unless-stopped": "Unless stopped by hand",
  "on-failure": "When it fails",
}

const RESTART_ITEMS = RESTART_NAMES.map((value) => ({
  value,
  label: RESTART_LABELS[value],
}))

const PROTOCOL_ITEMS = PROTOCOLS.map((value) => ({
  value,
  label: value.toUpperCase(),
}))

const MOUNT_ITEMS = MOUNT_TYPES.map((value) => ({
  value,
  label: value === "volume" ? "Volume" : "Server folder",
}))

/** The parts of a container, as the confirmation names them. */
const PART_NAMES: Record<keyof ContainerEdit, string> = {
  image: "image",
  env: "environment",
  ports: "published ports",
  mounts: "mounts",
  restart_policy: "restart policy",
}

/**
 * Changes a container's image, environment, ports, mounts and restart
 * policy. Docker cannot change a container in place, so saving replaces it
 * with a new one of the same name.
 */
export function ContainerEditPage({
  serverId,
  containerId,
}: {
  serverId: string
  containerId: string
}) {
  const { data: me } = useSuspenseQuery(meQuery)
  const server = useQuery(serverQuery(serverId))
  // Read once: the form starts from these settings, and a refetch must not
  // move what it compares with.
  const container = useQuery({
    ...containerQuery(serverId, containerId),
    refetchInterval: false,
  })

  const name = (container.data?.Name ?? containerId).replace(/^\//, "")

  usePageTitle(`Edit ${name}`)

  const crumbs = (
    <Breadcrumb className="mb-4">
      <BreadcrumbList>
        <BreadcrumbItem>
          <BreadcrumbLink render={<Link to="/servers" />}>
            Servers
          </BreadcrumbLink>
        </BreadcrumbItem>
        <BreadcrumbSeparator />
        <BreadcrumbItem>
          <BreadcrumbLink
            render={<Link to="/servers/$serverId" params={{ serverId }} />}
          >
            {server.data?.name ?? "Server"}
          </BreadcrumbLink>
        </BreadcrumbItem>
        <BreadcrumbSeparator />
        <BreadcrumbItem>
          <BreadcrumbLink
            render={
              <Link
                to="/servers/$serverId/containers/$containerId"
                params={{ serverId, containerId }}
                search={{}}
              />
            }
          >
            {name}
          </BreadcrumbLink>
        </BreadcrumbItem>
        <BreadcrumbSeparator />
        <BreadcrumbItem>
          <BreadcrumbPage>Edit</BreadcrumbPage>
        </BreadcrumbItem>
      </BreadcrumbList>
    </Breadcrumb>
  )

  if (server.data && !can(me, "container.edit", server.data.group_id)) {
    return (
      <>
        {crumbs}
        <NotAllowed>
          Your account may not change containers in this server's group. A Kaze
          administrator can change that.
        </NotAllowed>
      </>
    )
  }

  if (container.isPending || server.isPending) {
    return (
      <>
        {crumbs}
        <div className="flex flex-col gap-4" role="status">
          <span className="sr-only">Loading the container</span>
          <Skeleton className="h-8 w-64" />
          <Skeleton className="h-10 w-full max-w-3xl" />
          <Skeleton className="h-40 w-full max-w-3xl" />
        </div>
      </>
    )
  }

  if (server.data && server.data.status !== "online") {
    return (
      <>
        {crumbs}
        <PageHeader title={`Edit ${name}`} />
        <ServerUnreachable server={server.data} />
      </>
    )
  }

  if (container.isError || server.isError) {
    const error = container.error ?? server.error
    const isGone = isStatus(error, 404)

    return (
      <>
        {crumbs}
        <LoadError
          title={
            isGone
              ? "There is no such container"
              : "The container could not be loaded"
          }
          error={error}
          onRetry={
            isGone
              ? undefined
              : () => {
                  void container.refetch()
                  void server.refetch()
                }
          }
        />
      </>
    )
  }

  const details = container.data
  const project = composeProjectOf(details)

  if (project !== "") {
    return (
      <>
        {crumbs}
        <PageHeader title={`Edit ${name}`} />
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>Change it in its Compose file</EmptyTitle>
            <EmptyDescription>
              {name} belongs to the Compose project {project}. A change made
              here would be undone by the project's next deploy.
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>
            <Link
              to="/servers/$serverId/compose/$name"
              params={{ serverId, name: project }}
              className={buttonVariants()}
            >
              Open {project}
            </Link>
          </EmptyContent>
        </Empty>
      </>
    )
  }

  if (details.HostConfig?.AutoRemove) {
    return (
      <>
        {crumbs}
        <PageHeader title={`Edit ${name}`} />
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>This container cannot be edited</EmptyTitle>
            <EmptyDescription>
              Docker removes {name} as soon as it stops, so it cannot be stopped
              and replaced by a changed copy.
            </EmptyDescription>
          </EmptyHeader>
        </Empty>
      </>
    )
  }

  return (
    <>
      {crumbs}
      <PageHeader
        title={`Edit ${name}`}
        description="Docker cannot change a container in place. Saving replaces it with a new container of the same name."
      />
      <EditContainerForm
        serverId={serverId}
        name={name}
        details={details}
        canPublish={can(me, "container.publish_ports", server.data.group_id)}
        canSeeEnv={can(me, "container.view_env", server.data.group_id)}
      />
    </>
  )
}

function EditContainerForm({
  serverId,
  name,
  details,
  canPublish,
  canSeeEnv,
}: {
  serverId: string
  name: string
  details: ContainerDetails
  canPublish: boolean
  /** Without it the API hides the values, and they cannot be edited. */
  canSeeEnv: boolean
}) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const [before] = useState(() => formOf(details))
  const [image, setImage] = useState(before.image)
  const [env, setEnv] = useState<EnvDraft>({ mode: "rows", rows: before.env })
  const [ports, setPorts] = useState(before.ports)
  const [mounts, setMounts] = useState(before.mounts)
  const [restart, setRestart] = useState(before.restart)
  const [maxRetries, setMaxRetries] = useState(before.maxRetries)
  const [isConfirming, setIsConfirming] = useState(false)
  const [isSaved, setIsSaved] = useState(false)
  const isMountsEditable = canEditMounts(details)

  const after: EditForm = {
    image,
    env: envOfDraft(env),
    ports,
    mounts,
    restart,
    maxRetries,
  }
  const edit = editOf(before, after)

  const save = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/servers/{id}/docker/containers/{cid}/recreate", {
          params: { path: { id: serverId, cid: name } },
          body: edit,
        })
      ),
    onSuccess: async (created) => {
      setIsSaved(true)
      toast.success(`${name} replaced`, {
        description:
          created.warnings.length > 0 ? created.warnings.join(" ") : undefined,
      })
      await queryClient.invalidateQueries({
        queryKey: ["servers", serverId, "containers"],
      })
      await navigate({
        to: "/servers/$serverId/containers/$containerId",
        params: { serverId, containerId: name },
        search: { tab: "details" },
      })
    },
  })

  const isChanged = !isEmptyEdit(edit)
  const isBusy = save.isPending

  useBlocker({
    shouldBlockFn: () =>
      isChanged &&
      !isSaved &&
      !window.confirm("The changes were not saved. Leave and lose them?"),
    enableBeforeUnload: () => isChanged && !isSaved,
  })

  const isPortsChanged = edit.ports !== undefined
  // Only a changed list is checked: the container may already publish a
  // port that this account could not publish itself.
  const portProblems = ports.map((row) =>
    !isPortsChanged
      ? ""
      : portProblem(row) ||
        (!canPublish && isPublicAddress(row.hostIp)
          ? "Your account may publish ports on 127.0.0.1 only."
          : "")
  )
  const mountProblems = mounts.map(mountProblem)
  const imageProblem = image.trim() === "" ? "The image is needed." : ""
  const envProblem = envDraftProblem(env)
  const retriesProblem =
    restart === "on-failure" && !isMaxRetriesValid(maxRetries)
      ? "A number from 0 to 1000."
      : ""
  const isValid =
    imageProblem === "" &&
    envProblem === "" &&
    retriesProblem === "" &&
    portProblems.every((problem) => problem === "") &&
    mountProblems.every((problem) => problem === "")

  const changedParts = (Object.keys(edit) as (keyof ContainerEdit)[]).map(
    (part) => PART_NAMES[part]
  )

  const submit = (event: FormEvent) => {
    event.preventDefault()

    if (isValid && isChanged && !isBusy) {
      setIsConfirming(true)
    }
  }

  return (
    <form className="flex max-w-3xl flex-col gap-8" onSubmit={submit}>
      <FieldGroup>
        <Field data-invalid={imageProblem !== "" || undefined}>
          <FieldLabel htmlFor="edit-image">Image</FieldLabel>
          <Input
            id="edit-image"
            value={image}
            onChange={(event) => setImage(event.target.value)}
            aria-invalid={imageProblem !== "" || undefined}
            disabled={isBusy}
            spellCheck={false}
            autoComplete="off"
            className="font-mono"
          />
          {imageProblem !== "" ? (
            <FieldError>{imageProblem}</FieldError>
          ) : (
            <FieldDescription>
              Change the tag to update, such as nginx:1.27 to nginx:1.28. The
              new image is pulled before the container is stopped.
            </FieldDescription>
          )}
        </Field>
      </FieldGroup>

      <Section
        title="Environment"
        description="Variables the container starts with, the image's own ones such as PATH included. Those left as they are keep following the image when it is updated."
      >
        {canSeeEnv ? (
          <EnvironmentEditor
            draft={env}
            onChange={setEnv}
            isDisabled={isBusy}
          />
        ) : (
          <p className="text-sm text-muted-foreground">
            Your account may not see the values of environment variables, so the
            environment is kept as it is.
          </p>
        )}
      </Section>

      <Section
        title="Published ports"
        description={
          canPublish
            ? "Ports other machines reach on the server. An empty address means every address of the server."
            : "Ports reached on the server. Your account may publish them on 127.0.0.1 only, which keeps them to the server itself."
        }
      >
        <PortRows
          rows={ports}
          problems={portProblems}
          onChange={setPorts}
          isDisabled={isBusy}
        />
      </Section>

      <Section
        title="Mounts"
        description="Volumes and server folders the container reads and writes. Everything else it writes is lost when it is replaced."
      >
        {isMountsEditable ? (
          <MountRows
            rows={mounts}
            problems={mountProblems}
            onChange={setMounts}
            isDisabled={isBusy}
          />
        ) : (
          <p className="text-sm text-muted-foreground">
            The container has a mount of a kind this form does not show, such as
            tmpfs. Its mounts are kept as they are.
          </p>
        )}
      </Section>

      <Section title="Restart policy">
        <div className="grid gap-6 sm:grid-cols-2">
          <Field>
            <FieldLabel htmlFor="edit-restart">Restart it</FieldLabel>
            <Select
              items={RESTART_ITEMS}
              value={restart}
              disabled={isBusy}
              onValueChange={(value) => setRestart(value as RestartName)}
            >
              <SelectTrigger id="edit-restart" className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {RESTART_ITEMS.map((item) => (
                    <SelectItem key={item.value} value={item.value}>
                      {item.label}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
          </Field>
          {restart === "on-failure" ? (
            <Field data-invalid={retriesProblem !== "" || undefined}>
              <FieldLabel htmlFor="edit-retries">Tries at most</FieldLabel>
              <Input
                id="edit-retries"
                inputMode="numeric"
                value={maxRetries}
                onChange={(event) => setMaxRetries(event.target.value)}
                aria-invalid={retriesProblem !== "" || undefined}
                disabled={isBusy}
              />
              {retriesProblem !== "" ? (
                <FieldError>{retriesProblem}</FieldError>
              ) : (
                <FieldDescription>0 means no limit.</FieldDescription>
              )}
            </Field>
          ) : null}
        </div>
      </Section>

      {save.isError ? (
        <Alert variant="destructive">
          <AlertTitle>{name} was not replaced</AlertTitle>
          <AlertDescription>{messageOf(save.error)}</AlertDescription>
        </Alert>
      ) : null}

      <div className="flex flex-wrap items-center gap-3">
        <Button type="submit" disabled={!isValid || !isChanged || isBusy}>
          {isBusy ? (
            <Spinner data-icon="inline-start" />
          ) : (
            <SaveIcon data-icon="inline-start" />
          )}
          {isBusy ? "Replacing" : "Save"}
        </Button>
        <Link
          to="/servers/$serverId/containers/$containerId"
          params={{ serverId, containerId: name }}
          search={{}}
          className={buttonVariants({ variant: "outline" })}
        >
          Cancel
        </Link>
        {!isChanged ? (
          <span className="text-sm text-muted-foreground">
            Nothing changed yet.
          </span>
        ) : null}
      </div>

      <AlertDialog open={isConfirming} onOpenChange={setIsConfirming}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Replace {name}?</AlertDialogTitle>
            <AlertDialogDescription>
              Kaze makes a new {name} with the changed {listText(changedParts)}{" "}
              and removes the old one. Files it wrote outside a volume are lost.
              It is offline for a few seconds. If the new container does not
              start, the old one is put back.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Keep editing</AlertDialogCancel>
            <AlertDialogAction onClick={() => save.mutate()}>
              Replace container
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </form>
  )
}

/** "a", "a and b", "a, b and c". */
function listText(parts: string[]): string {
  if (parts.length <= 1) {
    return parts.join("")
  }

  return `${parts.slice(0, -1).join(", ")} and ${parts.at(-1)}`
}

function Section({
  title,
  description,
  children,
}: {
  title: string
  description?: string
  children: ReactNode
}) {
  return (
    <FieldSet>
      <FieldLegend>{title}</FieldLegend>
      {description ? <FieldDescription>{description}</FieldDescription> : null}
      {children}
    </FieldSet>
  )
}

function PortRows({
  rows,
  problems,
  onChange,
  isDisabled,
}: {
  rows: PortRow[]
  problems: string[]
  onChange: (rows: PortRow[]) => void
  isDisabled: boolean
}) {
  const setRow = (index: number, row: PortRow) =>
    onChange(rows.map((current, at) => (at === index ? row : current)))

  return (
    <div className="flex flex-col gap-4">
      {rows.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          None. Nothing outside the container can reach it.
        </p>
      ) : (
        <ul className="flex flex-col gap-4">
          {rows.map((row, index) => {
            const label = `port ${index + 1}`
            const problem = problems[index] ?? ""

            return (
              <li
                key={index}
                className="flex flex-col gap-1 border-b pb-4 @xl/page:border-b-0 @xl/page:pb-0"
              >
                <div className="grid grid-cols-2 items-end gap-x-3 gap-y-2 @xl/page:grid-cols-[minmax(0,2fr)_minmax(0,1fr)_minmax(0,1fr)_6rem_auto]">
                  <Labeled label="Server address" id={`port-ip-${index}`}>
                    <Input
                      id={`port-ip-${index}`}
                      value={row.hostIp}
                      onChange={(event) =>
                        setRow(index, { ...row, hostIp: event.target.value })
                      }
                      disabled={isDisabled}
                      placeholder="Every address"
                      spellCheck={false}
                      autoComplete="off"
                      className="font-mono text-xs md:text-xs"
                    />
                  </Labeled>
                  <Labeled label="Server port" id={`port-host-${index}`}>
                    <Input
                      id={`port-host-${index}`}
                      inputMode="numeric"
                      value={row.hostPort}
                      onChange={(event) =>
                        setRow(index, { ...row, hostPort: event.target.value })
                      }
                      aria-invalid={problem !== "" || undefined}
                      disabled={isDisabled}
                      className="font-mono text-xs md:text-xs"
                    />
                  </Labeled>
                  <Labeled
                    label="Container port"
                    id={`port-container-${index}`}
                  >
                    <Input
                      id={`port-container-${index}`}
                      inputMode="numeric"
                      value={row.containerPort}
                      onChange={(event) =>
                        setRow(index, {
                          ...row,
                          containerPort: event.target.value,
                        })
                      }
                      aria-invalid={problem !== "" || undefined}
                      disabled={isDisabled}
                      className="font-mono text-xs md:text-xs"
                    />
                  </Labeled>
                  <Labeled label="Protocol" id={`port-protocol-${index}`}>
                    <Select
                      items={PROTOCOL_ITEMS}
                      value={row.protocol}
                      disabled={isDisabled}
                      onValueChange={(value) =>
                        setRow(index, { ...row, protocol: value as Protocol })
                      }
                    >
                      <SelectTrigger
                        id={`port-protocol-${index}`}
                        className="w-full"
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {PROTOCOL_ITEMS.map((item) => (
                            <SelectItem key={item.value} value={item.value}>
                              {item.label}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                  </Labeled>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="col-span-2 justify-self-end @xl/page:col-span-1"
                    aria-label={`Remove ${label}`}
                    disabled={isDisabled}
                    onClick={() =>
                      onChange(rows.filter((_, at) => at !== index))
                    }
                  >
                    <XIcon />
                  </Button>
                </div>
                {problem !== "" ? (
                  <p className="text-sm text-destructive" role="alert">
                    {problem}
                  </p>
                ) : null}
              </li>
            )
          })}
        </ul>
      )}
      <div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={isDisabled}
          onClick={() =>
            onChange([
              ...rows,
              {
                containerPort: "",
                protocol: "tcp",
                hostIp: "127.0.0.1",
                hostPort: "",
              },
            ])
          }
        >
          <PlusIcon data-icon="inline-start" />
          Add port
        </Button>
      </div>
    </div>
  )
}

function MountRows({
  rows,
  problems,
  onChange,
  isDisabled,
}: {
  rows: MountRow[]
  problems: string[]
  onChange: (rows: MountRow[]) => void
  isDisabled: boolean
}) {
  const setRow = (index: number, row: MountRow) =>
    onChange(rows.map((current, at) => (at === index ? row : current)))

  return (
    <div className="flex flex-col gap-4">
      {rows.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          None. Everything it writes is lost when it is replaced.
        </p>
      ) : (
        <ul className="flex flex-col gap-4">
          {rows.map((row, index) => {
            const problem = problems[index] ?? ""

            return (
              <li
                key={index}
                className="flex flex-col gap-1 border-b pb-4 @xl/page:border-b-0 @xl/page:pb-0"
              >
                <div className="grid grid-cols-2 items-end gap-x-3 gap-y-2 @xl/page:grid-cols-[9rem_minmax(0,1fr)_minmax(0,1fr)_auto_auto]">
                  <Labeled label="Kind" id={`mount-type-${index}`}>
                    <Select
                      items={MOUNT_ITEMS}
                      value={row.type}
                      disabled={isDisabled}
                      onValueChange={(value) =>
                        setRow(index, { ...row, type: value as MountType })
                      }
                    >
                      <SelectTrigger
                        id={`mount-type-${index}`}
                        className="w-full"
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {MOUNT_ITEMS.map((item) => (
                            <SelectItem key={item.value} value={item.value}>
                              {item.label}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                  </Labeled>
                  <Labeled
                    label={row.type === "volume" ? "Volume" : "Server path"}
                    id={`mount-source-${index}`}
                  >
                    <Input
                      id={`mount-source-${index}`}
                      value={row.source}
                      onChange={(event) =>
                        setRow(index, { ...row, source: event.target.value })
                      }
                      aria-invalid={problem !== "" || undefined}
                      disabled={isDisabled}
                      spellCheck={false}
                      autoComplete="off"
                      className="font-mono text-xs md:text-xs"
                    />
                  </Labeled>
                  <Labeled label="Container path" id={`mount-target-${index}`}>
                    <Input
                      id={`mount-target-${index}`}
                      value={row.target}
                      onChange={(event) =>
                        setRow(index, { ...row, target: event.target.value })
                      }
                      aria-invalid={problem !== "" || undefined}
                      disabled={isDisabled}
                      spellCheck={false}
                      autoComplete="off"
                      className="font-mono text-xs md:text-xs"
                    />
                  </Labeled>
                  <Field
                    orientation="horizontal"
                    className="w-auto self-center max-sm:min-h-11"
                  >
                    <Checkbox
                      id={`mount-ro-${index}`}
                      checked={row.readOnly}
                      disabled={isDisabled}
                      onCheckedChange={(checked) =>
                        setRow(index, { ...row, readOnly: checked === true })
                      }
                    />
                    <FieldLabel
                      htmlFor={`mount-ro-${index}`}
                      className="font-normal tracking-normal whitespace-nowrap normal-case"
                    >
                      Read only
                    </FieldLabel>
                  </Field>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="col-span-2 justify-self-end @xl/page:col-span-1"
                    aria-label={`Remove the mount on ${row.target || `row ${index + 1}`}`}
                    disabled={isDisabled}
                    onClick={() =>
                      onChange(rows.filter((_, at) => at !== index))
                    }
                  >
                    <XIcon />
                  </Button>
                </div>
                {problem !== "" ? (
                  <p className="text-sm text-destructive" role="alert">
                    {problem}
                  </p>
                ) : null}
              </li>
            )
          })}
        </ul>
      )}
      <div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={isDisabled}
          onClick={() =>
            onChange([
              ...rows,
              { type: "volume", source: "", target: "", readOnly: false },
            ])
          }
        >
          <PlusIcon data-icon="inline-start" />
          Add mount
        </Button>
      </div>
    </div>
  )
}

/** A small label over one field of a row. */
function Labeled({
  label,
  id,
  children,
}: {
  label: string
  id: string
  children: ReactNode
}) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <label htmlFor={id} className="text-xs text-muted-foreground">
        {label}
      </label>
      {children}
    </div>
  )
}
