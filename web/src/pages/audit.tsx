import { Fragment, useState } from "react"
import {
  useInfiniteQuery,
  useQuery,
  useSuspenseQuery,
} from "@tanstack/react-query"
import { useNavigate } from "@tanstack/react-router"
import { XIcon } from "lucide-react"

import { api, can, unwrap, type AuditEntry } from "@/api/client"
import { auditActionsQuery, meQuery } from "@/api/queries"
import { DateRangePicker } from "@/components/date-picker"
import { NotAllowed } from "@/components/not-allowed"
import { PageHeader } from "@/components/page-header"
import { LoadError, LoadingRows } from "@/components/states"
import { AuditResult } from "@/components/status"
import { Button } from "@/components/ui/button"
import {
  Empty,
  EmptyContent,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import {
  Combobox,
  ComboboxCollection,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxGroup,
  ComboboxInput,
  ComboboxItem,
  ComboboxLabel,
  ComboboxList,
} from "@/components/ui/combobox"
import { Field, FieldLabel } from "@/components/ui/field"
import { Spinner } from "@/components/ui/spinner"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import {
  actionGroups,
  actionLabel,
  isFiltered,
  momentsOf,
  type ActionGroup,
  type AuditFilter,
} from "@/lib/audit"
import { dateTime } from "@/lib/format"
import { usePageTitle } from "@/lib/use-page-title"

/** How many entries one request brings. */
const PAGE_SIZE = 100
const COLUMNS = 6

/** Who did what, newest first. The filter lives in the address, so a view can be shared. */
export function AuditPage({ filter }: { filter: AuditFilter }) {
  usePageTitle("Audit log")

  const { data: me } = useSuspenseQuery(meQuery)

  if (!can(me, "audit.view")) {
    return (
      <>
        <PageHeader title="Audit log" />
        <NotAllowed>
          Your account may not read the audit log. A Kaze administrator can give
          you a role that includes it.
        </NotAllowed>
      </>
    )
  }

  return <AuditLog filter={filter} />
}

function AuditLog({ filter }: { filter: AuditFilter }) {
  const navigate = useNavigate()
  const [openId, setOpenId] = useState<number>()

  const entries = useInfiniteQuery({
    queryKey: ["audit", filter],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/audit", {
          params: {
            query: {
              user_id: filter.user,
              action: filter.action,
              ...momentsOf(filter),
              before_id: pageParam,
              limit: PAGE_SIZE,
            },
          },
        })
      ),
    initialPageParam: undefined as number | undefined,
    // A full page means there may be older entries behind it.
    getNextPageParam: (page) =>
      page.length === PAGE_SIZE ? page[page.length - 1].id : undefined,
  })

  const list = entries.data?.pages.flat() ?? []
  const setFilter = (next: AuditFilter) =>
    void navigate({ to: "/audit", search: next, replace: true })

  // The address only knows the user's ID; an entry of theirs knows the email.
  const filteredEmail = filter.user
    ? list.find((entry) => entry.user_id === filter.user)?.user_email
    : undefined

  return (
    <>
      <PageHeader
        title="Audit log"
        description="Every change made through Kaze and every sign-in, newest first. Entries cannot be edited or removed."
      />

      <div className="mb-4 flex flex-wrap items-end gap-x-6 gap-y-3">
        <Field className="w-full gap-1 sm:w-72">
          <FieldLabel htmlFor="audit-dates">Dates</FieldLabel>
          <DateRangePicker
            id="audit-dates"
            value={{ from: filter.from, to: filter.to }}
            onChange={(range) => setFilter({ ...filter, ...range })}
          />
        </Field>
        <Field className="w-full gap-1 sm:w-72">
          <FieldLabel htmlFor="audit-action">Action</FieldLabel>
          <ActionFilter
            id="audit-action"
            value={filter.action}
            onChange={(action) => setFilter({ ...filter, action })}
          />
        </Field>

        {filter.user ? (
          <Narrowed
            label="User"
            value={filteredEmail ?? "one user"}
            onClear={() => setFilter({ ...filter, user: undefined })}
          />
        ) : null}
      </div>

      {entries.isError && list.length === 0 ? (
        <LoadError
          title="The audit log could not be loaded"
          error={entries.error}
          onRetry={() => void entries.refetch()}
        />
      ) : entries.isSuccess && list.length === 0 ? (
        <Empty className="border">
          <EmptyHeader>
            <EmptyTitle>
              {isFiltered(filter) ? "Nothing matches" : "Nothing recorded yet"}
            </EmptyTitle>
            <EmptyDescription>
              {isFiltered(filter)
                ? "No entry fits these filters."
                : "Entries appear here as people sign in and change things."}
            </EmptyDescription>
          </EmptyHeader>
          {isFiltered(filter) ? (
            <EmptyContent>
              <Button variant="outline" onClick={() => setFilter({})}>
                Show everything
              </Button>
            </EmptyContent>
          ) : null}
        </Empty>
      ) : (
        <>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="hidden @xl/page:table-cell">
                  When
                </TableHead>
                <TableHead className="hidden @xl/page:table-cell">
                  Who
                </TableHead>
                <TableHead>Action</TableHead>
                <TableHead className="hidden @3xl/page:table-cell">
                  On
                </TableHead>
                <TableHead>Result</TableHead>
                <TableHead>
                  <span className="sr-only">More</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {entries.isPending ? (
                <LoadingRows columns={COLUMNS} label="Loading the audit log" />
              ) : (
                list.map((entry) => (
                  <Fragment key={entry.id}>
                    <TableRow>
                      <TableCell className="hidden text-muted-foreground @xl/page:table-cell">
                        {dateTime(entry.at)}
                      </TableCell>
                      <TableCell className="hidden @xl/page:table-cell">
                        <Who
                          entry={entry}
                          onPick={(user) => setFilter({ ...filter, user })}
                        />
                      </TableCell>
                      <TableCell>
                        <button
                          type="button"
                          className="inline-flex items-center font-mono text-xs underline-offset-4 hover:underline max-sm:min-h-11"
                          title="Show only this action"
                          onClick={() =>
                            setFilter({ ...filter, action: entry.action })
                          }
                        >
                          {entry.action}
                          <span className="sr-only">
                            : show only this action
                          </span>
                        </button>
                        {/* A narrow page has no room for a column of times. */}
                        <span className="block text-xs text-muted-foreground @xl/page:hidden">
                          {dateTime(entry.at)}
                        </span>
                      </TableCell>
                      <TableCell className="hidden max-w-48 truncate text-muted-foreground @3xl/page:table-cell">
                        {entry.target}
                      </TableCell>
                      <TableCell>
                        <AuditResult result={entry.result} />
                      </TableCell>
                      <TableCell className="w-px py-1 text-right">
                        <Button
                          variant="ghost"
                          size="sm"
                          aria-expanded={openId === entry.id}
                          aria-controls={`audit-${entry.id}`}
                          onClick={() =>
                            setOpenId(
                              openId === entry.id ? undefined : entry.id
                            )
                          }
                        >
                          {openId === entry.id ? "Less" : "More"}
                          <span className="sr-only">
                            {" "}
                            about {entry.action} at {dateTime(entry.at)}
                          </span>
                        </Button>
                      </TableCell>
                    </TableRow>
                    {openId === entry.id ? (
                      <TableRow
                        id={`audit-${entry.id}`}
                        className="hover:bg-transparent"
                      >
                        <TableCell
                          colSpan={COLUMNS}
                          className="bg-muted/40 whitespace-normal"
                        >
                          <Details entry={entry} />
                        </TableCell>
                      </TableRow>
                    ) : null}
                  </Fragment>
                ))
              )}
            </TableBody>
          </Table>

          <div className="mt-4 flex flex-wrap items-center gap-4 text-sm text-muted-foreground">
            {entries.hasNextPage ? (
              <Button
                variant="outline"
                disabled={entries.isFetchingNextPage}
                onClick={() => void entries.fetchNextPage()}
              >
                {entries.isFetchingNextPage ? (
                  <Spinner data-icon="inline-start" />
                ) : null}
                Load older entries
              </Button>
            ) : null}
            {entries.isSuccess ? (
              <p role="status">
                {list.length} {list.length === 1 ? "entry" : "entries"} shown
                {entries.hasNextPage ? "." : ". That is all of them."}
              </p>
            ) : null}
            {entries.isFetchNextPageError ? (
              <p role="alert" className="text-destructive">
                The older entries could not be loaded. Try again.
              </p>
            ) : null}
          </div>
        </>
      )}
    </>
  )
}

