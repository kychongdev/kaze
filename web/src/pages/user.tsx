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
  type SetupLink,
  type User,
} from "@/api/client"
import { meQuery, userQuery, usersQuery } from "@/api/queries"
import { NotAllowed, SUPERADMIN_ONLY } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError } from "@/components/states"
import { userState } from "@/components/user-state"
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
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog } from "@/components/ui/dialog"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { AccessEditor } from "@/features/access-editor"
import { SetupLinkResult } from "@/features/setup-link"
import { dateTime } from "@/lib/format"
import { usePageTitle } from "@/lib/use-page-title"

/** One user: their account, and what they may do. */
export function UserPage({ userId }: { userId: string }) {
  const { data: me } = useSuspenseQuery(meQuery)
  const user = useQuery({
    ...userQuery(userId),
    enabled: me.user.is_superadmin,
  })

  const title = user.data?.name ?? "User"

  usePageTitle(title)

  const crumbs = (
    <Breadcrumb className="mb-4">
      <BreadcrumbList>
        <BreadcrumbItem>
          <BreadcrumbLink render={<Link to="/users" />}>Users</BreadcrumbLink>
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
        <PageHeader title="User" />
        <NotAllowed>{SUPERADMIN_ONLY}</NotAllowed>
      </>
    )
  }

  if (user.isPending) {
    return (
      <>
        {crumbs}
        <div className="flex flex-col gap-4" role="status">
          <span className="sr-only">Loading the user</span>
          <Skeleton className="h-8 w-64" />
          <Skeleton className="h-4 w-80 max-w-full" />
          <Skeleton className="h-40 w-full" />
        </div>
      </>
    )
  }

  if (user.isError) {
    const isGone = isStatus(user.error, 404)

    return (
      <>
        {crumbs}
        <LoadError
          title={
            isGone ? "There is no such user" : "The user could not be loaded"
          }
          error={user.error}
          onRetry={isGone ? undefined : () => void user.refetch()}
        />
      </>
    )
  }

  const isMe = user.data.id === me.user.id

  return (
    <>
      {crumbs}
      <PageHeader
        title={user.data.name}
        description={`${user.data.email} · ${userState(user.data)} · added ${dateTime(user.data.created_at)}`}
      />

      <div className="flex flex-col gap-12">
        <section
          aria-labelledby="account-heading"
          className="flex flex-col gap-6"
        >
          <h2
            id="account-heading"
            className="font-heading text-lg font-semibold"
          >
            Account
          </h2>
          {/* The key gives a fresh form once a change is saved. */}
          <AccountForm
            key={`${user.data.name}/${user.data.is_superadmin}`}
            user={user.data}
            isMe={isMe}
          />
          <AccountActions user={user.data} isMe={isMe} />
        </section>

        <section
          aria-labelledby="access-heading"
          className="flex flex-col gap-6"
        >
          <h2
            id="access-heading"
            className="font-heading text-lg font-semibold"
          >
            Access
          </h2>
          <AccessEditor user={user.data} />
        </section>
      </div>
    </>
  )
}

/** Keeps every list that shows this user in step after a change. */
function useRefreshUser(userId: string) {
  const queryClient = useQueryClient()

  return async (saved?: User) => {
    if (saved) {
      queryClient.setQueryData(userQuery(userId).queryKey, saved)
    }

    await queryClient.invalidateQueries({
      queryKey: usersQuery.queryKey,
      exact: true,
    })
    await queryClient.invalidateQueries({ queryKey: meQuery.queryKey })
  }
}

function AccountForm({ user, isMe }: { user: User; isMe: boolean }) {
  const refresh = useRefreshUser(user.id)
  const [name, setName] = useState(user.name)
  const [isSuperadmin, setIsSuperadmin] = useState(user.is_superadmin)

  const isDirty =
    name.trim() !== user.name || isSuperadmin !== user.is_superadmin

  const save = useMutation({
    mutationFn: () =>
      unwrap(
        api.PATCH("/users/{id}", {
          params: { path: { id: user.id } },
          body: { name: name.trim(), is_superadmin: isSuperadmin },
        })
      ),
    onSuccess: async (saved) => {
      toast.success(`${saved.name} saved`)
      await refresh(saved)
    },
  })

  function submit(event: FormEvent) {
    event.preventDefault()

    if (isDirty && name.trim()) {
      save.mutate()
    }
  }

  return (
    <form onSubmit={submit} noValidate className="max-w-xl">
      <FieldGroup className="gap-6">
        {save.isError ? (
          <Alert variant="destructive">
            <AlertTitle>The account was not saved</AlertTitle>
            <AlertDescription>{messageOf(save.error)}</AlertDescription>
          </Alert>
        ) : null}

        <Field>
          <FieldLabel htmlFor="account-name">Name</FieldLabel>
          <Input
            id="account-name"
            autoComplete="off"
            maxLength={200}
            value={name}
            onChange={(event) => setName(event.target.value)}
          />
        </Field>

        <Field orientation="horizontal" data-disabled={isMe || undefined}>
          <Checkbox
            id="account-superadmin"
            checked={isSuperadmin}
            disabled={isMe}
            onCheckedChange={(checked) => setIsSuperadmin(checked === true)}
          />
          <FieldContent className="gap-0.5">
            <FieldLabel
              htmlFor="account-superadmin"
              className="font-normal tracking-normal normal-case"
            >
              Superadmin
            </FieldLabel>
            <FieldDescription>
              {isMe
                ? "This is your own account. Another superadmin has to take this away, so that you cannot lock yourself out by accident."
                : "May do everything in every group, including managing users, roles and groups."}
            </FieldDescription>
          </FieldContent>
        </Field>

        <div>
          <Button
            type="submit"
            disabled={!isDirty || !name.trim() || save.isPending}
          >
            {save.isPending ? <Spinner data-icon="inline-start" /> : null}
            Save account
          </Button>
        </div>
      </FieldGroup>
    </form>
  )
}

