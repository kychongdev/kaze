import { useState, type FormEvent } from "react"
import {
  useMutation,
  useQueries,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { PlusIcon } from "lucide-react"
import { toast } from "sonner"

import {
  api,
  can,
  messageOf,
  unwrap,
  type Group,
  type Me,
  type Registry,
  type RegistryTest,
} from "@/api/client"
import { groupsQuery, meQuery } from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows, RefreshFailed } from "@/components/states"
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
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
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
import { Spinner } from "@/components/ui/spinner"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { Textarea } from "@/components/ui/textarea"
import { timeAgo, zonedDateTime } from "@/lib/format"
import { PROVIDERS, hostProblem, providerOf } from "@/lib/registries"
import { usePageTitle } from "@/lib/use-page-title"

type Task =
  | { kind: "create" }
  | { kind: "edit"; registry: Registry }
  | { kind: "delete"; registry: Registry }

/** What "Test" found for a login, or why it could not try. */
type Tested = { result: RegistryTest } | { error: string }

/**
 * The logins Kaze keeps for private image registries, per group. Pulls,
 * new containers, Compose deploys and deploy hooks of the group's servers
 * use them.
 */
export function RegistriesPage() {
  usePageTitle("Registries")

  const { data: me } = useSuspenseQuery(meQuery)

  if (!can(me, "registry.view")) {
    return (
      <>
        <PageHeader title="Registries" />
        <NotAllowed>
          Your account may not see registry logins. Ask a superadmin if you need
          to.
        </NotAllowed>
      </>
    )
  }

  return <Registries me={me} />
}

function Registries({ me }: { me: Me }) {
  const groups = useQuery(groupsQuery)
  const visible = (groups.data ?? []).filter((group) =>
    can(me, "registry.view", group.id)
  )
  const lists = useQueries({
    queries: visible.map((group) => ({
      queryKey: ["registries", group.id],
      queryFn: () =>
        unwrap(
          api.GET("/groups/{id}/registries", {
            params: { path: { id: group.id } },
          })
        ),
    })),
  })
  const [task, setTask] = useState<Task | null>(null)
  const [tested, setTested] = useState<Record<string, Tested>>({})

  const registries = lists.flatMap((list) => list.data ?? [])
  const failed = lists.find((list) => list.isError && !list.data)
  const refreshFailed = lists.find((list) => list.isRefetchError && list.data)
  const isPending = groups.isPending || lists.some((list) => list.isPending)
  const groupName = (id: string) =>
    groups.data?.find((group) => group.id === id)?.name ?? ""
  const canAdd = visible.some((group) => can(me, "registry.manage", group.id))

  const addButton = canAdd ? (
    <Button onClick={() => setTask({ kind: "create" })}>
      <PlusIcon data-icon="inline-start" />
      Add login
    </Button>
  ) : null

  return (
    <>
      <PageHeader
        title="Registries"
        description="Logins for private image registries. The servers of a group use its login when they pull an image from that registry: by hand, for a new container, or in a Compose deploy."
        actions={registries.length > 0 ? addButton : null}
      />

      {refreshFailed ? <RefreshFailed error={refreshFailed.error} /> : null}

      {groups.isError && !groups.data ? (
        <LoadError
          title="The groups could not be loaded"
          error={groups.error}
          onRetry={() => void groups.refetch()}
        />
      ) : failed ? (
        <LoadError
          title="The registry logins could not be loaded"
          error={failed.error}
          onRetry={() => void failed.refetch()}
        />
      ) : !isPending && registries.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No registry logins yet</EmptyTitle>
            <EmptyDescription>
              {canAdd
                ? "Public images need none. Add one to pull private images from Docker Hub, GitHub, GitLab or your own registry."
                : "Public images need none. Someone who may manage registry logins adds them."}
            </EmptyDescription>
          </EmptyHeader>
          {addButton ? <EmptyContent>{addButton}</EmptyContent> : null}
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Login</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Username
              </TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Group
              </TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Changed
              </TableHead>
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {isPending ? (
              <LoadingRows columns={5} label="Loading registry logins" />
            ) : (
              registries.map((registry) => (
                <RegistryRow
                  key={registry.id}
                  registry={registry}
                  groupName={groupName(registry.group_id)}
                  canManage={can(me, "registry.manage", registry.group_id)}
                  tested={tested[registry.id]}
                  onTested={(result) =>
                    setTested((all) => ({ ...all, [registry.id]: result }))
                  }
                  onEdit={() => setTask({ kind: "edit", registry })}
                  onDelete={() => setTask({ kind: "delete", registry })}
                />
              ))
            )}
          </TableBody>
        </Table>
      )}

      <Dialog
        open={task?.kind === "create" || task?.kind === "edit"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "create" || task?.kind === "edit" ? (
          <RegistryForm
            key={task.kind === "edit" ? task.registry.id : "new"}
            me={me}
            registry={task.kind === "edit" ? task.registry : undefined}
            groups={visible}
            onDone={(changed) => {
              setTask(null)
              // A new password makes the last test say nothing about it.
              if (changed) {
                setTested((all) => {
                  const rest = { ...all }
                  delete rest[changed]

                  return rest
                })
              }
            }}
          />
        ) : null}
      </Dialog>

      <AlertDialog
        open={task?.kind === "delete"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "delete" ? (
          <DeleteRegistry
            registry={task.registry}
            groupName={groupName(task.registry.group_id)}
            onDone={() => setTask(null)}
          />
        ) : null}
      </AlertDialog>
    </>
  )
}

