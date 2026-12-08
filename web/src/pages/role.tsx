import { useState, type FormEvent } from "react"
import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import { toast } from "sonner"

import {
  api,
  isStatus,
  messageOf,
  unwrap,
  type Permission,
  type Role,
} from "@/api/client"
import { meQuery, permissionsQuery, rolesQuery } from "@/api/queries"
import { NotAllowed, SUPERADMIN_ONLY } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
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
  AlertDialogTrigger,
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
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { usePageTitle } from "@/lib/use-page-title"

/** One role: its name and the permissions in it. `roleId` is absent for a new role. */
export function RolePage({ roleId }: { roleId?: string }) {
  const { data: me } = useSuspenseQuery(meQuery)
  const roles = useQuery(rolesQuery)
  const permissions = useQuery(permissionsQuery)

  const role = roleId
    ? roles.data?.find((candidate) => candidate.id === roleId)
    : undefined
  const title = roleId ? (role?.name ?? "Role") : "New role"

  usePageTitle(title)

  const crumbs = (
    <Breadcrumb className="mb-4">
      <BreadcrumbList>
        <BreadcrumbItem>
          <BreadcrumbLink render={<Link to="/roles" />}>Roles</BreadcrumbLink>
        </BreadcrumbItem>
        <BreadcrumbSeparator />
        <BreadcrumbItem>
          <BreadcrumbPage>{title}</BreadcrumbPage>
        </BreadcrumbItem>
      </BreadcrumbList>
    </Breadcrumb>
  )

  if (!me.user.is_superadmin) {
    return (
      <>
        <PageHeader title={title} />
        <NotAllowed>{SUPERADMIN_ONLY}</NotAllowed>
      </>
    )
  }

  if (roles.isPending || permissions.isPending) {
    return (
      <>
        {crumbs}
        <div className="flex flex-col gap-4" role="status">
          <span className="sr-only">Loading the role</span>
          <Skeleton className="h-8 w-64" />
          <Skeleton className="h-10 w-full max-w-md" />
          <Skeleton className="h-64 w-full" />
        </div>
      </>
    )
  }

  const failed = roles.error ?? permissions.error
  if (failed) {
    return (
      <>
        {crumbs}
        <LoadError
          title="The role could not be loaded"
          error={failed}
          onRetry={() => {
            void roles.refetch()
            void permissions.refetch()
          }}
        />
      </>
    )
  }

  if (roleId && !role) {
    return (
      <>
        {crumbs}
        <LoadError title="There is no such role" error={new Error("missing")} />
      </>
    )
  }

  return (
    <>
      {crumbs}
      <PageHeader
        title={title}
        description={
          role?.is_starter
            ? "One of the roles Kaze starts with. It can be changed like any other."
            : undefined
        }
      />
      {/* The key gives a fresh form when another role is opened. */}
      <RoleForm
        key={role?.id ?? "new"}
        role={role}
        catalog={permissions.data ?? []}
      />
    </>
  )
}

