import { useState } from "react"
import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { useBlocker } from "@tanstack/react-router"
import { toast } from "sonner"

import { api, can, messageOf, unwrap } from "@/api/client"
import { meQuery } from "@/api/queries"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError } from "@/components/states"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  AlertDialog,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { EXAMPLE_SETUP_SCRIPT } from "@/lib/ssh"
import { usePageTitle } from "@/lib/use-page-title"

const setupScriptQuery = {
  queryKey: ["settings", "setup-script"],
  queryFn: () => unwrap(api.GET("/settings/setup-script")),
}

/** The longest script Kaze keeps, as the API says. */
const MAX_LENGTH = 65_536

/**
 * Kaze-wide settings, for now the setup script. Changing them takes
 * settings.manage, held for any group. Whoever may install over SSH reads
 * the script too, to see what would run as root.
 */
export function SettingsPage() {
  usePageTitle("Settings")

  const { data: me } = useSuspenseQuery(meQuery)
  const canEdit = can(me, "settings.manage")
  const canRead = canEdit || can(me, "server.install_ssh")
  const script = useQuery({ ...setupScriptQuery, enabled: canRead })

  if (!canRead) {
    return (
      <>
        <PageHeader title="Settings" />
        <NotAllowed>
          Changing Kaze&apos;s settings takes the permission settings.manage.
          Ask a superadmin for it.
        </NotAllowed>
      </>
    )
  }

  return (
    <>
      <PageHeader
        title="Settings"
        description="These apply to all of Kaze, not to one group."
      />
      <section aria-labelledby="setup-script-heading">
        <h2
          id="setup-script-heading"
          className="mb-1 font-heading text-lg font-semibold"
        >
          Setup script
        </h2>
        <p className="mb-4 text-sm text-muted-foreground">
          Runs as root on a server before Kaze installs its agent, when
          &ldquo;Run the setup script first&rdquo; is ticked in Add server.
        </p>
        {script.isPending ? (
          <div className="flex flex-col gap-3" role="status">
            <span className="sr-only">Loading the setup script</span>
            <Skeleton className="h-64 w-full" />
          </div>
        ) : script.isError ? (
          <LoadError
            title="The setup script could not be loaded"
            error={script.error}
            onRetry={() => void script.refetch()}
          />
        ) : canEdit ? (
          <ScriptEditor saved={script.data.script} />
        ) : (
          <ScriptView script={script.data.script} />
        )}
      </section>
    </>
  )
}

/** How the script runs, for those who write it and those who run it. */
function ScriptRules() {
  return (
    <ul className="list-disc pl-5 text-sm text-muted-foreground">
      <li>
        It runs as root, with no input, with the program its first line names,
        such as #!/bin/bash, or with sh when it names none. A command that asks
        a question gets no answer, so tell apt not to ask.
      </li>
      <li>
        It may run more than once on a server, such as when an install is tried
        again. Write it so that a second run does no harm.
      </li>
      <li>
        It may run for 15 minutes; then it is stopped, with what it started. Its
        output is shown in the install dialog as it runs.
      </li>
      <li>
        Kaze looks for Docker and its Compose plugin after it, so it can install
        them.
      </li>
      <li>
        Kaze does not reboot the server by itself. It says so when the server
        asks for one; the server&apos;s page has a Reboot button.
      </li>
      <li>The audit log keeps a fingerprint of each version, not its text.</li>
    </ul>
  )
}

/** The script for someone who may run it but not change it. */
function ScriptView({ script }: { script: string }) {
  if (script === "") {
    return (
      <p className="text-sm text-muted-foreground">
        No setup script is saved. Someone with settings.manage can save one
        here.
      </p>
    )
  }

  return (
    <div className="flex flex-col gap-4">
      <ScriptRules />
      <p className="text-sm text-muted-foreground">
        Only someone with settings.manage can change it.
      </p>
      <div className="dark">
        <pre
          tabIndex={0}
          aria-label="Setup script"
          className="max-h-[60svh] overflow-auto border border-input bg-background p-3 font-mono text-xs/5 text-foreground [color-scheme:dark]"
        >
          {script}
        </pre>
      </div>
    </div>
  )
}

/**
 * Edits the saved script. A draft is never dropped without a word: leaving
 * the page asks first, and when someone else saves while it is edited, the
 * draft stays and the page says so.
 */