function AccountActions({ user, isMe }: { user: User; isMe: boolean }) {
  const refresh = useRefreshUser(user.id)
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  const [link, setLink] = useState<SetupLink | null>(null)

  const newLink = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/users/{id}/setup-link", {
          params: { path: { id: user.id } },
        })
      ),
    onSuccess: setLink,
    onError: (error) => {
      toast.error("The setup link was not created", {
        description: messageOf(error),
      })
    },
  })

  const setDisabled = useMutation({
    mutationFn: (disabled: boolean) =>
      unwrap(
        api.PATCH("/users/{id}", {
          params: { path: { id: user.id } },
          body: { disabled },
        })
      ),
    onSuccess: async (saved) => {
      toast.success(
        saved.disabled
          ? `${saved.name} can no longer sign in`
          : `${saved.name} can sign in again`
      )
      await refresh(saved)
    },
    onError: (error) => {
      toast.error(`${user.name} was not changed`, {
        description: messageOf(error),
      })
    },
  })

  const remove = useMutation({
    mutationFn: () =>
      unwrap(api.DELETE("/users/{id}", { params: { path: { id: user.id } } })),
    onSuccess: async () => {
      toast.success(`${user.name} deleted`)
      await queryClient.invalidateQueries({
        queryKey: usersQuery.queryKey,
        exact: true,
      })
      await navigate({ to: "/users" })
    },
    onError: (error) => {
      toast.error(`${user.name} was not deleted`, {
        description: messageOf(error),
      })
    },
  })

  return (
    <div className="flex max-w-xl flex-col divide-y border-y">
      <Action
        title={user.ready ? "Reset password and two-factor" : "New setup link"}
        description={
          user.ready
            ? "Makes a one-time link with which this person chooses a new password and sets up two-factor again. Their current sign-in keeps working until they use it."
            : "This person has not finished setup. A new link replaces the one they were given."
        }
      >
        <Button
          variant="outline"
          disabled={newLink.isPending}
          onClick={() => newLink.mutate()}
        >
          {newLink.isPending ? <Spinner data-icon="inline-start" /> : null}
          Create link
        </Button>
      </Action>

      {isMe ? null : (
        <Action
          title={user.disabled ? "Allow sign-in again" : "Disable the account"}
          description={
            user.disabled
              ? "The account is disabled. Enabling it gives back the access it had."
              : "Ends every session of this person at once and refuses new sign-ins. Their roles are kept, so this can be undone."
          }
        >
          <Button
            variant="outline"
            disabled={setDisabled.isPending}
            onClick={() => setDisabled.mutate(!user.disabled)}
          >
            {setDisabled.isPending ? (
              <Spinner data-icon="inline-start" />
            ) : null}
            {user.disabled ? "Enable account" : "Disable account"}
          </Button>
        </Action>
      )}

      {isMe ? null : (
        <Action
          title="Delete the user"
          description="Removes the account and everything it was allowed to do. What they did stays in the audit log."
        >
          <AlertDialog>
            <AlertDialogTrigger
              render={
                <Button variant="destructive" disabled={remove.isPending} />
              }
            >
              Delete user
            </AlertDialogTrigger>
            <AlertDialogContent>
              <AlertDialogHeader>
                <AlertDialogTitle>Delete {user.name}?</AlertDialogTitle>
                <AlertDialogDescription>
                  {user.email} can no longer sign in, and their roles and
                  permissions are removed. To only stop them for a while,
                  disable the account instead. This cannot be undone.
                </AlertDialogDescription>
              </AlertDialogHeader>
              <AlertDialogFooter>
                <AlertDialogCancel>Keep them</AlertDialogCancel>
                <AlertDialogAction
                  variant="destructive"
                  onClick={() => remove.mutate()}
                >
                  Delete user
                </AlertDialogAction>
              </AlertDialogFooter>
            </AlertDialogContent>
          </AlertDialog>
        </Action>
      )}

      <Dialog
        open={link !== null}
        onOpenChange={(isOpen) => !isOpen && setLink(null)}
      >
        {link ? (
          <SetupLinkResult
            title={`Setup link for ${user.name}`}
            email={user.email}
            link={link}
            onDone={() => setLink(null)}
          />
        ) : null}
      </Dialog>
    </div>
  )
}

/** One thing that can be done to the account: what it does, and its button. */
function Action({
  title,
  description,
  children,
}: {
  title: string
  description: string
  children: React.ReactNode
}) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-3 py-4">
      <div className="min-w-0 flex-1 basis-64">
        <p className="text-sm font-medium">{title}</p>
        <p className="mt-0.5 text-sm text-muted-foreground">{description}</p>
      </div>
      {children}
    </div>
  )
}
