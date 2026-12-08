import { useState } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { toast } from "sonner"

import {
  api,
  messageOf,
  unwrap,
  type Access,
  type Group,
  type Permission,
  type Role,
  type User,
} from "@/api/client"
import {
  groupsQuery,
  meQuery,
  permissionsQuery,
  rolesQuery,
  userAccessQuery,
} from "@/api/queries"
import { LoadError } from "@/components/states"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Field, FieldLabel } from "@/components/ui/field"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectLabel,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { ALL_GROUPS, ScopeSelect } from "@/features/scope-select"
import { fingerprint, keyOf } from "@/lib/access"

type RoleRow = Access["roles"][number]
type GrantRow = Access["permissions"][number]

/**
 * What a user may do: the roles they have and the permissions given to
 * them directly, each for all groups or for one. Nothing is saved until
 * "Save access" is pressed, so a half-finished change never takes effect.
 */
export function AccessEditor({ user }: { user: User }) {
  const access = useQuery(userAccessQuery(user.id))
  const roles = useQuery(rolesQuery)
  const groups = useQuery(groupsQuery)
  const permissions = useQuery(permissionsQuery)

  const failed =
    access.error ?? roles.error ?? groups.error ?? permissions.error

  if (failed) {
    return (
      <LoadError
        title="The access could not be loaded"
        error={failed}
        onRetry={() => {
          void access.refetch()
          void roles.refetch()
          void groups.refetch()
          void permissions.refetch()
        }}
      />
    )
  }

  if (!access.data || !roles.data || !groups.data || !permissions.data) {
    return (
      <div className="flex flex-col gap-3" role="status">
        <span className="sr-only">Loading the access</span>
        <Skeleton className="h-10 w-full" />
        <Skeleton className="h-10 w-full" />
        <Skeleton className="h-10 w-2/3" />
      </div>
    )
  }

  return (
    <Editor
      // A fresh editor after every save, so it starts from what is stored.
      key={fingerprint(access.data)}
      user={user}
      stored={access.data}
      roles={roles.data}
      groups={groups.data}
      catalog={permissions.data}
    />
  )
}

