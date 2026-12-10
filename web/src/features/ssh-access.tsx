import {
  useRef,
  useState,
  type Dispatch,
  type FormEvent,
  type ReactNode,
  type SetStateAction,
} from "react"
import { useMutation } from "@tanstack/react-query"
import { CheckIcon, CircleIcon, XIcon } from "lucide-react"

import { ApiError, api, messageOf, unwrap } from "@/api/client"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import {
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  Field,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { readEventStream } from "@/lib/event-stream"
import {
  EMPTY_LOGIN,
  REPAIR_STEPS,
  accessBody,
  appendOutput,
  installSteps,
  outputLines,
  hostKeyFile,
  loginProblem,
  stepLabel,
  stepViews,
  type SSHAccess,
  targetOf,
  type SSHLogin,
  type SSHStep,
  type SSHTarget,
  type StepView,
} from "@/lib/ssh"
import { useMountEffect } from "@/lib/use-mount-effect"
import { cn } from "@/lib/utils"

type HostKey = { algorithm: string; fingerprint: string }

type RunState =
  | { status: "running" }
  | { status: "done"; result: unknown }
  | { status: "failed"; message: string }
  // The answer broke off. Kaze goes on with the run, so how it ended is
  // not known here.
  | { status: "lost" }

/**
 * Where the dialog is: filling in the login, comparing the key, running.
 * The address the key was read from goes along with the key, so the run
 * logs in where the key came from.
 */
type Stage =
  | { name: "login" }
  | { name: "confirm"; hostKey: HostKey; target: SSHTarget }
  | { name: "run"; hostKey: HostKey; target: SSHTarget }

/**
 * The whole of a dialog that logs in to a server over SSH and runs an
 * install or a repair: the login, the host key to compare, and the steps
 * as they happen.
 *
 * The login stays in this component's state only. Only the address goes
 * with the host key check; the key goes once, with the run, and is
 * forgotten when the run ends well or the dialog closes.
 */
export function SSHRunDialog({
  title,
  description,
  groupId,
  fields,
  fieldsProblem,
  isRepair,
  withSetup = false,
  runPath,
  runBody,
  runLabel,
  finished,
  onSucceeded,
  onClose,
  login: keptLogin,
  onLoginChange,
}: {
  title: string
  description: ReactNode
  /** The group whose permission the host key check needs. */
  groupId: string | null
  /** Fields of the caller above the login, such as the server's name. */
  fields?: ReactNode
  /** Why the caller's own fields cannot be used yet, or null. */
  fieldsProblem: string | null
  isRepair: boolean
  /** Whether the run starts with the setup script. */
  withSetup?: boolean
  runPath: string
  runBody: (access: SSHAccess) => unknown
  /** The button that starts the run, such as "Install agent". */
  runLabel: string
  /** What to show once the run ended well, given what Kaze answered. */
  finished: (result: unknown) => ReactNode
  /** Runs once when the run ended well, such as to load the servers again. */
  onSucceeded?: () => void
  onClose: () => void
  /**
   * The login, when the caller keeps it, such as across tabs that unmount
   * this dialog. Otherwise the dialog keeps its own.
   */
  login?: SSHLogin
  onLoginChange?: Dispatch<SetStateAction<SSHLogin>>
}) {
  const [ownLogin, setOwnLogin] = useState<SSHLogin>(EMPTY_LOGIN)
  const login = keptLogin ?? ownLogin
  const setLogin = onLoginChange ?? setOwnLogin
  const [stage, setStage] = useState<Stage>({ name: "login" })
  const [hasTried, setHasTried] = useState(false)
  const run = useSSHRun()

  const problem = fieldsProblem ?? loginProblem(login)

  const readKey = useMutation({
    mutationFn: (target: SSHTarget) =>
      unwrap(
        api.POST("/groups/{id}/ssh-host-key", {
          params: { path: { id: groupId ?? "" } },
          body: target,
        })
      ),
    onSuccess: (hostKey, target) =>
      setStage({ name: "confirm", hostKey, target }),
  })

  function checkKey(event: FormEvent) {
    event.preventDefault()
    setHasTried(true)

    if (problem === null && groupId !== null) {
      readKey.mutate(targetOf(login))
    }
  }

  function start(hostKey: HostKey, target: SSHTarget) {
    setStage({ name: "run", hostKey, target })
    void run
      .start(runPath, runBody(accessBody(login, target, hostKey.fingerprint)))
      .then((ended) => {
        // A failed run keeps the key, to try again with "Change the login".
        if (ended.status !== "failed") {
          setLogin((current) => ({
            ...current,
            privateKey: "",
            passphrase: "",
          }))
        }

        if (ended.status === "done") {
          onSucceeded?.()
        }
      })
  }

  function backToLogin() {
    readKey.reset()
    setStage({ name: "login" })
  }

  const order = isRepair ? REPAIR_STEPS : installSteps(withSetup)

  return (
    <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-lg">
      <DialogHeader className="pr-10">
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription>{description}</DialogDescription>
      </DialogHeader>

      {stage.name === "login" ? (
        <form id="ssh-login" onSubmit={checkKey} noValidate>
          <FieldGroup className="gap-6">
            {readKey.isError ? (
              <Alert variant="destructive">
                <AlertTitle>Kaze could not read the host key</AlertTitle>
                <AlertDescription>{messageOf(readKey.error)}</AlertDescription>
              </Alert>
            ) : null}
            {fields}
            {/* The address cannot change while its key is read. */}
            <LoginFields
              login={login}
              disabled={readKey.isPending}
              onChange={setLogin}
            />
            {hasTried && problem !== null ? (
              <p className="text-sm text-destructive" role="alert">
                {problem}
              </p>
            ) : null}
          </FieldGroup>
        </form>
      ) : stage.name === "confirm" ? (
        <HostKeyCheck host={stage.target.host} hostKey={stage.hostKey} />
      ) : (
        <RunView
          steps={stepViews(order, run.steps, run.state.status === "failed")}
          output={run.output}
          state={run.state}
          isRepair={isRepair}
          finished={finished}
        />
      )}

      <DialogFooter>
        {stage.name === "login" ? (
          <>
            <Button
              key="cancel"
              type="button"
              variant="outline"
              onClick={onClose}
            >
              Cancel
            </Button>
            {/* Every button has its own key: React would otherwise reuse
                one element across stages, and a click on "Change the
                login" would land on the submit button it turns into. */}
            <Button
              key="read"
              type="submit"
              form="ssh-login"
              disabled={readKey.isPending}
            >
              {readKey.isPending ? <Spinner data-icon="inline-start" /> : null}
              Read host key
            </Button>
          </>
        ) : stage.name === "confirm" ? (
          <>
            <Button
              key="back"
              type="button"
              variant="outline"
              onClick={backToLogin}
            >
              Back
            </Button>
            <Button
              key="run"
              type="button"
              onClick={() => start(stage.hostKey, stage.target)}
            >
              {runLabel}
            </Button>
          </>
        ) : run.state.status === "failed" ? (
          <>
            <Button
              key="close"
              type="button"
              variant="outline"
              onClick={onClose}
            >
              Close
            </Button>
            <Button key="change" type="button" onClick={backToLogin}>
              Change the login
            </Button>
          </>
        ) : (
          <Button
            key="done"
            type="button"
            variant={run.state.status === "running" ? "outline" : "default"}
            onClick={onClose}
          >
            {run.state.status === "running" ? "Close" : "Done"}
          </Button>
        )}
      </DialogFooter>
    </DialogContent>
  )
}

function LoginFields({
  login,
  disabled,
  onChange,
}: {
  login: SSHLogin
  disabled: boolean
  onChange: (login: SSHLogin) => void
}) {
  const set = (change: Partial<SSHLogin>) => onChange({ ...login, ...change })

  return (
    <>
      <div className="grid grid-cols-[1fr_6rem] gap-4">
        <Field>
          <FieldLabel htmlFor="ssh-host">Address</FieldLabel>
          <Input
            id="ssh-host"
            autoComplete="off"
            spellCheck={false}
            placeholder="203.0.113.10"
            disabled={disabled}
            value={login.host}
            onChange={(event) => set({ host: event.target.value })}
          />
        </Field>
        <Field>
          <FieldLabel htmlFor="ssh-port">Port</FieldLabel>
          <Input
            id="ssh-port"
            inputMode="numeric"
            autoComplete="off"
            disabled={disabled}
            value={login.port}
            onChange={(event) => set({ port: event.target.value })}
          />
        </Field>
      </div>

      <Field>
        <FieldLabel htmlFor="ssh-user">User</FieldLabel>
        <Input
          id="ssh-user"
          autoComplete="off"
          spellCheck={false}
          disabled={disabled}
          value={login.user}
          onChange={(event) => set({ user: event.target.value })}
        />
        <FieldDescription>
          Root, or a user that may use sudo without a password.
        </FieldDescription>
      </Field>

      <Field>
        <FieldLabel htmlFor="ssh-key">Private key</FieldLabel>
        {/* "new-password" keeps password managers from filling or saving
            it. */}
        <Textarea
          id="ssh-key"
          autoComplete="new-password"
          spellCheck={false}
          rows={4}
          className="max-h-40 font-mono text-xs"
          placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
          disabled={disabled}
          value={login.privateKey}
          onChange={(event) => set({ privateKey: event.target.value })}
        />
        <FieldDescription>
          Kaze uses it once and keeps none of it.
        </FieldDescription>
      </Field>
      <Field>
        <FieldLabel htmlFor="ssh-passphrase">Passphrase</FieldLabel>
        <Input
          id="ssh-passphrase"
          type="password"
          autoComplete="new-password"
          disabled={disabled}
          value={login.passphrase}
          onChange={(event) => set({ passphrase: event.target.value })}
        />
        <FieldDescription>Only for a key that has one.</FieldDescription>
      </Field>
    </>
  )
}

/** The host key the server showed, and how to make sure it is its own. */
function HostKeyCheck({ host, hostKey }: { host: string; hostKey: HostKey }) {
  const command = `ssh-keygen -lf ${hostKeyFile(hostKey.algorithm)}`

  return (
    <div className="flex flex-col gap-4 text-sm">
      <p>
        {`${host} showed this ${hostKey.algorithm} host key. Kaze logs in only if the server shows the same key again.`}
      </p>
      <code className="block bg-muted px-3 py-2 font-mono text-xs wrap-anywhere">
        {hostKey.fingerprint}
      </code>
      <p className="text-muted-foreground">
        Compare it with what this command prints on the server, or with what
        your hosting provider shows. A different key means you may not be
        talking to your server.
      </p>
      <code className="block bg-muted px-3 py-2 font-mono text-xs wrap-anywhere">
        {command}
      </code>
    </div>
  )
}

function RunView({
  steps,
  output,
  state,
  isRepair,
  finished,
}: {
  steps: StepView[]
  output: string
  state: RunState
  isRepair: boolean
  finished: (result: unknown) => ReactNode
}) {
  return (
    <div className="flex flex-col gap-4">
      <ol className="flex flex-col gap-3" aria-label="Steps">
        {steps.map((view) => (
          <StepRow key={view.step} view={view} isRepair={isRepair} />
        ))}
      </ol>

      {output !== "" ? <ScriptOutput output={output} /> : null}

      {state.status === "running" ? (
        <p className="text-sm text-muted-foreground">
          Closing this does not stop it: Kaze goes on until the end.
        </p>
      ) : state.status === "failed" ? (
        <Alert variant="destructive">
          <AlertTitle>
            {isRepair
              ? "The agent was not repaired"
              : "The agent was not installed"}
          </AlertTitle>
          <AlertDescription>{state.message}</AlertDescription>
        </Alert>
      ) : state.status === "lost" ? (
        <Alert>
          <AlertTitle>The connection to Kaze was lost</AlertTitle>
          <AlertDescription>
            Kaze goes on with the run by itself. The servers list shows when the
            agent connects.
          </AlertDescription>
        </Alert>
      ) : (
        finished(state.result)
      )}
    </div>
  )
}

/** How close to the end of the output still counts as at the end. */
const AT_END_PX = 24

/**
 * What the setup script printed, as it prints it. Dark in both themes, like
 * a log. New lines keep it at its end unless the user scrolled up to read.
 */
function ScriptOutput({ output }: { output: string }) {
  const isAtEnd = useRef(true)
  const lines = outputLines(output)

  // The last line is a new element each time a line is printed. Only the
  // output box scrolls: scrollIntoView would scroll the dialog too, and
  // pull away someone reading the steps above.
  const keepAtEnd = (node: HTMLDivElement | null) => {
    const box = node?.parentElement

    if (box && isAtEnd.current) {
      box.scrollTop = box.scrollHeight
    }
  }

  return (
    <div className="dark">
      <div
        onScroll={(event) => {
          const element = event.currentTarget

          isAtEnd.current =
            element.scrollHeight - element.scrollTop - element.clientHeight <
            AT_END_PX
        }}
        tabIndex={0}
        role="log"
        aria-label="Output of the setup script"
        className="max-h-64 overflow-auto bg-background p-3 font-mono text-xs/5 text-foreground [color-scheme:dark]"
      >
        {lines.map((line, index) => (
          <div
            // Lines only ever come at the end, so the index is stable.
            key={index}
            ref={index === lines.length - 1 ? keepAtEnd : undefined}
            className="break-all whitespace-pre-wrap"
          >
            {line || " "}
          </div>
        ))}
      </div>
    </div>
  )
}

function StepRow({ view, isRepair }: { view: StepView; isRepair: boolean }) {
  return (
    <li className="flex items-start gap-3 text-sm">
      <span className="mt-0.5 flex size-4 shrink-0 items-center justify-center">
        {view.state === "running" ? (
          <Spinner />
        ) : view.state === "done" ? (
          <CheckIcon className="size-4 text-brand" aria-hidden="true" />
        ) : view.state === "failed" ? (
          <XIcon className="size-4 text-destructive" aria-hidden="true" />
        ) : (
          <CircleIcon
            className="size-2.5 text-muted-foreground"
            aria-hidden="true"
          />
        )}
      </span>
      <span className="flex min-w-0 flex-col">
        <span
          className={cn(
            view.state === "waiting" && "text-muted-foreground",
            view.state === "failed" && "text-destructive"
          )}
        >
          {stepLabel(view.step, isRepair)}
          <span className="sr-only">{`: ${stateWord(view.state)}`}</span>
        </span>
        {view.detail ? (
          <span className="text-xs wrap-anywhere text-muted-foreground">
            {view.detail}
          </span>
        ) : null}
      </span>
    </li>
  )
}

function stateWord(state: StepView["state"]): string {
  switch (state) {
    case "waiting":
      return "not started"
    case "running":
      return "running"
    case "done":
      return "done"
    case "failed":
      return "failed"
  }
}

/**
 * Runs one install or repair and keeps its steps. Leaving stops the
 * reading, not the run.
 */
function useSSHRun() {
  const [steps, setSteps] = useState<SSHStep[]>([])
  const [output, setOutput] = useState("")
  const [state, setState] = useState<RunState>({ status: "running" })
  const abort = useRef<AbortController | null>(null)

  useMountEffect(() => () => abort.current?.abort())

  async function start(path: string, body: unknown): Promise<RunState> {
    abort.current?.abort()
    const controller = new AbortController()
    abort.current = controller

    setSteps([])
    setOutput("")
    setState({ status: "running" })

    let ended: RunState = { status: "lost" }

    try {
      await readEventStream(
        path,
        controller.signal,
        ({ event, data }) => {
          let payload: unknown

          try {
            payload = JSON.parse(data)
          } catch {
            return
          }

          if (event === "step") {
            setSteps((current) => [...current, payload as SSHStep])
          } else if (event === "output") {
            const piece = (payload as { text: string }).text
            setOutput((current) => appendOutput(current, piece))
          } else if (event === "done") {
            ended = { status: "done", result: payload }
          } else if (event === "error") {
            const detail = (payload as { detail?: string }).detail
            ended = { status: "failed", message: detail ?? "The run failed." }
          }
        },
        { method: "POST", body }
      )
    } catch (error) {
      ended =
        error instanceof ApiError
          ? { status: "failed", message: messageOf(error) }
          : { status: "lost" }
    }

    if (!controller.signal.aborted) {
      setState(ended)
    }

    return ended
  }

  return { steps, output, state, start }
}