function RoleForm({ role, catalog }: { role?: Role; catalog: Permission[] }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const [name, setName] = useState(role?.name ?? "")
  const [description, setDescription] = useState(role?.description ?? "")
  const [chosen, setChosen] = useState<Set<string>>(
    () => new Set(role?.permissions ?? [])
  )

  // The catalog comes sorted by area; the areas keep that order.
  const areas = [...new Set(catalog.map((permission) => permission.area))]

  function toggle(permission: string, isOn: boolean) {
    setChosen((current) => {
      const next = new Set(current)

      if (isOn) {
        next.add(permission)
      } else {
        next.delete(permission)
      }

      return next
    })
  }

  function toggleArea(area: string, isOn: boolean) {
    setChosen((current) => {
      const next = new Set(current)

      for (const permission of catalog) {
        if (permission.area !== area) {
          continue
        }

        if (isOn) {
          next.add(permission.name)
        } else {
          next.delete(permission.name)
        }
      }

      return next
    })
  }

  const save = useMutation({
    mutationFn: () => {
      const body = {
        name: name.trim(),
        description: description.trim(),
        // In the catalog's order, so the same choice always saves the same list.
        permissions: catalog
          .map((permission) => permission.name)
          .filter((p) => chosen.has(p)),
      }

      return role
        ? unwrap(
            api.PATCH("/roles/{id}", {
              params: { path: { id: role.id } },
              body,
            })
          )
        : unwrap(api.POST("/roles", { body }))
    },
    onSuccess: async (saved) => {
      toast.success(role ? `${saved.name} saved` : `${saved.name} created`)
      await queryClient.invalidateQueries({ queryKey: rolesQuery.queryKey })
      await navigate({ to: "/roles" })
    },
  })

  function submit(event: FormEvent) {
    event.preventDefault()

    if (name.trim()) {
      save.mutate()
    }
  }

  return (
    <form onSubmit={submit} noValidate>
      <FieldGroup className="gap-8">
        {save.isError ? (
          <Alert variant="destructive">
            <AlertTitle>The role was not saved</AlertTitle>
            <AlertDescription>
              {isStatus(save.error, 409)
                ? "Another role already has this name."
                : messageOf(save.error)}
            </AlertDescription>
          </Alert>
        ) : null}

        <div className="grid gap-6 sm:grid-cols-2">
          <Field>
            <FieldLabel htmlFor="role-name">Name</FieldLabel>
            <Input
              id="role-name"
              autoComplete="off"
              maxLength={100}
              placeholder="Operator"
              value={name}
              onChange={(event) => setName(event.target.value)}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="role-description">Description</FieldLabel>
            <Input
              id="role-description"
              autoComplete="off"
              maxLength={500}
              value={description}
              onChange={(event) => setDescription(event.target.value)}
            />
          </Field>
        </div>

        <div className="flex flex-col gap-2">
          <h2 className="font-heading text-lg font-semibold">Permissions</h2>
          <p className="text-sm text-muted-foreground" role="status">
            {chosen.size} of {catalog.length} chosen. A user with this role may
            do exactly these things, in the groups the role is given for.
          </p>
        </div>

        <div className="grid gap-x-10 gap-y-8 lg:grid-cols-2">
          {areas.map((area) => {
            const inArea = catalog.filter(
              (permission) => permission.area === area
            )
            const chosenInArea = inArea.filter((permission) =>
              chosen.has(permission.name)
            ).length
            const areaId = `area-${area.replace(/\W+/g, "-").toLowerCase()}`

            return (
              <FieldSet key={area} className="gap-3">
                <div className="flex items-center justify-between gap-4 border-b pb-2">
                  <FieldLegend className="mb-0 font-heading text-base font-semibold normal-case">
                    {area}
                  </FieldLegend>
                  <Field orientation="horizontal" className="w-auto">
                    <Checkbox
                      id={areaId}
                      checked={chosenInArea === inArea.length}
                      indeterminate={
                        chosenInArea > 0 && chosenInArea < inArea.length
                      }
                      onCheckedChange={(checked) =>
                        toggleArea(area, checked === true)
                      }
                    />
                    <FieldLabel
                      htmlFor={areaId}
                      className="font-normal tracking-normal text-muted-foreground normal-case"
                    >
                      All of {area}
                    </FieldLabel>
                  </Field>
                </div>
                {inArea.map((permission) => {
                  const id = `permission-${permission.name}`

                  return (
                    <Field key={permission.name} orientation="horizontal">
                      <Checkbox
                        id={id}
                        checked={chosen.has(permission.name)}
                        onCheckedChange={(checked) =>
                          toggle(permission.name, checked === true)
                        }
                      />
                      <FieldContent className="gap-0.5">
                        <FieldLabel
                          htmlFor={id}
                          className="font-normal tracking-normal normal-case"
                        >
                          {permission.description}
                        </FieldLabel>
                        <FieldDescription className="font-mono text-xs">
                          {permission.name}
                        </FieldDescription>
                      </FieldContent>
                    </Field>
                  )
                })}
              </FieldSet>
            )
          })}
        </div>

        <div className="flex flex-wrap items-center gap-3 border-t pt-6">
          <Button type="submit" disabled={save.isPending || !name.trim()}>
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            {role ? "Save role" : "Add role"}
          </Button>
          <Link to="/roles" className={buttonVariants({ variant: "outline" })}>
            Cancel
          </Link>
          {role ? <DeleteRole role={role} /> : null}
        </div>
      </FieldGroup>
    </form>
  )
}

function DeleteRole({ role }: { role: Role }) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()

  const remove = useMutation({
    mutationFn: () =>
      unwrap(api.DELETE("/roles/{id}", { params: { path: { id: role.id } } })),
    onSuccess: async () => {
      toast.success(`${role.name} deleted`)
      await queryClient.invalidateQueries({ queryKey: rolesQuery.queryKey })
      await navigate({ to: "/roles" })
    },
    onError: (error) => {
      toast.error(`${role.name} was not deleted`, {
        description: messageOf(error),
      })
    },
  })

  return (
    <AlertDialog>
      <AlertDialogTrigger
        render={
          <Button
            type="button"
            variant="destructive"
            className="sm:ml-auto"
            disabled={remove.isPending}
          />
        }
      >
        Delete role
      </AlertDialogTrigger>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Delete {role.name}?</AlertDialogTitle>
          <AlertDialogDescription>
            Every user who has this role loses what it allowed, at once.
            Permissions they were given directly stay. This cannot be undone.
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>Keep it</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            onClick={() => remove.mutate()}
          >
            Delete role
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