function Editor({
  user,
  stored,
  roles,
  groups,
  catalog,
}: {
  user: User
  stored: Access
  roles: Role[]
  groups: Group[]
  catalog: Permission[]
}) {
  const queryClient = useQueryClient()
  const [roleRows, setRoleRows] = useState<RoleRow[]>(stored.roles)
  const [grantRows, setGrantRows] = useState<GrantRow[]>(stored.permissions)

  const draft: Access = { roles: roleRows, permissions: grantRows }
  const isDirty = fingerprint(draft) !== fingerprint(stored)

  const groupName = (groupId: string | undefined) =>
    groupId === undefined
      ? "All groups"
      : (groups.find((group) => group.id === groupId)?.name ??
        "A group that was deleted")

  const save = useMutation({
    mutationFn: () =>
      unwrap(
        api.PUT("/users/{id}/access", {
          params: { path: { id: user.id } },
          body: draft,
        })
      ),
    onSuccess: async (saved) => {
      toast.success(`Access of ${user.name} saved`)
      queryClient.setQueryData(userAccessQuery(user.id).queryKey, saved)
      // The signed-in user's own menu and buttons depend on their access.
      await queryClient.invalidateQueries({ queryKey: meQuery.queryKey })
    },
  })

  return (
    <div className="flex flex-col gap-8">
      {user.is_superadmin ? (
        <Alert>
          <AlertTitle>{user.name} is a superadmin</AlertTitle>
          <AlertDescription>
            Superadmins may do everything, in every group. The roles and
            permissions below only start to matter if that is taken away.
          </AlertDescription>
        </Alert>
      ) : null}

      {save.isError ? (
        <Alert variant="destructive">
          <AlertTitle>The access was not saved</AlertTitle>
          <AlertDescription>{messageOf(save.error)}</AlertDescription>
        </Alert>
      ) : null}

      <section aria-labelledby="roles-heading" className="flex flex-col gap-3">
        <div>
          <h3
            id="roles-heading"
            className="font-heading text-base font-semibold"
          >
            Roles
          </h3>
          <p className="text-sm text-muted-foreground">
            A role gives everything in it. What is in a role is set on the{" "}
            <Link
              to="/roles"
              className="text-foreground underline underline-offset-4"
            >
              roles page
            </Link>
            .
          </p>
        </div>

        <Rows
          caption="Roles of this user"
          what="Role"
          empty="No roles. Add one below, or give single permissions further down."
          rows={roleRows.map((row) => ({
            key: keyOf(row.role_id, row.group_id),
            label:
              roles.find((role) => role.id === row.role_id)?.name ??
              "A role that was deleted",
            where: groupName(row.group_id),
          }))}
          onRemove={(key) =>
            setRoleRows((rows) =>
              rows.filter((row) => keyOf(row.role_id, row.group_id) !== key)
            )
          }
        />

        {roles.length === 0 ? (
          <p className="text-sm text-muted-foreground">
            There are no roles yet.{" "}
            <Link
              to="/roles/new"
              className="text-foreground underline underline-offset-4"
            >
              Add the first role
            </Link>
            .
          </p>
        ) : (
          <AddRow
            idPrefix="add-role"
            whatLabel="Role"
            placeholder="Choose a role"
            buttonLabel="Add role"
            groups={groups}
            options={[
              {
                heading: "",
                items: roles.map((role) => ({
                  value: role.id,
                  label: role.name,
                })),
              },
            ]}
            isTaken={(what, groupId) =>
              roleRows.some(
                (row) =>
                  keyOf(row.role_id, row.group_id) === keyOf(what, groupId)
              )
            }
            onAdd={(what, groupId) =>
              setRoleRows((rows) => [
                ...rows,
                { role_id: what, group_id: groupId },
              ])
            }
          />
        )}
      </section>

      <section aria-labelledby="grants-heading" className="flex flex-col gap-3">
        <div>
          <h3
            id="grants-heading"
            className="font-heading text-base font-semibold"
          >
            Single permissions
          </h3>
          <p className="text-sm text-muted-foreground">
            For the one thing a role does not cover. They only add to the roles,
            they never take anything away.
          </p>
        </div>

        <Rows
          caption="Single permissions of this user"
          what="Permission"
          empty="No single permissions."
          rows={grantRows.map((row) => ({
            key: keyOf(row.permission, row.group_id),
            label:
              catalog.find((permission) => permission.name === row.permission)
                ?.description ?? row.permission,
            detail: row.permission,
            where: groupName(row.group_id),
          }))}
          onRemove={(key) =>
            setGrantRows((rows) =>
              rows.filter((row) => keyOf(row.permission, row.group_id) !== key)
            )
          }
        />

        <AddRow
          idPrefix="add-permission"
          whatLabel="Permission"
          placeholder="Choose a permission"
          buttonLabel="Add permission"
          groups={groups}
          options={[
            ...new Set(catalog.map((permission) => permission.area)),
          ].map((area) => ({
            heading: area,
            items: catalog
              .filter((permission) => permission.area === area)
              .map((permission) => ({
                value: permission.name,
                label: permission.description,
              })),
          }))}
          isTaken={(what, groupId) =>
            grantRows.some(
              (row) =>
                keyOf(row.permission, row.group_id) === keyOf(what, groupId)
            )
          }
          onAdd={(what, groupId) =>
            setGrantRows((rows) => [
              ...rows,
              { permission: what, group_id: groupId },
            ])
          }
        />
      </section>

      <div className="flex flex-wrap items-center gap-3 border-t pt-6">
        <Button
          disabled={!isDirty || save.isPending}
          onClick={() => save.mutate()}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          Save access
        </Button>
        <Button
          variant="outline"
          disabled={!isDirty || save.isPending}
          onClick={() => {
            setRoleRows(stored.roles)
            setGrantRows(stored.permissions)
          }}
        >
          Discard changes
        </Button>
        <p className="text-sm text-muted-foreground" role="status">
          {isDirty ? "Changes are not saved yet." : "Everything is saved."}
        </p>
      </div>
    </div>
  )
}

