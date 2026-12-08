import { useQuery, useSuspenseQuery } from "@tanstack/react-query"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import { toast } from "sonner"

import { api, can, messageOf, unwrap, type Preview } from "@/api/client"
import { meQuery, previewsQuery } from "@/api/queries"
import { CopyButton } from "@/components/copy-button"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows } from "@/components/states"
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
import { Button } from "@/components/ui/button"
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { dateTime } from "@/lib/format"
import { usePageTitle } from "@/lib/use-page-title"

const COLUMNS = 5

/** Every open preview: which app is reachable by which link. */
export function PreviewsPage() {
  usePageTitle("Previews")

  const { data: me } = useSuspenseQuery(meQuery)

  if (!can(me, "preview.view")) {
    return (
      <>
        <PageHeader title="Previews" />
        <NotAllowed>
          Your account may not see previews. A Kaze administrator can give you a
          role that includes them.
        </NotAllowed>
      </>
    )
  }

  return <PreviewList />
}

function PreviewList() {
  const { data: me } = useSuspenseQuery(meQuery)
  const previews = useQuery(previewsQuery)
  const list = previews.data?.previews ?? []

  return (
    <>
      <PageHeader
        title="Previews"
        description="Links to web apps in containers. Anyone who has a link can open it, without logging in, until the preview is closed here."
      />

      {previews.data && !previews.data.is_enabled ? (
        <Alert className="mb-4">
          <AlertTitle>Previews are not set up on this Kaze</AlertTitle>
          <AlertDescription>
            None can be opened until whoever runs Kaze sets KAZE_PREVIEW_DOMAIN.
            The README of the deployment says how.
          </AlertDescription>
        </Alert>
      ) : null}

      {previews.isError ? (
        <LoadError
          title="The previews could not be loaded"
          error={previews.error}
          onRetry={() => void previews.refetch()}
        />
      ) : previews.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>No open previews</EmptyTitle>
            <EmptyDescription>
              A preview is opened from a container's page, with the Preview
              button.
            </EmptyDescription>
          </EmptyHeader>
        </Empty>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>App</TableHead>
              <TableHead className="hidden @3xl/page:table-cell">
                Link
              </TableHead>
              <TableHead className="hidden @xl/page:table-cell">
                Opened
              </TableHead>
              <TableHead>
                <span className="sr-only">Link actions</span>
              </TableHead>
              <TableHead>
                <span className="sr-only">Close</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {previews.isPending ? (
              <LoadingRows columns={COLUMNS} label="Loading previews" />
            ) : (
              list.map((preview) => (
                <TableRow key={preview.id}>
                  <TableCell>
                    <Link
                      to="/servers/$serverId/containers/$containerId"
                      params={{
                        serverId: preview.server_id,
                        containerId: preview.container_name,
                      }}
                      className="inline-flex items-center font-medium underline-offset-4 hover:underline max-sm:min-h-11"
                    >
                      {preview.container_name}
                    </Link>
                    <span className="block text-xs text-muted-foreground">
                      port {preview.port} on {preview.server_name}
                    </span>
                  </TableCell>
                  <TableCell className="hidden max-w-96 truncate font-mono text-xs text-muted-foreground @3xl/page:table-cell">
                    {preview.url || "No link: previews are turned off"}
                  </TableCell>
                  <TableCell className="hidden text-muted-foreground @xl/page:table-cell">
                    {dateTime(preview.created_at)}
                  </TableCell>
                  <TableCell className="w-px py-1">
                    {preview.url ? (
                      <CopyButton
                        text={preview.url}
                        label={`Copy the link to ${preview.container_name}, port ${preview.port}`}
                      />
                    ) : null}
                  </TableCell>
                  <TableCell className="w-px py-1 text-right">
                    {can(me, "preview.remove", preview.group_id) ? (
                      <ClosePreview preview={preview} />
                    ) : null}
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

function ClosePreview({ preview }: { preview: Preview }) {
  const queryClient = useQueryClient()

  const close = useMutation({
    mutationFn: () =>
      unwrap(
        api.DELETE("/previews/{pid}", { params: { path: { pid: preview.id } } })
      ),
    onSuccess: async () => {
      toast.success(`The preview of ${preview.container_name} is closed`)
      await queryClient.invalidateQueries({ queryKey: ["previews"] })
    },
    onError: (error) => {
      toast.error("The preview was not closed", {
        description: messageOf(error),
      })
    },
  })

  return (
    <AlertDialog>
      <AlertDialogTrigger
        render={<Button variant="ghost" size="sm" disabled={close.isPending} />}
      >
        Close
        <span className="sr-only">
          {" "}
          the preview of {preview.container_name}, port {preview.port}
        </span>
      </AlertDialogTrigger>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>
            Close the preview of {preview.container_name}?
          </AlertDialogTitle>
          <AlertDialogDescription>
            The link stops working at once, for everyone who has it. The
            container itself is not touched. Opening a preview again gives a new
            link.
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>Keep it open</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            onClick={() => close.mutate()}
          >
            Close preview
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
