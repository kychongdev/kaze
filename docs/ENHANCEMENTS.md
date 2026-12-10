# Kaze: dashboard enhancements

Status: agreed, 2026-12-10. Items 1 and 2 are built (2026-12-10); items 3, 4 and 5 were added the same day and are not built. The earlier list of
enhancements was all built and is in git history (before this file was
rewritten). These are smaller changes than the phases in [PLAN-2.md](PLAN-2.md);
each item can be built and shipped on its own. Each says what is there today,
what to change, and a recommendation. The rules of [PLAN.md](PLAN.md) hold:
every new operation declares its access and audit, schema changes go in a new
migration and need a human review, a change to what a tunnel stream carries
needs a new `tunnel.ProtocolVersion`, and UI work follows `web/DESIGN.md`.

## Order

1. Item 1 (timestamps on by default): one line, visible at once.
2. Item 2 (the shadcn time picker for the log range).
3. Item 3 (the container list grouped by Compose project): dashboard only.
4. Item 4 (a Volumes page per server): before item 5, and before phase 14 of
   PLAN-2.md shows backups, which belong on this page.
5. Item 5 (a Networks page per server).

## 1. Log timestamps ticked by default

Today: the container log viewer (`web/src/features/log-viewer.tsx`) has a
"Timestamps" checkbox, unticked when the page opens. The choice lives in the
URL as `stamps=true` (`web/src/lib/log-view.ts`); with no `stamps` in the URL
the times are hidden. Docker's timestamps are always fetched (paging needs
them), so showing them costs nothing.

Change: show the times when the URL says nothing. Unticking writes
`stamps=false` to the URL, so a shared link still opens the way it was sent.
`log-view.ts` and its test change to read `stamps` as "shown unless false".

Recommendation: do it as described.

## 2. The shadcn time picker for the log range

Today: the log range "From" and "To" fields (`MomentField` in
`web/src/features/log-viewer.tsx`) are a `DatePicker` (a shadcn calendar in a
popover) next to an `<Input type="time" step={1}>`. That is close to shadcn's
own time picker (the "Time Picker" example of the Date Picker docs,
`date-picker-time.tsx`), but not the same: ours still shows the browser's
clock button inside the field, and has no "Date" and "Time" labels over the
two parts.

Change: follow shadcn's example.