/**
 * Picks one action or a whole area, such as every container action. Typing
 * searches the list.
 */
function ActionFilter({
  id,
  value,
  onChange,
}: {
  id: string
  value: string | undefined
  onChange: (action: string | undefined) => void
}) {
  const actions = useQuery(auditActionsQuery)
  const groups = actionGroups(actions.data ?? [])

  return (
    <Combobox
      items={groups}
      value={value ?? null}
      onValueChange={(next: string | null) => onChange(next ?? undefined)}
      itemToStringLabel={actionLabel}
    >
      <ComboboxInput
        id={id}
        placeholder={
          actions.isError ? "The actions could not be loaded" : "Any action"
        }
        showClear={value !== undefined}
        className="w-full"
      />
      <ComboboxContent>
        <ComboboxEmpty>No action matches.</ComboboxEmpty>
        <ComboboxList>
          {(group: ActionGroup) => (
            <ComboboxGroup key={group.value} items={group.items}>
              <ComboboxLabel>{group.value}</ComboboxLabel>
              <ComboboxCollection>
                {(action: string) => (
                  <ComboboxItem
                    key={action}
                    value={action}
                    className={
                      action.endsWith(".*") ? undefined : "font-mono text-xs"
                    }
                  >
                    {actionLabel(action)}
                  </ComboboxItem>
                )}
              </ComboboxCollection>
            </ComboboxGroup>
          )}
        </ComboboxList>
      </ComboboxContent>
    </Combobox>
  )
}