function RegistryRow({
  registry,
  groupName,
  canManage,
  tested,
  onTested,
  onEdit,
  onDelete,
}: {
  registry: Registry
  groupName: string
  canManage: boolean
  tested?: Tested
  onTested: (tested: Tested) => void
  onEdit: () => void
  onDelete: () => void
}) {
  const test = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/registries/{rid}/test", {
          params: { path: { rid: registry.id } },
        })
      ),
    onSuccess: (result) => onTested({ result }),
    onError: (error) => onTested({ error: messageOf(error) }),
  })

  return (
    <TableRow>
      <TableCell className="align-top whitespace-normal">
        <span className="font-medium">{registry.name}</span>
        <p className="font-mono text-xs break-all text-muted-foreground">
          {registry.host}
        </p>
        <p className="text-muted-foreground @xl/page:hidden">
          {registry.username}
        </p>
        <p className="text-muted-foreground @3xl/page:hidden">{groupName}</p>
        {tested ? <TestResult tested={tested} /> : null}
      </TableCell>
      <TableCell className="hidden align-top break-all whitespace-normal @xl/page:table-cell">
        {registry.username}
      </TableCell>
      <TableCell className="hidden align-top text-muted-foreground @3xl/page:table-cell">
        {groupName}
      </TableCell>
      <TableCell
        className="hidden align-top text-muted-foreground @3xl/page:table-cell"
        title={zonedDateTime(registry.updated_at)}
      >
        {timeAgo(registry.updated_at)}
      </TableCell>
      <TableCell className="w-px py-1 align-top">
        {canManage ? (
          <div className="flex justify-end gap-1">
            <Button
              variant="ghost"
              size="sm"
              disabled={test.isPending}
              onClick={() => test.mutate()}
            >
              {test.isPending ? <Spinner data-icon="inline-start" /> : null}
              Test
              <span className="sr-only"> {registry.name}</span>
            </Button>
            <Button variant="ghost" size="sm" onClick={onEdit}>
              Edit
              <span className="sr-only"> {registry.name}</span>
            </Button>
            <Button variant="ghost" size="sm" onClick={onDelete}>
              Remove
              <span className="sr-only"> {registry.name}</span>
            </Button>
          </div>
        ) : null}
      </TableCell>
    </TableRow>
  )
}

function TestResult({ tested }: { tested: Tested }) {
  if ("error" in tested) {
    return (
      <p role="status" className="mt-1 break-words text-destructive">
        Not tested: {tested.error}
      </p>
    )
  }

  const { result } = tested

  return (
    <p
      role="status"
      className={result.works ? "mt-1" : "mt-1 break-words text-destructive"}
    >
      {result.message}{" "}
      <span className="text-muted-foreground">
        Tried from {result.server_name}.
      </span>
    </p>
  )
}

