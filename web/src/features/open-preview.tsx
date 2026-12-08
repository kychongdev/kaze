import { useState, type FormEvent } from "react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { RiExternalLinkLine, RiLinksLine } from "@remixicon/react"

import { api, messageOf, unwrap, type Preview } from "@/api/client"
import { CopyButton } from "@/components/copy-button"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Button, buttonVariants } from "@/components/ui/button"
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
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"

const MIN_PORT = 1
const MAX_PORT = 65535

/**
 * The button and dialog that open a preview: a link to one port of a
 * container that anyone can open, without a login.
 */
export function OpenPreview({
  serverId,
  container,
  ports,
}: {
  serverId: string
  container: string
  /** The ports the image says the app listens on, as a first guess. */
  ports: number[]
}) {
  const [isOpen, setIsOpen] = useState(false)

  return (
    <Dialog open={isOpen} onOpenChange={setIsOpen}>
      <DialogTrigger render={<Button variant="outline" size="sm" />}>
        <RiLinksLine data-icon="inline-start" />
        Preview
      </DialogTrigger>
      {/* Mounted only while open, so every opening starts from an empty form. */}
      {isOpen ? (
        <OpenPreviewDialog
          serverId={serverId}
          container={container}
          ports={ports}
          onDone={() => setIsOpen(false)}
        />
      ) : null}
    </Dialog>
  )
}

function OpenPreviewDialog({
  serverId,
  container,
  ports,
  onDone,
}: {
  serverId: string
  container: string
  ports: number[]
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const [port, setPort] = useState(ports.length > 0 ? String(ports[0]) : "")
  const [hasTried, setHasTried] = useState(false)

  const number = Number(port)
  const isValid =
    /^\d+$/.test(port.trim()) && number >= MIN_PORT && number <= MAX_PORT

  const open = useMutation({
    mutationFn: () =>
      unwrap(
        api.POST("/servers/{id}/previews", {
          params: { path: { id: serverId } },
          body: { container, port: number },
        })
      ),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["previews"] }),
  })

  function submit(event: FormEvent) {
    event.preventDefault()
    setHasTried(true)

    if (isValid) {
      open.mutate()
    }
  }

  if (open.data) {
    return <Opened preview={open.data} onDone={onDone} />
  }

  return (
    <DialogContent>
      <form onSubmit={submit} noValidate>
        <DialogHeader className="pr-10">
          <DialogTitle>Open a preview of {container}</DialogTitle>
          <DialogDescription>
            You get a link to the web app in this container. Anyone who has the
            link can open it, without logging in, until the preview is closed.
          </DialogDescription>
        </DialogHeader>

        <FieldGroup className="my-6">
          <Field data-invalid={hasTried && !isValid}>
            <FieldLabel htmlFor="preview-port">Port</FieldLabel>
            <Input
              id="preview-port"
              inputMode="numeric"
              autoComplete="off"
              list={ports.length > 0 ? "preview-ports" : undefined}
              placeholder="8080"
              value={port}
              aria-invalid={hasTried && !isValid}
              onChange={(event) => setPort(event.target.value)}
            />
            {ports.length > 0 ? (
              <datalist id="preview-ports">
                {ports.map((known) => (
                  <option key={known} value={known} />
                ))}
              </datalist>
            ) : null}
            {hasTried && !isValid ? (
              <FieldError>
                Type a port number from {MIN_PORT} to {MAX_PORT}.
              </FieldError>
            ) : (
              <FieldDescription>
                The port the app listens on inside the container. It does not
                have to be published.
              </FieldDescription>
            )}
          </Field>
        </FieldGroup>

        {open.isError ? (
          <Alert variant="destructive" className="mb-6">
            <AlertTitle>The preview was not opened</AlertTitle>
            <AlertDescription>{messageOf(open.error)}</AlertDescription>
          </Alert>
        ) : null}

        <DialogFooter>
          <Button type="button" variant="outline" onClick={onDone}>
            Cancel
          </Button>
          <Button type="submit" disabled={open.isPending}>
            {open.isPending ? <Spinner data-icon="inline-start" /> : null}
            Open preview
          </Button>
        </DialogFooter>
      </form>
    </DialogContent>
  )
}

function Opened({ preview, onDone }: { preview: Preview; onDone: () => void }) {
  return (
    <DialogContent>
      <DialogHeader className="pr-10">
        <DialogTitle>The preview is open</DialogTitle>
        <DialogDescription>
          Port {preview.port} of {preview.container_name} is reachable at this
          link. Treat the link like a password: it is the only thing that
          protects the app. Close the preview on the Previews page when you are
          done.
        </DialogDescription>
      </DialogHeader>

      <div className="my-6 flex flex-col gap-3">
        <p className="bg-muted px-3 py-2 font-mono text-xs wrap-anywhere">
          {preview.url}
        </p>
        <div className="flex flex-wrap gap-2">
          <CopyButton text={preview.url} label="Copy the preview link" />
          {/* It leaves Kaze, so it is a link and opens in its own tab. */}
          <a
            href={preview.url}
            target="_blank"
            rel="noreferrer"
            className={buttonVariants({ variant: "outline", size: "xs" })}
          >
            <RiExternalLinkLine data-icon="inline-start" />
            Open it
            <span className="sr-only"> in a new tab</span>
          </a>
        </div>
      </div>

      <DialogFooter>
        <Button onClick={onDone}>Done</Button>
      </DialogFooter>
    </DialogContent>
  )
}
