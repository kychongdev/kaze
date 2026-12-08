import { useState, type FormEvent } from "react"
import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { RiAddLine } from "@remixicon/react"

import { api, messageOf, unwrap } from "@/api/client"
import { meQuery, usersQuery } from "@/api/queries"
import { NotAllowed, SUPERADMIN_ONLY } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows } from "@/components/states"
import { userState } from "@/components/user-state"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import {
  Field,
  FieldContent,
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
import { SetupLinkResult } from "@/features/setup-link"
import { dateTime } from "@/lib/format"
import { usePageTitle } from "@/lib/use-page-title"

/** Everyone who can sign in to Kaze. */
export function UsersPage() {
  usePageTitle("Users")

  const { data: me } = useSuspenseQuery(meQuery)

  if (!me.user.is_superadmin) {
    return (
      <>
        <PageHeader title="Users" />
        <NotAllowed>{SUPERADMIN_ONLY}</NotAllowed>
      </>
    )
  }

  return <UsersList myId={me.user.id} />
}

function UsersList({ myId }: { myId: string }) {
  const users = useQuery(usersQuery)
  const list = users.data ?? []
  const waiting = list.filter((user) => !user.ready && !user.disabled).length

  return (
    <>
      <PageHeader
        title="Users"
        description={
          users.isSuccess
            ? `${list.length} ${list.length === 1 ? "user" : "users"}` +
              (waiting > 0 ? `, ${waiting} waiting for setup` : "")
            : undefined
        }
        actions={<AddUser />}
      />

      {users.isError ? (
        <LoadError
          title="The users could not be loaded"
          error={users.error}
          onRetry={() => void users.refetch()}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Email
              </TableHead>
              <TableHead>State</TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Access
              </TableHead>
              <TableHead className="hidden @4xl/page:table-cell">
                Added
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {users.isPending ? (
              <LoadingRows columns={5} label="Loading users" />
            ) : (
              list.map((user) => (
                <TableRow key={user.id}>
                  <TableCell className="font-medium">
                    <Link
                      to="/users/$userId"
                      params={{ userId: user.id }}
                      className="inline-flex items-center underline-offset-4 hover:underline max-sm:min-h-11"
                    >
                      {user.name}
                    </Link>
                    {user.id === myId ? (
                      <span className="ml-2 font-normal text-muted-foreground">
                        (you)
                      </span>
                    ) : null}
                  </TableCell>
                  <TableCell className="hidden text-muted-foreground @xl/page:table-cell">
                    {user.email}
                  </TableCell>
                  <TableCell
                    className={
                      user.disabled ? "text-muted-foreground" : undefined
                    }
                  >
                    {userState(user)}
                  </TableCell>
                  <TableCell className="hidden text-muted-foreground @3xl/page:table-cell">
                    {user.is_superadmin ? "Superadmin" : "By roles"}
                  </TableCell>
                  <TableCell className="hidden text-muted-foreground @4xl/page:table-cell">
                    {dateTime(user.created_at)}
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

function AddUser() {
  const [isOpen, setIsOpen] = useState(false)

  return (
    <Dialog open={isOpen} onOpenChange={setIsOpen}>
      <DialogTrigger render={<Button />}>
        <RiAddLine data-icon="inline-start" />
        Add user
      </DialogTrigger>
      {/* Mounted only while open, so every opening starts from an empty form. */}
      {isOpen ? <AddUserDialog onDone={() => setIsOpen(false)} /> : null}
    </Dialog>
  )
}

function AddUserDialog({ onDone }: { onDone: () => void }) {
  const queryClient = useQueryClient()
  const [name, setName] = useState("")
  const [email, setEmail] = useState("")
  const [isSuperadmin, setIsSuperadmin] = useState(false)

  const create = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/users", {
          body: {
            name: name.trim(),
            email: email.trim(),
            is_superadmin: isSuperadmin,
          },
        })
      ),
    onSuccess: () =>
      queryClient.invalidateQueries({ queryKey: usersQuery.queryKey }),
  })

  function submit(event: FormEvent) {
    event.preventDefault()

    if (name.trim() && email.trim()) {
      create.mutate()
    }
  }

  if (create.isSuccess) {
    return (
      <SetupLinkResult
        title={`${create.data.user.name} was added`}
        email={create.data.user.email}
        link={create.data.setup_link}
        onDone={onDone}
      />
    )
  }

  return (
    <DialogContent>
      <DialogHeader className="pr-10">
        <DialogTitle>Add a user</DialogTitle>
        <DialogDescription>
          Kaze sends no email. You get a one-time link to pass on, with which
          the person chooses a password and sets up two-factor.
        </DialogDescription>
      </DialogHeader>

      <form id="add-user" onSubmit={submit} noValidate>
        <FieldGroup className="gap-6">
          {create.isError ? (
            <Alert variant="destructive">
              <AlertTitle>The user was not added</AlertTitle>
              <AlertDescription>{messageOf(create.error)}</AlertDescription>
            </Alert>
          ) : null}

          <Field>
            <FieldLabel htmlFor="user-name">Name</FieldLabel>
            <Input
              id="user-name"
              autoFocus
              autoComplete="off"
              maxLength={200}
              placeholder="Their name"
              value={name}
              onChange={(event) => setName(event.target.value)}
            />
          </Field>

          <Field>
            <FieldLabel htmlFor="user-email">Email</FieldLabel>
            <Input
              id="user-email"
              type="email"
              autoComplete="off"
              maxLength={254}
              placeholder="name@example.com"
              value={email}
              onChange={(event) => setEmail(event.target.value)}
            />
            <FieldDescription>
              What they sign in with. It cannot be changed later.
            </FieldDescription>
          </Field>

          <Field orientation="horizontal">
            <Checkbox
              id="user-superadmin"
              checked={isSuperadmin}
              onCheckedChange={(checked) => setIsSuperadmin(checked === true)}
            />
            <FieldContent className="gap-0.5">
              <FieldLabel
                htmlFor="user-superadmin"
                className="font-normal tracking-normal normal-case"
              >
                Superadmin
              </FieldLabel>
              <FieldDescription>
                May do everything, including managing users. Leave it off and
                give roles instead unless this person runs Kaze itself.
              </FieldDescription>
            </FieldContent>
          </Field>
        </FieldGroup>
      </form>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onDone}>
          Cancel
        </Button>
        <Button
          type="submit"
          form="add-user"
          disabled={create.isPending || !name.trim() || !email.trim()}
        >
          {create.isPending ? <Spinner data-icon="inline-start" /> : null}
          Add user
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}
