import { useState, type FormEvent } from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { RiAddLine } from "@remixicon/react"

import {
  api,
  can,
  messageOf,
  unwrap,
  type EnrollmentToken,
  type Me,
} from "@/api/client"
import { groupsQuery } from "@/api/queries"
import { CopyButton } from "@/components/copy-button"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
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
  FieldDescription,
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
import { dateTime } from "@/lib/format"

const PERMISSION = "server.enroll"

/**
 * The button and dialog that add a server. A server joins by itself: the
 * dialog only makes the one-time token and shows what to run on the server.
 */
export function AddServer({ me }: { me: Me }) {
  const [isOpen, setIsOpen] = useState(false)

  if (!can(me, PERMISSION)) {
    return null
  }

  return (
    <Dialog open={isOpen} onOpenChange={setIsOpen}>
      <DialogTrigger render={<Button />}>
        <RiAddLine data-icon="inline-start" />
        Add server
      </DialogTrigger>
      {/* Mounted only while open, so every opening starts from an empty form. */}
      {isOpen ? (
        <AddServerDialog me={me} onDone={() => setIsOpen(false)} />
      ) : null}
    </Dialog>
  )
}

function AddServerDialog({ me, onDone }: { me: Me; onDone: () => void }) {
  const groups = useQuery(groupsQuery)
  const [groupId, setGroupId] = useState<string | null>(null)
  const [name, setName] = useState("")

  const allowed = (groups.data ?? []).filter((group) =>
    can(me, PERMISSION, group.id)
  )
  // With a single group there is nothing to choose.
  const chosenGroup = groupId ?? (allowed.length === 1 ? allowed[0].id : null)

  const create = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/groups/{id}/enrollment-tokens", {
          params: { path: { id: chosenGroup ?? "" } },
          body: { server_name: name.trim(), kaze_host: false },
        })
      ),
  })

  function submit(event: FormEvent) {
    event.preventDefault()

    if (chosenGroup && name.trim()) {
      create.mutate()
    }
  }

  if (create.isSuccess) {
    return <TokenResult token={create.data} onDone={onDone} />
  }

  return (
    <DialogContent>
      <DialogHeader className="pr-10">
        <DialogTitle>Add a server</DialogTitle>
        <DialogDescription>
          Kaze makes a one-time token. You then run two commands on the server
          and it connects by itself. The server needs Docker and no open port.
        </DialogDescription>
      </DialogHeader>

      {groups.isPending ? (
        <p
          className="flex items-center gap-2 text-sm text-muted-foreground"
          role="status"
        >
          <Spinner /> Loading server groups
        </p>
      ) : groups.isError ? (
        <Alert variant="destructive">
          <AlertTitle>Could not load the server groups</AlertTitle>
          <AlertDescription>{messageOf(groups.error)}</AlertDescription>
        </Alert>
      ) : allowed.length === 0 ? (
        <Alert>
          <AlertTitle>There is no server group yet</AlertTitle>
          <AlertDescription>
            Every server belongs to a group.{" "}
            {me.user.is_superadmin ? (
              <>
                Add one on the{" "}
                <Link to="/groups" onClick={onDone}>
                  groups page
                </Link>{" "}
                first, then come back here.
              </>
            ) : (
              "Ask a superadmin to add a group and give you access to it."
            )}
          </AlertDescription>
        </Alert>
      ) : (
        <form id="add-server" onSubmit={submit} noValidate>
          <FieldGroup className="gap-6">
            {create.isError ? (
              <Alert variant="destructive">
                <AlertTitle>The token was not created</AlertTitle>
                <AlertDescription>{messageOf(create.error)}</AlertDescription>
              </Alert>
            ) : null}

            {allowed.length > 1 ? (
              <Field>
                <FieldLabel htmlFor="server-group">Group</FieldLabel>
                <Select
                  items={allowed.map((group) => ({
                    value: group.id,
                    label: group.name,
                  }))}
                  value={chosenGroup}
                  onValueChange={(value) => setGroupId(value as string)}
                >
                  <SelectTrigger id="server-group" className="w-full">
                    <SelectValue placeholder="Choose a group" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectGroup>
                      {allowed.map((group) => (
                        <SelectItem key={group.id} value={group.id}>
                          {group.name}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  </SelectContent>
                </Select>
                <FieldDescription>
                  Who may see and manage the server is set per group.
                </FieldDescription>
              </Field>
            ) : null}

            <Field>
              <FieldLabel htmlFor="server-name">Server name</FieldLabel>
              <Input
                id="server-name"
                autoFocus
                maxLength={64}
                autoComplete="off"
                placeholder="web-1"
                value={name}
                onChange={(event) => setName(event.target.value)}
              />
              <FieldDescription>
                How the server is listed in Kaze
                {allowed.length === 1
                  ? `, in the group ${allowed[0].name}`
                  : ""}
                . It can be renamed later.
              </FieldDescription>
            </Field>
          </FieldGroup>
        </form>
      )}

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onDone}>
          Cancel
        </Button>
        {allowed.length > 0 ? (
          <Button
            type="submit"
            form="add-server"
            disabled={create.isPending || !chosenGroup || !name.trim()}
          >
            {create.isPending ? <Spinner data-icon="inline-start" /> : null}
            Create token
          </Button>
        ) : null}
      </DialogFooter>
    </DialogContent>
  )
}

function TokenResult({
  token,
  onDone,
}: {
  token: EnrollmentToken
  onDone: () => void
}) {
  const enroll = `kaze agent enroll --server ${window.location.origin} --token ${token.token}`
  const install = "kaze agent install"

  return (
    <DialogContent className="sm:max-w-xl">
      <DialogHeader className="pr-10">
        <DialogTitle>Run this on {token.server_name}</DialogTitle>
        <DialogDescription>
          As root, with the kaze binary at /usr/local/bin/kaze. The token works
          once, until {dateTime(token.expires_at)}. It is not shown again after
          you close this.
        </DialogDescription>
      </DialogHeader>

      <ol className="flex flex-col gap-4">
        <Command step="Join Kaze" command={enroll} />
        <Command step="Start the agent as a service" command={install} />
      </ol>

      <p className="text-sm text-muted-foreground">
        The server appears in the list as soon as its agent connects.
      </p>

      <DialogFooter>
        <Button type="button" onClick={onDone}>
          Done
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

function Command({ step, command }: { step: string; command: string }) {
  return (
    <li className="flex flex-col gap-2">
      <div className="flex items-center justify-between gap-3">
        <span className="text-sm font-medium">{step}</span>
        <CopyButton text={command} label={`Copy the command: ${step}`} />
      </div>
      <code className="block bg-muted px-3 py-2 font-mono text-xs wrap-anywhere">
        {command}
      </code>
    </li>
  )
}
