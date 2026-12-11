import { RefreshCwIcon } from "lucide-react"

import { messageOf } from "@/api/client"
import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
} from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { TableCell, TableRow } from "@/components/ui/table"

/** What a list shows when loading it failed: what went wrong, and a way on. */
export function LoadError({
  title,
  error,
  onRetry,
}: {
  title: string
  error: unknown
  onRetry?: () => void
}) {
  return (
    <Alert variant="destructive">
      <AlertTitle>{title}</AlertTitle>
      <AlertDescription>{messageOf(error)}</AlertDescription>
      {onRetry ? (
        <AlertAction>
          <Button variant="outline" size="sm" onClick={onRetry}>
            <RefreshCwIcon data-icon="inline-start" />
            Try again
          </Button>
        </AlertAction>
      ) : null}
    </Alert>
  )
}

/** Placeholder rows while a table loads, announced to screen readers once. */
export function LoadingRows({
  columns,
  rows = 4,
  label,
}: {
  columns: number
  rows?: number
  label: string
}) {
  return (
    <>
      {Array.from({ length: rows }, (_, row) => (
        <TableRow key={row} aria-hidden={row > 0}>
          {Array.from({ length: columns }, (_, column) => (
            <TableCell key={column}>
              {row === 0 && column === 0 ? (
                <span className="sr-only" role="status">
                  {label}
                </span>
              ) : null}
              <Skeleton className="h-4 w-full max-w-40" />
            </TableCell>
          ))}
        </TableRow>
      ))}
    </>
  )
}

/**
 * A quiet note for a refresh that failed while the page still has what it
 * loaded before: the page stays as it is, with an open form, and the next
 * refresh brings it up to date.
 */
export function RefreshFailed({ error }: { error: unknown }) {
  return (
    <p role="status" className="text-sm text-muted-foreground">
      Could not refresh: {messageOf(error)} What is shown may be out of date.
    </p>
  )
}
