import { useState, type FormEvent } from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { CopyIcon, PlusIcon } from "lucide-react"
import { toast } from "sonner"

import {
  api,
  can,
  messageOf,
  unwrap,
  type BackupDestination,
  type BackupDestinationRequest,
  type BackupDestinationUpdate,
  type Group,
  type Me,
} from "@/api/client"
import { backupDestinationsQuery, groupsQuery } from "@/api/queries"
import { LoadError, LoadingRows, RefreshFailed } from "@/components/states"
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
} from "@/components/ui/alert-dialog"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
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
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { Textarea } from "@/components/ui/textarea"

type Task =
  | { kind: "create" }
  | { kind: "edit"; destination: BackupDestination }
  | { kind: "key"; destination: BackupDestination; key: string }
  | { kind: "delete"; destination: BackupDestination }

/** Where a destination puts its backups, such as "kaze/ in shop on s3.example.com". */
export function placeText(destination: BackupDestination): string {
  const prefix = destination.prefix ? `${destination.prefix}/ in ` : ""

  return `${prefix}${destination.bucket} on ${destination.endpoint}`
}

function backupCount(count: number): string {
  if (count === 0) {
    return "No backups stored"
  }

  return count === 1 ? "1 backup stored" : `${count} backups stored`
}

/**
 * The buckets backups go to. Each belongs to a group, and holds the key
 * its backups are encrypted with; Kaze shows the secret half once.
 */