function ScriptEditor({ saved }: { saved: string }) {
  const queryClient = useQueryClient()
  // base is the saved script the draft started from.
  const [base, setBase] = useState(saved)
  const [draft, setDraft] = useState(saved)
  // The saved script as last seen here, to notice when it changes.
  const [lastSaved, setLastSaved] = useState(saved)
  // Set when someone else saved while the draft had changes.
  const [isOutdated, setIsOutdated] = useState(false)
  const [isRemoving, setIsRemoving] = useState(false)

  if (saved !== lastSaved) {
    setLastSaved(saved)

    if (draft === base) {
      // Nothing typed: follow what was saved.
      setBase(saved)
      setDraft(saved)
    } else if (draft !== saved) {
      setIsOutdated(true)
    } else {
      setBase(saved)
    }
  }

  const save = useMutation({
    mutationFn: (script: string) =>
      unwrap(api.PUT("/settings/setup-script", { body: { script } })),
    onSuccess: async (result) => {
      // The draft is what was saved now, before the page loads it again.
      setBase(result.script)
      setDraft(result.script)
      setIsOutdated(false)
      setIsRemoving(false)
      toast.success(
        result.script === ""
          ? "The setup script was removed"
          : "The setup script was saved"
      )
      // "Add server" offers the script only while there is one.
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: meQuery.queryKey }),
        queryClient.invalidateQueries({
          queryKey: setupScriptQuery.queryKey,
        }),
      ])
    },
  })

  const isChanged = draft !== base
  const isTooLong = draft.length > MAX_LENGTH
  // Remove saves an empty script; its error is shown in its own dialog.
  const isRemoveError = save.isError && save.variables === ""

  useBlocker({
    shouldBlockFn: () =>
      isChanged &&
      !window.confirm(
        "The setup script has changes that were not saved. Leave and lose them?"
      ),
    enableBeforeUnload: () => isChanged,
  })

  function loadSaved() {
    setBase(saved)
    setDraft(saved)
    setIsOutdated(false)
  }

  return (
    <div className="flex flex-col gap-4">
      <ScriptRules />

      {save.isError && !isRemoveError ? (
        <Alert variant="destructive">
          <AlertTitle>The setup script was not saved</AlertTitle>
          <AlertDescription>{messageOf(save.error)}</AlertDescription>
        </Alert>
      ) : null}

      {isOutdated && isChanged ? (
        <Alert>
          <AlertTitle>Someone else saved the script meanwhile</AlertTitle>
          <AlertDescription>
            <p>
              Your changes are still here. Saving them replaces what was saved
              meanwhile.
            </p>
            <Button
              variant="outline"
              size="sm"
              className="mt-2"
              onClick={loadSaved}
            >
              Drop my changes and load theirs
            </Button>
          </AlertDescription>
        </Alert>
      ) : null}

      <div className="dark">
        <Textarea
          aria-label="Setup script"
          spellCheck={false}
          autoComplete="off"
          placeholder="#!/bin/sh"
          value={draft}
          onChange={(event) => setDraft(event.target.value)}
          className="field-sizing-fixed min-h-[50svh] resize-y border border-input bg-background px-3 font-mono text-xs/5 text-foreground [color-scheme:dark]"
        />
      </div>
      {isTooLong ? (
        <p className="text-sm text-destructive" role="alert">
          {`The script is ${draft.length.toLocaleString()} characters long. Kaze keeps up to ${MAX_LENGTH.toLocaleString()}.`}
        </p>
      ) : null}

      <div className="flex flex-wrap gap-2">
        <Button
          disabled={!isChanged || isTooLong || save.isPending}
          onClick={() => save.mutate(draft)}
        >
          {save.isPending && !isRemoving ? (
            <Spinner data-icon="inline-start" />
          ) : null}
          Save
        </Button>
        {isChanged ? (
          <Button
            variant="outline"
            disabled={save.isPending}
            onClick={loadSaved}
          >
            Undo changes
          </Button>
        ) : null}
        {draft === "" ? (
          <Button
            variant="outline"
            onClick={() => setDraft(EXAMPLE_SETUP_SCRIPT)}
          >
            Start from an example
          </Button>
        ) : null}
        {saved !== "" ? (
          <Button
            variant="destructive"
            className="sm:ml-auto"
            disabled={save.isPending}
            onClick={() => {
              save.reset()
              setIsRemoving(true)
            }}
          >
            Remove
          </Button>
        ) : null}
      </div>

      <AlertDialog
        open={isRemoving}
        onOpenChange={(open) => !save.isPending && setIsRemoving(open)}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Remove the setup script?</AlertDialogTitle>
            <AlertDialogDescription>
              Add server stops offering it. Servers it already ran on keep what
              it did.
            </AlertDialogDescription>
          </AlertDialogHeader>
          {isRemoveError ? (
            <Alert variant="destructive">
              <AlertTitle>The setup script was not removed</AlertTitle>
              <AlertDescription>{messageOf(save.error)}</AlertDescription>
            </Alert>
          ) : null}
          <AlertDialogFooter>
            <AlertDialogCancel disabled={save.isPending}>
              Keep it
            </AlertDialogCancel>
            <Button
              variant="destructive"
              disabled={save.isPending}
              onClick={() => save.mutate("")}
            >
              {save.isPending ? <Spinner data-icon="inline-start" /> : null}
              Remove
            </Button>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  )
}
