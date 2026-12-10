import {
  useState,
  type Dispatch,
  type FormEvent,
  type ReactNode,
  type SetStateAction,
} from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import { PlusIcon } from "lucide-react"

import {
  api,
  can,
  messageOf,
  unwrap,
  type EnrollmentToken,
  type Me,
  type Schemas,
} from "@/api/client"
import { groupsQuery, serversQuery } from "@/api/queries"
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
} from "@/components/ui/dialog"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Field,
  FieldContent,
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
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { SSHRunDialog } from "@/features/ssh-access"
import { EMPTY_LOGIN, type SSHLogin } from "@/lib/ssh"
import { dateTime } from "@/lib/format"

type SSHInstalled = Schemas["SSHInstalled"]

const PERMISSION = "server.enroll"
const SSH_PERMISSION = "server.install_ssh"

type Method = "commands" | "ssh"

/** The button that opens "Add a server", for someone who may add one. */
export function AddServerButton({
  me,
  onClick,
}: {
  me: Me
  onClick: () => void
}) {
  if (!can(me, PERMISSION)) {
    return null
  }

  return (
    <Button onClick={onClick}>
      <PlusIcon data-icon="inline-start" />
      Add server
    </Button>
  )
}

/**
 * The dialog that adds a server. A server joins by itself: the dialog only
 * makes the one-time token, or installs the agent over SSH.
 *
 * Render it once, where it stays mounted while open: the button that
 * opens it moves when the first server is added.
 */
export function AddServer({
  me,
  isOpen,
  onClose,
}: {
  me: Me
  isOpen: boolean
  onClose: () => void
}) {
  if (!can(me, PERMISSION)) {
    return null
  }

  return (
    <Dialog open={isOpen} onOpenChange={(open) => !open && onClose()}>
      {/* Mounted only while open, so every opening starts from an empty form. */}
      {isOpen ? <AddServerDialog me={me} onDone={onClose} /> : null}
    </Dialog>
  )
}