export function BackupDestinations({ me }: { me: Me }) {
  const destinations = useQuery(backupDestinationsQuery)
  const groups = useQuery(groupsQuery)
  const [task, setTask] = useState<Task | null>(null)

  const list = destinations.data ?? []
  const canAdd = can(me, "backup.manage")
  const groupName = (id: string) =>
    groups.data?.find((group) => group.id === id)?.name ?? ""

  const addButton = canAdd ? (
    <Button
      variant="outline"
      disabled={groups.isPending}
      onClick={() => setTask({ kind: "create" })}
    >
      {groups.isPending ? (
        <Spinner data-icon="inline-start" />
      ) : (
        <PlusIcon data-icon="inline-start" />
      )}
      Add destination
    </Button>
  ) : null

  return (
    <section
      aria-labelledby="destinations-heading"
      className="flex flex-col gap-4"
    >
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h2
            id="destinations-heading"
            className="font-heading text-lg font-semibold"
          >
            Destinations
          </h2>
          <p className="text-sm text-muted-foreground">
            S3-compatible buckets. Servers send their backups there directly.
          </p>
        </div>
        {list.length > 0 ? addButton : null}
      </div>

      {destinations.isRefetchError && destinations.data ? (
        <RefreshFailed error={destinations.error} />
      ) : null}

      {destinations.isError && !destinations.data ? (
        <LoadError
          title="The destinations could not be loaded"
          error={destinations.error}
          onRetry={() => void destinations.refetch()}
        />
      ) : destinations.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No destinations yet</EmptyTitle>
            <EmptyDescription>
              {canAdd
                ? "Add the bucket backups go to first. Amazon S3, Cloudflare R2, Backblaze B2 and MinIO all work."
                : "Someone who may manage backups adds the bucket they go to."}
            </EmptyDescription>
          </EmptyHeader>
          {addButton ? <EmptyContent>{addButton}</EmptyContent> : null}
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Bucket
              </TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Group
              </TableHead>
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {destinations.isPending ? (
              <LoadingRows columns={4} label="Loading destinations" />
            ) : (
              list.map((destination) => (
                <TableRow key={destination.id}>
                  <TableCell className="align-top font-medium whitespace-normal">
                    {destination.name}
                    <p className="font-normal break-all text-muted-foreground @xl/page:hidden">
                      {placeText(destination)}
                    </p>
                    <p className="font-normal text-muted-foreground">
                      {backupCount(destination.backups)}
                    </p>
                  </TableCell>
                  <TableCell className="hidden align-top break-all whitespace-normal text-muted-foreground @xl/page:table-cell">
                    {placeText(destination)}
                    <p className="mt-1 font-mono text-xs">
                      <span className="sr-only">Public key: </span>
                      {destination.recipient}
                    </p>
                  </TableCell>
                  <TableCell className="hidden align-top text-muted-foreground @3xl/page:table-cell">
                    {groupName(destination.group_id)}
                  </TableCell>
                  <TableCell className="w-px py-1 align-top">
                    {destination.can_manage ? (
                      <div className="flex justify-end gap-1">
                        <Button
                          variant="ghost"
                          size="sm"
                          onClick={() => setTask({ kind: "edit", destination })}
                        >
                          Edit
                          <span className="sr-only"> {destination.name}</span>
                        </Button>
                        <Button
                          variant="ghost"
                          size="sm"
                          onClick={() =>
                            setTask({ kind: "delete", destination })
                          }
                        >
                          Delete
                          <span className="sr-only"> {destination.name}</span>
                        </Button>
                      </div>
                    ) : null}
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      )}

      <Dialog
        open={task?.kind === "create" || task?.kind === "edit"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "create" || task?.kind === "edit" ? (
          <DestinationForm
            key={task.kind === "edit" ? task.destination.id : "new"}
            me={me}
            destination={task.kind === "edit" ? task.destination : undefined}
            groups={groups.data ?? []}
            onCreated={(destination, key) =>
              setTask({ kind: "key", destination, key })
            }
            onDone={() => setTask(null)}
          />
        ) : null}
      </Dialog>

      <AlertDialog open={task?.kind === "key"}>
        {task?.kind === "key" ? (
          <ShowKey
            destination={task.destination}
            secret={task.key}
            onDone={() => setTask(null)}
          />
        ) : null}
      </AlertDialog>

      <AlertDialog
        open={task?.kind === "delete"}
        onOpenChange={(isOpen) => !isOpen && setTask(null)}
      >
        {task?.kind === "delete" ? (
          <DeleteDestination
            destination={task.destination}
            onDone={() => setTask(null)}
          />
        ) : null}
      </AlertDialog>
    </section>
  )
}

function DestinationForm({
  me,
  destination,
  groups,
  onCreated,
  onDone,
}: {
  me: Me
  destination?: BackupDestination
  groups: Group[]
  onCreated: (destination: BackupDestination, key: string) => void
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  // The destination as the form opened it: a save says which version it
  // changes, so a change made by someone else meanwhile is not overwritten.
  const [read] = useState(destination)
  const groupItems = groups
    .filter((group) => can(me, "backup.manage", group.id))
    .map((group) => ({ value: group.id, label: group.name }))
  const [groupId, setGroupId] = useState(
    destination?.group_id ?? groupItems[0]?.value ?? ""
  )
  const [name, setName] = useState(destination?.name ?? "")
  const [endpoint, setEndpoint] = useState(destination?.endpoint ?? "")
  const [isSecure, setIsSecure] = useState(destination?.secure ?? true)
  const [region, setRegion] = useState(destination?.region ?? "")
  const [bucket, setBucket] = useState(destination?.bucket ?? "")
  const [prefix, setPrefix] = useState(destination?.prefix ?? "")
  const [accessKey, setAccessKey] = useState(destination?.access_key ?? "")
  const [secretKey, setSecretKey] = useState("")

  const isMoved =
    read !== undefined &&
    read.backups > 0 &&
    (endpoint.trim() !== read.endpoint || bucket.trim() !== read.bucket)

  const isComplete =
    groupId !== "" &&
    name.trim() !== "" &&
    endpoint.trim() !== "" &&
    bucket.trim() !== "" &&
    accessKey.trim() !== "" &&
    (destination !== undefined || secretKey !== "")

  const save = useMutation({
    mutationFn: async () => {
      const body: BackupDestinationRequest = {
        group_id: groupId,
        name: name.trim(),
        endpoint: endpoint.trim(),
        secure: isSecure,
        region: region.trim(),
        bucket: bucket.trim(),
        prefix: prefix.trim(),
        access_key: accessKey.trim(),
        secret_key: secretKey === "" ? undefined : secretKey,
      }

      if (read) {
        const update: BackupDestinationUpdate = {
          ...body,
          updated_at: read.updated_at,
        }
        const saved = await unwrap(
          api.PUT("/backup-destinations/{destinationId}", {
            params: { path: { destinationId: read.id } },
            body: update,
          })
        )

        return { destination: saved, key: undefined }
      }

      return unwrap(api.POST("/backup-destinations", { body }))
    },
    onSuccess: async (saved) => {
      // The key is shown straight from the answer: a slow or failed refetch
      // of the list must not keep it from the screen.
      if (saved.key) {
        onCreated(saved.destination, saved.key)
      } else {
        toast.success(`${saved.destination.name} saved`)
        onDone()
      }

      await queryClient.invalidateQueries({ queryKey: ["backups"] })
    },
  })

  function submit(event: FormEvent) {
    event.preventDefault()

    if (isComplete) {
      save.mutate()
    }
  }

  return (
    <DialogContent className="max-h-[90dvh] overflow-y-auto">
      <DialogHeader className="pr-10">
        <DialogTitle>
          {destination ? "Edit destination" : "Add a destination"}
        </DialogTitle>
        <DialogDescription>
          Kaze writes a small file to the bucket and deletes it again, to be
          sure the keys work, before it saves.
        </DialogDescription>
      </DialogHeader>

      <form id="destination-form" onSubmit={submit} noValidate>
        <FieldGroup className="gap-6">
          {save.isError ? (
            <Alert variant="destructive">
              <AlertTitle>The destination was not saved</AlertTitle>
              <AlertDescription>{messageOf(save.error)}</AlertDescription>
            </Alert>
          ) : null}

          <Field>
            <FieldLabel htmlFor="destination-name">Name</FieldLabel>
            <Input
              id="destination-name"
              autoFocus
              autoComplete="off"
              maxLength={64}
              placeholder="Offsite backups"
              value={name}
              onChange={(event) => setName(event.target.value)}
            />
          </Field>

          <Field>
            <FieldLabel htmlFor="destination-group">Group</FieldLabel>
            <Select
              items={groupItems}
              value={groupId}
              disabled={destination !== undefined}
              onValueChange={(value) => setGroupId(value as string)}
            >
              <SelectTrigger id="destination-group" className="w-full">
                <SelectValue placeholder="Choose a group" />
              </SelectTrigger>
              <SelectContent>
                <SelectGroup>
                  {groupItems.map((item) => (
                    <SelectItem key={item.value} value={item.value}>
                      {item.label}
                    </SelectItem>
                  ))}
                </SelectGroup>
              </SelectContent>
            </Select>
            <FieldDescription>
              {destination
                ? "A destination stays in its group."
                : "Plans for the servers of this group can use it."}
            </FieldDescription>
          </Field>

          <Field>
            <FieldLabel htmlFor="destination-endpoint">Endpoint</FieldLabel>
            <Input
              id="destination-endpoint"
              autoComplete="off"
              spellCheck={false}
              placeholder="s3.eu-central-1.amazonaws.com"
              value={endpoint}
              onChange={(event) => setEndpoint(event.target.value)}
            />
            <FieldDescription>
              The host name, with a port if it needs one.
            </FieldDescription>
          </Field>

          {isMoved ? (
            <Alert>
              <AlertTitle>The backups must be there too</AlertTitle>
              <AlertDescription>
                {read?.backups === 1
                  ? "1 backup is"
                  : `${read?.backups ?? 0} backups are`}{" "}
                stored at this destination. It saves a new endpoint or bucket
                only when the newest backup can be found there, so copy the
                files over first.
              </AlertDescription>
            </Alert>
          ) : null}

          <Field orientation="horizontal">
            <Checkbox
              id="destination-secure"
              checked={isSecure}
              onCheckedChange={(checked) => setIsSecure(checked === true)}
            />
            <FieldLabel
              htmlFor="destination-secure"
              className="font-normal tracking-normal normal-case"
            >
              Use HTTPS
            </FieldLabel>
          </Field>

          <div className="grid gap-6 sm:grid-cols-2">
            <Field>
              <FieldLabel htmlFor="destination-bucket">Bucket</FieldLabel>
              <Input
                id="destination-bucket"
                autoComplete="off"
                spellCheck={false}
                value={bucket}
                onChange={(event) => setBucket(event.target.value)}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="destination-region">Region</FieldLabel>
              <Input
                id="destination-region"
                autoComplete="off"
                spellCheck={false}
                placeholder="Optional"
                value={region}
                onChange={(event) => setRegion(event.target.value)}
              />
            </Field>
          </div>

          <Field>
            <FieldLabel htmlFor="destination-prefix">Folder</FieldLabel>
            <Input
              id="destination-prefix"
              autoComplete="off"
              spellCheck={false}
              placeholder="Optional, such as kaze"
              value={prefix}
              onChange={(event) => setPrefix(event.target.value)}
            />
            <FieldDescription>
              Backups go under this folder of the bucket.
            </FieldDescription>
          </Field>

          <div className="grid gap-6 sm:grid-cols-2">
            <Field>
              <FieldLabel htmlFor="destination-access-key">
                Access key
              </FieldLabel>
              <Input
                id="destination-access-key"
                autoComplete="off"
                spellCheck={false}
                value={accessKey}
                onChange={(event) => setAccessKey(event.target.value)}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="destination-secret-key">
                Secret key
              </FieldLabel>
              <Input
                id="destination-secret-key"
                type="password"
                autoComplete="new-password"
                placeholder={destination ? "Unchanged" : undefined}
                value={secretKey}
                onChange={(event) => setSecretKey(event.target.value)}
              />
              {destination ? (
                <FieldDescription>Leave it empty to keep it.</FieldDescription>
              ) : null}
            </Field>
          </div>
        </FieldGroup>
      </form>

      <DialogFooter>
        <Button type="button" variant="outline" onClick={onDone}>
          Cancel
        </Button>
        <Button
          type="submit"
          form="destination-form"
          disabled={save.isPending || !isComplete}
        >
          {save.isPending ? <Spinner data-icon="inline-start" /> : null}
          {save.isPending
            ? "Checking the bucket"
            : destination
              ? "Save destination"
              : "Add destination"}
        </Button>
      </DialogFooter>
    </DialogContent>
  )
}

/** The secret half of a new destination's key, shown this one time. */
function ShowKey({
  destination,
  secret,
  onDone,
}: {
  destination: BackupDestination
  secret: string
  onDone: () => void
}) {
  const [isStored, setIsStored] = useState(false)

  async function copy() {
    try {
      await navigator.clipboard.writeText(secret)
      toast.success("The key is copied")
    } catch {
      toast.error("The key could not be copied. Select it and copy it.")
    }
  }

  return (
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>Keep the key of {destination.name}</AlertDialogTitle>
        <AlertDialogDescription>
          Backups are encrypted with this key. Kaze keeps a copy, but if Kaze
          itself is lost, the backups can only be opened with yours. It is not
          shown again.
        </AlertDialogDescription>
      </AlertDialogHeader>
      <div className="flex flex-col gap-3">
        <Textarea
          readOnly
          aria-label="The key"
          className="min-h-28 font-mono text-xs break-all"
          value={secret}
          onFocus={(event) => event.target.select()}
        />
        <div>
          <Button variant="outline" onClick={() => void copy()}>
            <CopyIcon data-icon="inline-start" />
            Copy the key
          </Button>
        </div>
        <p className="text-sm text-muted-foreground">
          Its public half, which Kaze shows on the destination:{" "}
          <code className="font-mono text-xs break-all">
            {destination.recipient}
          </code>
        </p>
        <p className="text-sm text-muted-foreground">
          To open a backup by hand:{" "}
          <code className="font-mono text-xs break-all">
            age -d -i key.txt backup.tar.zst.age | zstd -d | tar -x
          </code>
        </p>
        <Field orientation="horizontal">
          <Checkbox
            id="key-stored"
            checked={isStored}
            onCheckedChange={(checked) => setIsStored(checked === true)}
          />
          <FieldContent>
            <FieldLabel
              htmlFor="key-stored"
              className="font-normal tracking-normal normal-case"
            >
              I keep the key somewhere safe, away from Kaze
            </FieldLabel>
          </FieldContent>
        </Field>
      </div>
      <AlertDialogFooter>
        <AlertDialogAction disabled={!isStored} onClick={onDone}>
          Done
        </AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  )
}

function DeleteDestination({
  destination,
  onDone,
}: {
  destination: BackupDestination
  onDone: () => void
}) {
  const queryClient = useQueryClient()
  const [typed, setTyped] = useState("")
  const isConfirmed = typed.trim() === destination.name

  const remove = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/backup-destinations/{destinationId}", {
          params: { path: { destinationId: destination.id } },
        })
      ),
    onSuccess: async () => {
      toast.success(`${destination.name} deleted`)
      onDone()
      await queryClient.invalidateQueries({ queryKey: ["backups"] })
    },
    onError: (error) => {
      toast.error(`${destination.name} was not deleted`, {
        description: messageOf(error),
      })
      onDone()
    },
  })

  return (
    <AlertDialogContent>
      <AlertDialogHeader>
        <AlertDialogTitle>Delete {destination.name}?</AlertDialogTitle>
        <AlertDialogDescription>
          Kaze forgets the bucket and its list of the{" "}
          {destination.backups === 1
            ? "1 backup"
            : `${destination.backups} backups`}{" "}
          there. Kaze&rsquo;s copy of the key goes with it: the files stay in
          the bucket, but only your own copy of the key opens them after this. A
          destination a plan still uses cannot be deleted.
        </AlertDialogDescription>
      </AlertDialogHeader>
      <Field>
        <FieldLabel htmlFor="delete-destination-name">
          Type {destination.name} to delete it
        </FieldLabel>
        <Input
          id="delete-destination-name"
          autoComplete="off"
          spellCheck={false}
          value={typed}
          onChange={(event) => setTyped(event.target.value)}
        />
      </Field>
      <AlertDialogFooter>
        <AlertDialogCancel>Keep it</AlertDialogCancel>
        <AlertDialogAction
          variant="destructive"
          disabled={remove.isPending || !isConfirmed}
          onClick={() => remove.mutate()}
        >
          Delete destination
        </AlertDialogAction>
      </AlertDialogFooter>
    </AlertDialogContent>
  )
}