type Row = { key: string; label: string; detail?: string; where: string }

function Rows({
  caption,
  what,
  empty,
  rows,
  onRemove,
}: {
  caption: string
  what: string
  empty: string
  rows: Row[]
  onRemove: (key: string) => void
}) {
  if (rows.length === 0) {
    return (
      <p className="border px-4 py-3 text-sm text-muted-foreground">{empty}</p>
    )
  }

  return (
    <Table aria-label={caption}>
      <TableHeader>
        <TableRow>
          <TableHead>{what}</TableHead>
          <TableHead>Where</TableHead>
          <TableHead>
            <span className="sr-only">Actions</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((row) => (
          <TableRow key={row.key}>
            <TableCell className="whitespace-normal">
              <span className="font-medium">{row.label}</span>
              {row.detail ? (
                <span className="block font-mono text-xs text-muted-foreground">
                  {row.detail}
                </span>
              ) : null}
            </TableCell>
            <TableCell className="text-muted-foreground">{row.where}</TableCell>
            <TableCell className="w-px py-1">
              <Button
                variant="ghost"
                size="sm"

                onClick={() => onRemove(row.key)}
              >
                Remove
                <span className="sr-only">
                  {" "}
                  {row.label}, {row.where}
                </span>
              </Button>
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

type Options = { heading: string; items: { value: string; label: string }[] }[]

/** The line under a list that adds one more entry: what, where, and a button. */
function AddRow({
  idPrefix,
  whatLabel,
  placeholder,
  buttonLabel,
  groups,
  options,
  isTaken,
  onAdd,
}: {
  idPrefix: string
  whatLabel: string
  placeholder: string
  buttonLabel: string
  groups: Group[]
  options: Options
  isTaken: (what: string, groupId: string | undefined) => boolean
  onAdd: (what: string, groupId: string | undefined) => void
}) {
  const [what, setWhat] = useState<string | null>(null)
  const [scope, setScope] = useState(ALL_GROUPS)

  const groupId = scope === ALL_GROUPS ? undefined : scope
  const isDuplicate = what !== null && isTaken(what, groupId)

  return (
    <div className="grid items-end gap-x-6 gap-y-3 sm:grid-cols-[minmax(0,2fr)_minmax(0,1fr)_auto]">
      <Field className="gap-1">
        <FieldLabel htmlFor={`${idPrefix}-what`}>{whatLabel}</FieldLabel>
        <Select
          items={options.flatMap((group) => group.items)}
          value={what}
          onValueChange={(next) => setWhat(next as string)}
        >
          <SelectTrigger id={`${idPrefix}-what`} className="w-full">
            <SelectValue placeholder={placeholder} />
          </SelectTrigger>
          {/* Wider than the field when an option needs it, so nothing is cut off. */}
          <SelectContent className="w-max max-w-[calc(100vw-2rem)] min-w-(--anchor-width)">
            {options.map((group) => (
              <SelectGroup key={group.heading}>
                {group.heading ? (
                  <SelectLabel>{group.heading}</SelectLabel>
                ) : null}
                {group.items.map((item) => (
                  <SelectItem key={item.value} value={item.value}>
                    {item.label}
                  </SelectItem>
                ))}
              </SelectGroup>
            ))}
          </SelectContent>
        </Select>
      </Field>

      <Field className="gap-1">
        <FieldLabel htmlFor={`${idPrefix}-where`}>Where</FieldLabel>
        <ScopeSelect
          id={`${idPrefix}-where`}
          groups={groups}
          value={scope}
          onChange={setScope}
        />
      </Field>

      <Button
        variant="outline"
        disabled={what === null || isDuplicate}
        onClick={() => {
          if (what !== null) {
            onAdd(what, groupId)
            setWhat(null)
          }
        }}
      >
        {buttonLabel}
      </Button>

      {isDuplicate ? (
        <p
          className="text-sm text-muted-foreground sm:col-span-3"
          role="status"
        >
          The user already has this, for the same groups.
        </p>
      ) : null}
    </div>
  )
}