function AddServerDialog({ me, onDone }: { me: Me; onDone: () => void }) {
  const groups = useQuery(groupsQuery)
  const [groupId, setGroupId] = useState<string | null>(null)
  const [name, setName] = useState("")
  const [method, setMethod] = useState<Method>("commands")
  // Kept here, not in the SSH form: switching to "Run commands" and back
  // unmounts that form, and must not undo a choice or clear the login.
  // Both go when this dialog closes.
  const [login, setLogin] = useState<SSHLogin>(EMPTY_LOGIN)
  const [runsSetup, setRunsSetup] = useState(me.has_setup_script)

  const allowed = (groups.data ?? []).filter((group) =>
    can(me, PERMISSION, group.id)
  )
  // Installing over SSH also needs its own permission, in the same group.
  const sshAllowed = allowed.filter((group) =>
    can(me, SSH_PERMISSION, group.id)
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

  const methodTabs =
    sshAllowed.length > 0 ? (
      <MethodTabs method={method} onChange={setMethod} />
    ) : null

  if (method === "ssh") {
    // A group chosen for the commands may not allow SSH. With one group
    // that does, that one is used: there is no field to choose another.
    const sshGroupId = sshAllowed.some((group) => group.id === groupId)
      ? groupId
      : sshAllowed.length === 1
        ? sshAllowed[0].id
        : null

    return (
      <InstallOverSSH
        groups={sshAllowed}
        groupId={sshGroupId}
        onGroupChange={setGroupId}
        name={name}
        onNameChange={setName}
        methodTabs={methodTabs}
        hasSetupScript={me.has_setup_script}
        runsSetup={runsSetup}
        onRunsSetupChange={setRunsSetup}
        login={login}
        onLoginChange={setLogin}
        onDone={onDone}
      />
    )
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
            {methodTabs}
            {create.isError ? (
              <Alert variant="destructive">
                <AlertTitle>The token was not created</AlertTitle>
                <AlertDescription>{messageOf(create.error)}</AlertDescription>
              </Alert>
            ) : null}

            <GroupField
              groups={allowed}
              groupId={chosenGroup}
              onChange={setGroupId}
            />
            <NameField
              name={name}
              onChange={setName}
              groupName={allowed.length === 1 ? allowed[0].name : null}
            />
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

function MethodTabs({
  method,
  onChange,
}: {
  method: Method
  onChange: (method: Method) => void
}) {
  return (
    <Tabs value={method} onValueChange={(value) => onChange(value as Method)}>
      <TabsList variant="line" aria-label="How to add the server">
        <TabsTrigger value="commands">Run commands</TabsTrigger>
        <TabsTrigger value="ssh">Install over SSH</TabsTrigger>
      </TabsList>
    </Tabs>
  )
}

type GroupChoice = { id: string; name: string }

function GroupField({
  groups,
  groupId,
  onChange,
}: {
  groups: GroupChoice[]
  groupId: string | null
  onChange: (groupId: string) => void
}) {
  if (groups.length < 2) {
    return null
  }

  return (
    <Field>
      <FieldLabel htmlFor="server-group">Group</FieldLabel>
      <Select
        items={groups.map((group) => ({ value: group.id, label: group.name }))}
        value={groupId}
        onValueChange={(value) => onChange(value as string)}
      >
        <SelectTrigger id="server-group" className="w-full">
          <SelectValue placeholder="Choose a group" />
        </SelectTrigger>
        <SelectContent>
          <SelectGroup>
            {groups.map((group) => (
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
  )
}

function NameField({
  name,
  onChange,
  groupName,
}: {
  name: string
  onChange: (name: string) => void
  /** The group the server goes to when there is only one. */
  groupName: string | null
}) {
  return (
    <Field>
      <FieldLabel htmlFor="server-name">Server name</FieldLabel>
      <Input
        id="server-name"
        autoFocus
        maxLength={64}
        autoComplete="off"
        placeholder="web-1"
        value={name}
        onChange={(event) => onChange(event.target.value)}
      />
      <FieldDescription>
        How the server is listed in Kaze
        {groupName === null ? "" : `, in the group ${groupName}`}. It can be
        renamed later.
      </FieldDescription>
    </Field>
  )
}

/**
 * Kaze logs in to the server, copies the agent, enrolls it and starts it.
 * The login is used for this one run and kept nowhere.
 */
function InstallOverSSH({
  groups,
  groupId,
  onGroupChange,
  name,
  onNameChange,
  methodTabs,
  hasSetupScript,
  runsSetup: isSetupTicked,
  onRunsSetupChange,
  login,
  onLoginChange,
  onDone,
}: {
  groups: GroupChoice[]
  groupId: string | null
  onGroupChange: (groupId: string) => void
  name: string
  onNameChange: (name: string) => void
  methodTabs: ReactNode
  hasSetupScript: boolean
  runsSetup: boolean
  onRunsSetupChange: (runsSetup: boolean) => void
  login: SSHLogin
  onLoginChange: Dispatch<SetStateAction<SSHLogin>>
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  // Only while there is a script: one removed while this is open takes its
  // checkbox away, and the run must not ask for it then.
  const runsSetup = hasSetupScript && isSetupTicked

  const fieldsProblem =
    groupId === null
      ? "Choose a group."
      : name.trim() === ""
        ? "Give the server a name."
        : null

  return (
    <SSHRunDialog
      title="Add a server"
      description={
        hasSetupScript
          ? "Kaze logs in to the server over SSH, puts the agent on it and starts it. The server needs Linux, systemd and Docker with the Compose plugin, or a setup script that installs them."
          : "Kaze logs in to the server over SSH, puts the agent on it and starts it. The server needs Linux, systemd and Docker with the Compose plugin."
      }
      groupId={groupId}
      fields={
        <>
          {methodTabs}
          <GroupField
            groups={groups}
            groupId={groupId}
            onChange={onGroupChange}
          />
          <NameField
            name={name}
            onChange={onNameChange}
            groupName={groups.length === 1 ? groups[0].name : null}
          />
          {hasSetupScript ? (
            <Field orientation="horizontal">
              <Checkbox
                id="run-setup-script"
                checked={runsSetup}
                onCheckedChange={(checked) =>
                  onRunsSetupChange(checked === true)
                }
              />
              <FieldContent>
                <FieldLabel
                  htmlFor="run-setup-script"
                  className="font-normal tracking-normal normal-case"
                >
                  Run the setup script first
                </FieldLabel>
                <FieldDescription>
                  It runs as root before the agent is installed, such as to
                  upgrade packages and install Docker. It can take several
                  minutes.{" "}
                  {/* A new tab: this dialog and what is typed in it stay. */}
                  <Link to="/settings" target="_blank">
                    See the script
                  </Link>
                </FieldDescription>
              </FieldContent>
            </Field>
          ) : null}
        </>
      }
      fieldsProblem={fieldsProblem}
      isRepair={false}
      withSetup={runsSetup}
      runPath={`/groups/${groupId ?? ""}/ssh-install`}
      runBody={(access) => ({
        ...access,
        server_name: name.trim(),
        run_setup_script: runsSetup,
      })}
      runLabel="Install agent"
      login={login}
      onLoginChange={onLoginChange}
      finished={(result) => {
        const installed = result as SSHInstalled

        return (
          <Alert>
            <AlertTitle>{`${installed.server_name} is connected`}</AlertTitle>
            <AlertDescription>
              <p>The agent runs as a service and starts with the server.</p>
              <Button
                variant="outline"
                size="sm"
                className="mt-2"
                onClick={() => {
                  onDone()
                  void navigate({
                    to: "/servers/$serverId",
                    params: { serverId: installed.server_id },
                  })
                }}
              >
                Open the server
              </Button>
            </AlertDescription>
          </Alert>
        )
      }}
      onSucceeded={() =>
        void queryClient.invalidateQueries({ queryKey: serversQuery.queryKey })
      }
      onClose={onDone}
    />
  )
}
