import { useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { RiAddLine } from "@remixicon/react"

import { meQuery, permissionsQuery, rolesQuery } from "@/api/queries"
import { NotAllowed, SUPERADMIN_ONLY } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows } from "@/components/states"
import { buttonVariants } from "@/components/ui/button"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { usePageTitle } from "@/lib/use-page-title"

/** Roles: named sets of permissions that are given to users. */
export function RolesPage() {
  usePageTitle("Roles")

  const { data: me } = useSuspenseQuery(meQuery)

  if (!me.user.is_superadmin) {
    return (
      <>
        <PageHeader title="Roles" />
        <NotAllowed>{SUPERADMIN_ONLY}</NotAllowed>
      </>
    )
  }

  return <RolesList />
}

function RolesList() {
  const roles = useQuery(rolesQuery)
  const permissions = useQuery(permissionsQuery)

  const list = roles.data ?? []
  const total = permissions.data?.length

  const addLink = (
    <Link to="/roles/new" className={buttonVariants()}>
      <RiAddLine data-icon="inline-start" />
      Add role
    </Link>
  )

  return (
    <>
      <PageHeader
        title="Roles"
        description="A role is a set of permissions with a name. Users get roles, for all groups or for one."
        actions={list.length > 0 ? addLink : undefined}
      />

      {roles.isError ? (
        <LoadError
          title="The roles could not be loaded"
          error={roles.error}
          onRetry={() => void roles.refetch()}
        />
      ) : roles.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No roles</EmptyTitle>
            <EmptyDescription>
              Without roles, access can only be given one permission at a time.
              A role such as "Operator" saves that work.
            </EmptyDescription>
          </EmptyHeader>
          <EmptyContent>{addLink}</EmptyContent>
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Description
              </TableHead>
              <TableHead>Permissions</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {roles.isPending ? (
              <LoadingRows columns={3} label="Loading roles" />
            ) : (
              list.map((role) => (
                <TableRow key={role.id}>
                  <TableCell className="font-medium">
                    <Link
                      to="/roles/$roleId"
                      params={{ roleId: role.id }}
                      className="inline-flex items-center underline-offset-4 hover:underline max-sm:min-h-11"
                    >
                      {role.name}
                    </Link>
                  </TableCell>
                  <TableCell className="hidden whitespace-normal text-muted-foreground @xl/page:table-cell">
                    {role.description}
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    {total === undefined
                      ? role.permissions.length
                      : `${role.permissions.length} of ${total}`}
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
