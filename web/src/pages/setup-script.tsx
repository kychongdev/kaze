import { useState } from "react"
import {
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { toast } from "sonner"

import { api, messageOf, unwrap } from "@/api/client"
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
 * The script "Install over SSH" can run as root before it installs the
 * agent. Only superadmins see it: it runs as root on every server it is
 * used for.
 */
export function SetupScriptPage() {
  usePageTitle("Setup script")

  const { data: me } = useSuspenseQuery(meQuery)
  const script = useQuery({
    ...setupScriptQuery,
    enabled: me.user.is_superadmin,
  })

  if (!me.user.is_superadmin) {
    return (
      <>
        <PageHeader title="Setup script" />
        <NotAllowed>
          Only superadmins change the setup script, because it runs as root on
          the servers it is used for.
        </NotAllowed>
      </>
    )
  }

  return (
    <>
      <PageHeader
        title="Setup script"
        description="Runs as root on a server before Kaze installs its agent, when “Run the setup script first” is ticked in Add server."
      />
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
      ) : (
        // A new key after each save starts the editor from what was saved.
        <ScriptEditor key={script.data.script} saved={script.data.script} />
      )}
    </>
  )
}

function ScriptEditor({ saved }: { saved: string }) {
  const queryClient = useQueryClient()
  const [draft, setDraft] = useState(saved)
  const [isRemoving, setIsRemoving] = useState(false)

  const save = useMutation({
    mutationFn: (script: string) =>
      unwrap(api.PUT("/settings/setup-script", { body: { script } })),
    onSuccess: async (result) => {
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

  const isChanged = draft !== saved
  const isTooLong = draft.length > MAX_LENGTH

  return (
    <div className="flex flex-col gap-4">
      <ul className="list-disc pl-5 text-sm text-muted-foreground">
        <li>
          It runs with sh, as root, with no input. A command that asks a
          question gets no answer, so tell apt not to ask.
        </li>
        <li>
          It may run for 15 minutes. Its output is shown in the install dialog
          as it runs.
        </li>
        <li>
          Kaze looks for Docker and its Compose plugin after it, so it can
          install them.
        </li>
        <li>
          Kaze does not reboot the server. It says so when the server asks for
          one.
        </li>
        <li>
          The audit log keeps a fingerprint of each version, not its text.
        </li>
      </ul>

      {save.isError ? (
        <Alert variant="destructive">
          <AlertTitle>The setup script was not saved</AlertTitle>
          <AlertDescription>{messageOf(save.error)}</AlertDescription>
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
            onClick={() => setDraft(saved)}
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
            onClick={() => setIsRemoving(true)}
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