- The time input gets shadcn's classes: `appearance-none bg-background
  [&::-webkit-calendar-picker-indicator]:hidden
  [&::-webkit-calendar-picker-indicator]:appearance-none`. The time is typed,
  to the second; the browser's clock popup is gone.
- The two parts sit side by side, each with its own small label ("Date",
  "Time") under the field's name ("From", "To"), and wrap under each other on
  a phone.
- Times stay local, as today; the API still gets UTC.
- `web/DESIGN.md` Dates says the time beside a date is shadcn's time picker:
  a time input to the second, without the browser's clock button.

Recommendation: do it as described. No new component is needed.

## 3. The container list grouped by Compose project

Today: the container table on a server's page (`web/src/pages/server.tsx`)
is one flat list in the order the API gives. It does not show which Compose
project a container belongs to, so the containers of three projects and the
ones started by hand are mixed. The list already knows the project: every
container in the API's answer has `project` (empty when it has none), so no
API change is needed.

Change: keep the one table and group its rows.

- Containers without a project come first, with no heading. They are the ones
  acted on from this list.
- Then each project, by name, under a heading row: the project's name as a
  link to its page (for those with `compose.view`; plain text otherwise) and a
  count in words, "4 running" or "3 running, 1 stopped". The count is text,
  not only a colour.
- A heading row folds and unfolds its project. It is a real button with
  `aria-expanded`, reached and used by keyboard. Which projects are folded is
  kept in the URL, so a reload and a shared link open the same way. Everything is unfolded at first.
- The filter and "Hide stopped" work as today, on the containers. A project
  with no container left is not shown, heading included. A filter that
  matches a project's name shows all of that project. While a filter is
  typed, folded projects that have a match are shown unfolded.
- The count on a heading is of the whole project, not of what the filter left.
- A server with no Compose project looks exactly as it does today: no
  headings.
- On a phone the heading row keeps the name and the count, like other rows
  keep the name and the state (`web/DESIGN.md`).

Not in this item: actions on a heading row (restart or stop a whole project).
Those are on the project's page, where the run and its output are shown.

Recommendation: do it as described. One table keeps "is anything down on
this server?" to one look; two lists would make it two. A "Project" column
alone would leave a project's rows scattered, and is the first column to go
on a narrow screen.

Done when: a server with two projects and two plain containers shows the
plain ones first and each project under its heading, a folded project stays
folded after a reload, and `make web-check` passes.

## 4. A Volumes page per server

Today: the API lists, shows, creates, removes and prunes volumes
(`/servers/{id}/docker/volumes`, permissions `volume.view`, `volume.create`,
`volume.remove`, `system.prune`), and the dashboard uses none of it. There is
no Volumes page. A container's Details tab names its mounts as plain text
(`web/src/pages/container.tsx`), so "which volumes are on this server, and is
this one used by anything?" cannot be answered from the dashboard.

Change: a page per server, like Images.

- **Where.** `/servers/$serverId/volumes`, opened by a "Volumes" button on
  the server's page next to Compose and Images, shown to those with
  `volume.view` for the server's group. Volumes belong to one server's
  Docker; there is no list across servers.
- **The table.** Name, the containers that use it (names, each a link to the
  container), driver, created, size. A volume no container uses says
  "Unused" in words. A filter by name and "Only unused", kept in the URL.
- **The API needs two more facts.** `Volume` has neither today:
  - `containers`: the names of the containers that mount it, running or
    stopped, as `Image` already has `containers`. Always sent.
  - `size`: bytes, only when asked with `?size=true`. Docker measures sizes
    with a slow call (`/system/df`) that walks every volume's files, so the
    page loads without sizes and fetches them after, showing "Measuring…" in
    the column meanwhile. A driver that gives no size shows "Not known".
  After changing `api/openapi.yaml`: `make generate`, and `npm run generate`
  in `web/`.
- **Remove**, for those with `volume.remove`: a confirmation that names the
  volume and says its data is gone for good. A volume that containers use
  cannot be removed; the dialog names them instead of offering "force".
- **Create**, for those with `volume.create`: a name, and the driver for
  those who need one.
- **Remove unused volumes**, for those with `system.prune`: it lists what
  would go, by name and size, before anything is removed, as the cleanup
  preview does.
- **From the container.** On the Details tab a mount that is a named volume
  links to this page with that volume shown. A host folder stays plain text.
- **Kaze's own volumes** (the reference deployment's database volume, where
  Kaze manages its own host) are marked and cannot be removed here, as Kaze's
  own containers are protected (PLAN.md, section 9).

Not in this item: looking at the files inside a volume. PLAN.md leaves
copying files in and out of containers out of scope, and this is the same
door. Backups and "Restore" come to this page with phase 14.

Recommendation: do it as described, before item 5. Volumes hold the data.

Done when: a server's Volumes page lists its volumes with the containers
that use each, an unused one can be removed after a confirmation and one in
use cannot, and `make lint`, `make test-integration` and `make web-check`
pass.

## 5. A Networks page per server

Today: the API lists, shows, creates, removes and prunes networks and
connects and disconnects containers (`/servers/{id}/docker/networks`,
permissions `network.view`, `network.create`, `network.remove`,
`system.prune`), and the dashboard uses none of it. A container's Details tab
names its networks and addresses as plain text.

Change: a page per server, like item 4.

- **Where.** `/servers/$serverId/networks`, opened by a "Networks" button on
  the server's page, shown to those with `network.view`.
- **The table.** Name, driver, address range (`subnets`), "Internal" in words
  when it has no way out, and the number of containers on it. The list's
  answer gets `containers` (their names) for that; today only the single
  network's answer has them.
- **A network's row opens** to the containers on it, each with its address on
  this network and a link to the container. This is the question the page is
  for: "can these two reach each other?" Two containers can, by name, when
  they share a network that is not Docker's default `bridge`; the page says
  so in one line.
- **Docker's own networks** (`bridge`, `host`, `none`) are shown, marked as
  Docker's, and cannot be removed.
- **Remove**, for those with `network.remove`: only a network with no
  containers; otherwise the dialog names them.
- **Create**, for those with `network.create`: a name, "Internal", and
  optionally an address range.
- **Connect and disconnect**, for those with `network.create`, from the
  opened row: choose a container of this server to attach, or detach one. A
  container of a Compose project is not offered: its networks are set in the
  project's files, and the next deploy would undo the change. The row says so.
- **Remove unused networks**, for those with `system.prune`, with the list of
  what would go first.
- **From the container.** On the Details tab each network links to this page
  with that network opened.

Recommendation: do it as described, after item 4.

Done when: a server's Networks page lists its networks, opening one shows its
containers and their addresses, a container can be attached to and detached
from a network there, and `make lint`, `make test-integration` and
`make web-check` pass.