/** Who did it. Picking them narrows the log to that person. */
function Who({
  entry,
  onPick,
}: {
  entry: AuditEntry
  onPick: (userId: string) => void
}) {
  const userId = entry.user_id

  // Nobody is signed in behind a refused sign-in with an unknown email, or
  // behind a change made with the kaze command on the server itself.
  if (!userId) {
    return (
      <span className="text-muted-foreground">
        {entry.user_email ||
          (entry.detail.source === "cli" ? "Command line" : "Not signed in")}
      </span>
    )
  }

  return (
    <button
      type="button"
      className="underline-offset-4 hover:underline"
      title="Show only this user"
      onClick={() => onPick(userId)}
    >
      {entry.user_email || "Deleted user"}
      <span className="sr-only">: show only this user</span>
    </button>
  )
}

/** One of the things the log is narrowed to, with a way to undo it. */
function Narrowed({
  label,
  value,
  onClear,
}: {
  label: string
  value: string
  onClear: () => void
}) {
  return (
    <p className="flex h-10 items-center gap-1 text-sm max-sm:h-11">
      <span className="text-muted-foreground">{label}:</span>
      <span className="max-w-56 truncate font-medium">{value}</span>
      <Button
        variant="ghost"
        size="icon-xs"
        aria-label={`Stop narrowing by ${label.toLowerCase()}`}
        onClick={onClear}
      >
        <XIcon />
      </Button>
    </p>
  )
}

/** Everything an entry holds, including what the table has no room for. */
function Details({ entry }: { entry: AuditEntry }) {
  const hasDetail = Object.keys(entry.detail).length > 0
  const facts: [label: string, value: string | undefined][] = [
    ["When", new Date(entry.at).toISOString()],
    [
      "Who",
      entry.user_email ||
        (entry.detail.source === "cli" ? "Command line" : undefined),
    ],
    ["From address", entry.ip],
    ["On", entry.target || undefined],
    ["Server", entry.server_id],
    ["Group", entry.group_id],
    ["Entry", String(entry.id)],
  ]

  return (
    <div className="flex flex-col gap-3 py-1">
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
        {facts.map(([label, value]) =>
          value ? (
            <Fragment key={label}>
              <dt className="text-muted-foreground">{label}</dt>
              <dd className="font-mono text-xs leading-5 wrap-anywhere">
                {value}
              </dd>
            </Fragment>
          ) : null
        )}
      </dl>
      {hasDetail ? (
        <pre className="bg-background p-3 font-mono text-xs wrap-anywhere whitespace-pre-wrap">
          {JSON.stringify(entry.detail, null, 2)}
        </pre>
      ) : null}
    </div>
  )
}
