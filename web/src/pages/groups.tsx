import { useState, type FormEvent } from "react"
import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { RiAddLine } from "@remixicon/react"
import { toast } from "sonner"

import { api, messageOf, unwrap, type Group } from "@/api/client"
import { groupsQuery, meQuery, serversQuery } from "@/api/queries"
import { NotAllowed, SUPERADMIN_ONLY } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows } from "@/components/states"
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
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { usePageTitle } from "@/lib/use-page-title"

/** What the page is doing with a group right now. */
type Task =
  | { kind: "create" }
  | { kind: "edit"; group: Group }
  | { kind: "delete"; group: Group }

/**
 * Server groups. A group is the unit access is given for: a role or a
 * permission applies to every group or to one of them.
 */
export function GroupsPage() {
  usePageTitle("Groups")

  const { data: me } = useSuspenseQuery(meQuery)
  const [task, setTask] = useState<Task | null>(null)

  if (!me.user.is_superadmin) {
    return (
      <>
        <PageHeader title="Groups" />
        <NotAllowed>{SUPERADMIN_ONLY}</NotAllowed>
      </>
    )
  }

  return (
    <>
      <GroupsList onTask={setTask} />

      {/* Each dialog is mounted only while open, so it starts from clean fields. */}
      <Dialog
        open={task?.kind === "create" || task?.kind === "edit"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "create" ? (
          <GroupForm onDone={() => setTask(null)} />
        ) : null}
        {task?.kind === "edit" ? (
          <GroupForm group={task.group} onDone={() => setTask(null)} />
        ) : null}
      </Dialog>

      <AlertDialog
        open={task?.kind === "delete"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "delete" ? (
          <DeleteGroup group={task.group} onDone={() => setTask(null)} />
        ) : null}
      </AlertDialog>
    </>
  )
}

function GroupsList({ onTask }: { onTask: (task: Task) => void }) {
  const groups = useQuery(groupsQuery)
  const servers = useQuery(serversQuery)

  const list = groups.data ?? []
  const serverCount = (groupId: string) =>
    (servers.data ?? []).filter((server) => server.group_id === groupId).length

  const addButton = (
    <Button onClick={() => onTask({ kind: "create" })}>
      <RiAddLine data-icon="inline-start" />
      Add group
    </Button>
  )

  return (
    <>
      <PageHeader
        title="Groups"
        description="Servers are sorted into groups. Roles and permissions are given for all groups or for one."
        actions={list.length > 0 ? addButton : undefined}
      />

      {groups.isError ? (
        <LoadError
          title="The groups could not be loaded"
          error={groups.error}
          onRetry={() => void groups.refetch()}
        />
      ) : groups.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No groups yet</EmptyTitle>
            <EmptyDescription>
              Every server belongs to a group, so the first server needs one. A
              common start is one group per environment, such as production and
              staging.
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>{addButton}</EmptyContent>
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Description
              </TableHead>
              <TableHead>Servers</TableHead>
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {groups.isPending ? (
              <LoadingRows columns={4} label="Loading groups" />
            ) : (
              list.map((group) => (
                <TableRow key={group.id}>
                  <TableCell className="font-medium">{group.name}</TableCell>
                  <TableCell className="hidden whitespace-normal text-muted-foreground @xl/page:table-cell">
                    {group.description}
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    {servers.isSuccess ? serverCount(group.id) : ""}
                  </TableCell>
                  <TableCell className="w-px py-1">
                    <div className="flex justify-end gap-1">
                      <Button
                        variant="ghost"
                        size="sm"

                        onClick={() => onTask({ kind: "edit", group })}
                      >
                        Edit<span className="sr-only"> {group.name}</span>
                      </Button>
                      <Button
                        variant="ghost"
                        size="sm"

                        onClick={() => onTask({ kind: "delete", group })}
                      >
                        Delete<span className="sr-only"> {group.name}</span>
                      </Button>
                    </div>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      )}
    </>
  )
}

/** Creates a group, or changes one when `group` is given. */
function GroupForm({ group, onDone }: { group?: Group; onDone: () => void }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState(group?.name ?? "")
  const [description, setDescription] = useState(group?.description ?? "")

  const save = useMutation({
    mutationFn: () => {
      const body = { name: name.trim(), description: description.trim() }

      return group
        ? unwrap(
            api.PATCH("/groups/{id}", {
              params: { path: { id: group.id } },
              body,
            })
          )
        : unwrap(api.POST("/groups", { body }))
    },
    onSuccess: async (saved) => {
      toast.success(group ? `${saved.name} saved` : `${saved.name} created`)
      await queryClient.invalidateQueries({ queryKey: groupsQuery.queryKey })
      onDone()
    },
  })

  function submit(event: FormEvent) {
    event.preventDefault()

    if (name.trim()) {
      save.mutate()
    }
  }

  return (
    <DialogContent>
      <DialogHeader className="pr-10">
        <DialogTitle>{group ? "Edit group" : "Add a group"}</DialogTitle>
        <DialogDescription>
          {group
            ? "Renaming a group changes nothing about who may use it."
            : "A new group is empty. Nobody but superadmins can see it until access is given."}
        </DialogDescription>
      </DialogHeader>

      <form id="group-form" onSubmit={submit} noValidate>
        <FieldGroup className="gap-6">
          {save.isError ? (
            <Alert variant="destructive">
              <AlertTitle>The group was not saved</AlertTitle>
              <AlertDescription>{messageOf(save.error)}</AlertDescription>
            </Alert>
          ) : null}

          <Field>
            <FieldLabel htmlFor="group-name">Name</FieldLabel>
            <Input
              id="group-name"
              autoFocus
              autoComplete="off"
              maxLength={100}
              placeholder="production"
              value={name}
              onChange={(event) => setName(event.target.value)}
            />
          </Field>

          <Field>
            <FieldLabel htmlFor="group-description">Description</FieldLabel>
            <Input
              id="group-description"
              autoComplete="off"
              maxLength={500}
              value={description}
              onChange={(event) => setDescription(event.target.value)}
            />
            <FieldDescription>
              Optional. What the servers in it are for.
            </FieldDescription>
          </Field>
        </FieldGroup>
      </form>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onDone}>
          Cancel
        </Button>
        <Button
          type="submit"
          form="group-form"
          disabled={save.isPending || !name.trim()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {group ? "Save group" : "Add group"}
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

function DeleteGroup({ group, onDone }: { group: Group; onDone: () => void }) {
  const queryClient = useQueryClient()

  const remove = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/groups/{id}", { params: { path: { id: group.id } } })
      ),
    onSuccess: async () => {
      toast.success(`${group.name} deleted`)
      await queryClient.invalidateQueries({ queryKey: groupsQuery.queryKey })
      onDone()
    },
    onError: (error) => {
      toast.error(`${group.name} was not deleted`, {
        description: messageOf(error),
      })
      onDone()
    },
  })

  return (
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>Delete {group.name}?</AlertDialogTitle>
        <AlertDialogDescription>
          Every role and permission that was given for this group is removed
          with it, and so are its registry logins. A group that still has
          servers cannot be deleted. This cannot be undone.
        </AlertDialogDescription>
      </AlertDialogHeader>
      <AlertDialogFooter>
        <AlertDialogCancel>Keep it</AlertDialogCancel>
        <AlertDialogAction
          variant="destructive"
          disabled={remove.isPending}
          onClick={() => remove.mutate()}
        >
          Delete group
        </AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  )
}