function RegistryForm({
  me,
  registry,
  groups,
  onDone,
}: {
  me: Me
  registry?: Registry
  groups: Group[]
  /** Called with the login's ID when its password changed. */
  onDone: (changed?: string) => void
}) {
  const queryClient = useQueryClient()
  const groupItems = groups
    .filter((group) => can(me, "registry.manage", group.id))
    .map((group) => ({ value: group.id, label: group.name }))
  const [groupId, setGroupId] = useState(
    registry?.group_id ?? groupItems[0]?.value ?? ""
  )
  const [providerId, setProviderId] = useState(
    registry ? providerOf(registry.host).id : PROVIDERS[0].id
  )
  const provider =
    PROVIDERS.find((item) => item.id === providerId) ?? PROVIDERS[0]
  const [name, setName] = useState(registry?.name ?? "")
  const [host, setHost] = useState(registry?.host ?? "")
  const [username, setUsername] = useState(registry?.username ?? "")
  const [password, setPassword] = useState("")
  const [hasTried, setHasTried] = useState(false)

  const hostValue = provider.host ?? host
  const usernameValue = provider.username ?? username
  const problems = {
    name: name.trim() === "" ? "Enter a name, such as GitHub packages." : "",
    host: registry ? "" : hostProblem(hostValue),
    username:
      usernameValue.trim() === "" ? `Enter the ${provider.usernameLabel}.` : "",
    password:
      !registry && password === ""
        ? `Enter the ${provider.passwordLabel.toLowerCase()}.`
        : "",
  }
  const firstProblem = Object.entries(problems).find(
    ([, problem]) => problem !== ""
  )

  function chooseProvider(id: string) {
    const next = PROVIDERS.find((item) => item.id === id) ?? PROVIDERS[0]

    setProviderId(id)

    if (name.trim() === "" || PROVIDERS.some((item) => item.label === name)) {
      setName(next.label)
    }
  }

  const save = useMutation({
    mutationFn: async () => {
      if (registry) {
        return unwrap(
          api.PATCH("/registries/{rid}", {
            params: { path: { rid: registry.id } },
            body: {
              name: name.trim() === registry.name ? undefined : name.trim(),
              username:
                usernameValue.trim() === registry.username
                  ? undefined
                  : usernameValue.trim(),
              password: password === "" ? undefined : password,
            },
          })
        )
      }

      return unwrap(
        api.POST("/groups/{id}/registries", {
          params: { path: { id: groupId } },
          body: {
            name: name.trim(),
            host: hostValue.trim(),
            username: usernameValue.trim(),
            password,
          },
        })
      )
    },
    // The password leaves the page's memory once it was sent, whatever
    // the answer.
    onSettled: () => setPassword(""),
    onSuccess: async (saved) => {
      toast.success(`${saved.name} saved`)
      onDone(password !== "" || !registry ? saved.id : undefined)
      await queryClient.invalidateQueries({ queryKey: ["registries"] })
    },
  })

  function submit(event: FormEvent) {
    event.preventDefault()
    setHasTried(true)

    if (firstProblem) {
      document.getElementById(`registry-${firstProblem[0]}`)?.focus()

      return
    }

    save.mutate()
  }

  const shown = (field: keyof typeof problems) =>
    hasTried ? problems[field] : ""

  return (
    <DialogContent className="max-h-[90dvh] overflow-y-auto">
      <DialogHeader className="pr-10">
        <DialogTitle>
          {registry ? `Edit ${registry.name}` : "Add a registry login"}
        </DialogTitle>
        <DialogDescription>
          {registry
            ? `The login for ${registry.host}. To use another host, remove this login and add one.`
            : "One login per registry and group. Use a token that can only read images."}
        </DialogDescription>
      </DialogHeader>

      <form id="registry-form" onSubmit={submit} noValidate>
        <FieldGroup className="gap-6">
          {save.isError ? (
            <Alert variant="destructive">
              <AlertTitle>The login was not saved</AlertTitle>
              <AlertDescription>{messageOf(save.error)}</AlertDescription>
            </Alert>
          ) : null}

          {registry ? null : (
            <>
              <Field>
                <FieldLabel htmlFor="registry-group">Group</FieldLabel>
                <Select
                  items={groupItems}
                  value={groupId}
                  onValueChange={(value) => setGroupId(value as string)}
                >
                  <SelectTrigger id="registry-group" className="w-full">
                    <SelectValue placeholder="Choose a group" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      {groupItems.map((item) => (
                        <SelectItem key={item.value} value={item.value}>
                          {item.label}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
                <FieldDescription>
                  The servers of this group use the login.
                </FieldDescription>
              </Field>

              <Field>
                <FieldLabel htmlFor="registry-provider">Provider</FieldLabel>
                <Select
                  items={PROVIDERS.map((item) => ({
                    value: item.id,
                    label: item.label,
                  }))}
                  value={providerId}
                  onValueChange={(value) => chooseProvider(value as string)}
                >
                  <SelectTrigger id="registry-provider" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      {PROVIDERS.map((item) => (
                        <SelectItem key={item.id} value={item.id}>
                          {item.label}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
                <FieldDescription>
                  Amazon ECR is not in the list: its logins run out after 12
                  hours.
                </FieldDescription>
              </Field>
            </>
          )}

          <Field data-invalid={shown("name") !== "" || undefined}>
            <FieldLabel htmlFor="registry-name">Name</FieldLabel>
            <Input
              id="registry-name"
              autoComplete="off"
              maxLength={64}
              aria-invalid={shown("name") !== "" || undefined}
              value={name}
              onChange={(event) => setName(event.target.value)}
            />
            <FieldError>{shown("name")}</FieldError>
          </Field>

          {registry ? null : (
            <Field data-invalid={shown("host") !== "" || undefined}>
              <FieldLabel htmlFor="registry-host">Registry</FieldLabel>
              <Input
                id="registry-host"
                autoComplete="off"
                spellCheck={false}
                className="font-mono"
                maxLength={255}
                readOnly={provider.host !== undefined}
                placeholder={provider.hostPlaceholder}
                aria-invalid={shown("host") !== "" || undefined}
                value={hostValue}
                onChange={(event) => setHost(event.target.value)}
              />
              {shown("host") !== "" ? (
                <FieldError>{shown("host")}</FieldError>
              ) : (
                <FieldDescription>
                  {provider.host
                    ? `${provider.label} is always ${provider.host}.`
                    : "The host as it is written in image names, with a port if it has one."}
                </FieldDescription>
              )}
            </Field>
          )}

          <Field data-invalid={shown("username") !== "" || undefined}>
            <FieldLabel htmlFor="registry-username">
              {provider.usernameLabel}
            </FieldLabel>
            <Input
              id="registry-username"
              autoComplete="off"
              spellCheck={false}
              maxLength={255}
              readOnly={provider.username !== undefined}
              aria-invalid={shown("username") !== "" || undefined}
              value={usernameValue}
              onChange={(event) => setUsername(event.target.value)}
            />
            {shown("username") !== "" ? (
              <FieldError>{shown("username")}</FieldError>
            ) : (
              <FieldDescription>{provider.usernameHelp}</FieldDescription>
            )}
          </Field>

          <Field data-invalid={shown("password") !== "" || undefined}>
            <FieldLabel htmlFor="registry-password">
              {provider.passwordLabel}
            </FieldLabel>
            {/* "new-password" keeps password managers from filling in or
                saving the person's own login here. */}
            {provider.isPasswordFile ? (
              <Textarea
                id="registry-password"
                autoComplete="new-password"
                spellCheck={false}
                className="min-h-28 font-mono text-xs"
                maxLength={4096}
                placeholder={registry ? "Unchanged" : undefined}
                aria-invalid={shown("password") !== "" || undefined}
                value={password}
                onChange={(event) => setPassword(event.target.value)}
              />
            ) : (
              <Input
                id="registry-password"
                type="password"
                autoComplete="new-password"
                maxLength={4096}
                placeholder={registry ? "Unchanged" : undefined}
                aria-invalid={shown("password") !== "" || undefined}
                value={password}
                onChange={(event) => setPassword(event.target.value)}
              />
            )}
            {shown("password") !== "" ? (
              <FieldError>{shown("password")}</FieldError>
            ) : (
              <FieldDescription>
                {registry
                  ? "Leave empty to keep the one that is stored."
                  : provider.passwordHelp}
              </FieldDescription>
            )}
          </Field>
        </FieldGroup>
      </form>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={() => onDone()}>
          Cancel
        </Button>
        <Button type="submit" form="registry-form" disabled={save.isPending}>
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {registry ? "Save login" : "Add login"}
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

function DeleteRegistry({
  registry,
  groupName,
  onDone,
}: {
  registry: Registry
  groupName: string
  onDone: () => void
}) {
  const queryClient = useQueryClient()

  const remove = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/registries/{rid}", {
          params: { path: { rid: registry.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(`${registry.name} removed`)
      onDone()
      await queryClient.invalidateQueries({ queryKey: ["registries"] })
    },
    onError: (error) => {
      toast.error(`${registry.name} was not removed`, {
        description: messageOf(error),
      })
      onDone()
    },
  })

  return (
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>Remove {registry.name}?</AlertDialogTitle>
        <AlertDialogDescription>
          From then on, the servers of {groupName || "its group"} pull from{" "}
          {registry.host} without a login: pulls of private images from there
          fail, and so do new containers and Compose deploys that need them.
          Images already on the servers stay.
        </AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel>Keep it</AlertDialogCancel>
        <AlertDialogAction
          variant="destructive"
          disabled={remove.isPending}
          onClick={() => remove.mutate()}
        >
          Remove login
        </AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  )
}
