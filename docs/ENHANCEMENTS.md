# Kaze: dashboard enhancements

Status: agreed, 2026-12-09. Every item is built. These are smaller changes than the phases in [PLAN-2.md](PLAN-2.md);
each item can be built and shipped on its own. Each says what is there today and what was decided. The
rules of [PLAN.md](PLAN.md) hold: every new operation declares its access and
audit, schema changes go in a new migration and need a human review, a
change to what a tunnel stream carries needs a new `tunnel.ProtocolVersion`,
and UI work follows `web/DESIGN.md`.

## Order

1. Item 1 (/login), item 7 (sidebar), item 5 (hidden environment), item 8
   (log search): small and visible.
2. Item 3 (log lines and range) with item 6 (Calendar and the audit filters).
3. Item 2, step A (terminal tabs and the timeout).
4. Item 4 (Edit container and the Images page).
5. Item 9 (agents of older versions keep working), before item 2 step B:
   step B is the first change to the protocol, and needs it.
6. Item 2, step B (terminals that survive a reload): the largest change.

## 1. A signed-in user who opens /login goes to the dashboard

**Status: built** (2026-12-09).

**Today.** `/login` has no check (`web/src/router.tsx`, `loginRoute`). A
signed-in user who opens it sees the sign-in form again.

**Decided.**

- `loginRoute` gets a `beforeLoad` that asks for the current user
  (`meQuery`). If that succeeds, it redirects to the `redirect` search value,
  or to `/` without one.
- The redirect target is only followed when it is a path on this site
  (starts with `/`, not `//`), the same check the form uses after a sign-in.
- A 401 shows the form as today. Any other error shows the form too, so a
  broken server never locks someone out of the sign-in page.
- `/setup/$token` is left alone: a setup link opened while signed in as
  someone else still works.

## 2. Terminals: tabs, a timeout, and shells that survive a reload

**Today.** The server terminal (`pages/server-terminal.tsx`) and the
container terminal (the Terminal tab of `pages/container.tsx`) each show one
session, which lives as long as the browser's connection. Kaze closes a
terminal that got no **input** for `KAZE_TERMINAL_IDLE` (default 30 minutes,
`internal/api/exec.go`).

### Step A: tabs and the timeout

**Status: built** (2026-12-09). The warning comes half way when
`KAZE_TERMINAL_IDLE` is under two minutes (its smallest value is one).

- A row of tabs above the terminal, "Terminal 1", "Terminal 2", …, and a "+"
  button, on both the server and the container terminal.
- Tabs that are not shown stay mounted and connected. On the container page
  they also stay connected while Logs or Details is shown.
- Closing a tab ends its shell. Closing the last one leaves an "Open a
  terminal" button.
- A tab whose shell ended (exit, timeout, agent offline) says so in its
  label and offers "Start again" in place.
- At most 5 tabs per page in this step (step B replaces this with a limit
  per user per server). Phone width: the tab row scrolls sideways.
- **Timeout.** The default stays 30 minutes and `KAZE_TERMINAL_IDLE` stays.
  Typing **or new output** now both count as activity, so a long build that
  prints as it goes is not killed. One minute before the end the terminal
  shows "Closing in 60 seconds. Press any key to keep it open."; a key resets
  the timer.

### Step B: shells that survive a reload

**Status: built** (2026-12-09), with `tunnel.ProtocolVersion` 2
(`tunnel.ProtocolKeepsShells`). No schema change: the shell's ID is the ID
of its `terminal_sessions` record. What the plan did not say:

- **The agent does the timing.** Kaze sends the idle limit when it opens a
  shell; the agent warns the attached window and ends the shell, attached
  or not. Typing and output both count as activity, as in step A. So a
  program that keeps printing, such as `top`, keeps its terminal open,
  until the 24 hours below are over. The line under the tabs says both.
- **The owner picks the idle limit** beside the tabs: the minutes a new
  terminal may go without activity, from 1 to 1440 (`idle_minutes`). The
  field starts with Kaze's own limit (`KAZE_TERMINAL_IDLE`, 30 minutes),
  which the server gives as `terminal_idle_minutes`. A terminal keeps the
  limit it was opened with; its line under the tabs says it. So that the
  limit is picked first, a page with none of your terminals opens none by
  itself: it shows the field and "Open a terminal".
- **One limit, connected or not.** A shorter limit while no window is
  connected was tried and dropped: it counted from the last activity, so
  a terminal that was quiet for that long ended the moment its connection
  dropped, on a reload or when Kaze restarted. With one limit a dropped
  connection changes nothing.
- **Every terminal ends 24 hours after it opened**, busy or not. Kaze's
  once-a-minute check ends it and the window says why
  (`{"type":"expired"}`); the line under the tabs says when.
- **Container shells run on the agent too**, through its Docker, so they
  survive the same way. Docker cannot end an exec, so the agent signals
  its process, after checking that the process belongs to the container.
- **One window at a time.** Opening a shell in a second window takes it
  over; the first says "This terminal was opened in another window" and
  offers "Reconnect here".
- **How Kaze keeps its list right.** It compares its records with the
  agent's list when an agent connects, when a user lists their shells,
  before it counts them for the limit, and once a minute. A record whose
  shell is gone is ended; a shell Kaze has no record of is ended on the
  agent. The once-a-minute check also ends the shells of owners who lost
  the permission or were disabled or deleted, and it runs at once after
  any change to a user, their access or a role.
- **A refused shell leaves no record.** The record is written once the
  agent has the shell, so a server with the terminal turned off still
  records nothing.
- **When Kaze starts** it no longer ends every open record: only those of
  removed servers and of the development server, whose shells run inside
  Kaze. An agent of protocol 1 that connects has all its records ended.
- **Removing a server** ends its shells first.
- **Superadmins** find everyone's open terminals on the server's page, with
  an End button. `GET /servers/{id}/terminals?everyone=true` lists them.
- **Everyone else** finds their own there: each one is a link to the page
  it is on (the server's terminal, or the Terminal tab of its container)
  and has an End button. A terminal page that can open no more, because
  the account's other terminals on the server are on other pages, says so
  under its tabs and links to that list.
- **Closing a tab** ends its shell (`DELETE /servers/{id}/terminals/{tid}`);
  leaving the page or reloading does not. A lost connection offers
  "Reconnect here". Closing a tab that lost its connection ends the shell
  too; closing one that another window took over does not, since the shell
  is in use there.
- **While the server is offline** a shell can be neither reconnected to nor
  ended. Kaze says that the server is offline, the tab keeps its shell and
  "Reconnect here", and the record stays open until the agent is back.
- **A shell is over when its own process exits**, also when a program it
  left in the background still has its terminal open (`some-server &`, then
  `exit`). The agent then closes the terminal, as closing a terminal window
  would. Without this such a shell could not be ended, and its agent could
  not stop or be upgraded.
- **The replayed output is marked.** After the kept output the agent sends
  a `replayed` frame, and the browser gets `{"type":"replayed"}`. Until
  then the browser's terminal sends nothing to the shell: programs such as
  vim ask the terminal questions in their output, and the terminal would
  answer the old ones again, as if typed.

A reload, leaving the page or a dropped connection no longer ends a shell. A
shell ends only when it times out, when its tab is closed, or for the
reasons below.

- **Where shells live.** The agent keeps each shell running with nobody
  attached, together with the last **256 KB** of its output. Kaze keeps the
  list of open shells (owner, server, container if any, started, last
  activity). This changes what the terminal stream carries, so it needs a new
  `tunnel.ProtocolVersion`. Agents of the old version keep today's
  behaviour until they are upgraded, and the dashboard says so on their
  terminals.
- **Also in the same protocol version** (backend review finding 2): the
  agent says when it has installed a Compose project's files on disk, and
  Kaze makes the new revision current only after that. Today it does so
  once the files are sent, so a server whose disk is full or whose folder
  cannot be written keeps an older revision than the database says. Old
  agents keep today's behaviour.
- **Reconnecting.** Only the user who opened a shell can reconnect to it,
  from any browser they are signed in on. Opening the terminal page shows
  their open shells on that server as tabs; the saved output is replayed
  first, then the shell continues live.
- **Limit.** At most **5 open shells per user per server**, container shells
  included. A sixth is refused with "Close one of your open terminals on this
  server first."
- **Timeout.** The step A timeout counts while nobody is attached too.
- **Ended at once** when the owner loses permission to open that terminal,
  or their account is disabled. Signing out does **not** end them; they can
  be picked up after signing in again, within the timeout.
- **Superadmins** see a list of everyone's open shells on a server (who,
  since when, which container) and can end any of them. They never see
  inside one and cannot reconnect to someone else's.
- **Audit.** Every reconnect is written to the audit log (who, which shell,
  from which IP), as opening one is today. Ending someone else's shell is
  written too.
- **Agent upgrades.** Upgrading an agent restarts it, which ends its shells.
  The Upgrade agent dialog says "3 open terminals on this server will end"
  and then goes ahead when confirmed.
- A container that stops or is removed ends the shells inside it.
- When Kaze itself restarts, the shells keep running on the agents and can
  be reconnected to once the agent is back.

## 3. Container logs: how many lines, a time range, and paging

**Status: built** (2026-12-09). Two things differ from the plan below:

- Docker's `tail` with `until` does not give the last lines before a time:
  it counts from the end of the whole log first. Kaze finds them itself
  (`internal/docker/stream.go`, `tailBefore`): it reads back an hour, then
  four times as far each time, until it has enough lines or reaches the
  container's start.
- In Live mode, Previous 1000 stops once 10 000 lines are on screen and says
  to pick a range instead: dropping the newest lines would break following.
  Between mode drops lines from the other end as planned.

**Today.** The log always opens with the newest 500 lines and follows live
(`features/log-viewer.tsx`, `TAIL = 500`; at most 5000 kept on screen). The
API takes `tail`, `since`, `follow` and `timestamps`
(`/servers/{id}/docker/containers/{cid}/logs`).

**Decided.** A toolbar above the log:

- **Lines:** 100, 500 (default), 1000, 5000, 10 000. No "All": a very large
  log freezes the browser tab, and a time range is the better tool.
- **Mode:** **Live** (default: the newest lines, then follow) or **Between**
  a start and an end date and time, picked with the Calendar of item 6 plus a
  time field. Between does not follow; it shows the lines of the range up to
  the line limit and says when the limit cut it short.
- **Previous 1000** adds the 1000 lines before the oldest one shown, above
  them. It works in both modes; in Live mode following goes on below.
- **Next 1000** adds the 1000 lines after the newest one shown. Between mode
  only: Live already has the newest.
- More than 10 000 lines on screen drops lines from the other end.
- **Timestamps:** on or off, shown in front of each line.
- The choices are kept in the page's URL (`?lines=1000&since=…&until=…`), so
  a link to "this container's log between 14:00 and 14:10" can be shared.

**Backend.** The same operation gets two query parameters; access and audit
stay as they are:

- `until` (date-time): Docker's `until`. With it, `follow` is ignored.
- `limit` (integer, at most 10 000): Kaze ends the stream after this many
  lines. Docker can give "the last N lines before a time" (`tail` with
  `until`) but not "the first N lines after a time", so Next 1000 is `since`
  plus `limit`.

Paging asks Docker for timestamps whether or not they are shown, and drops
lines at the edge that are already on screen (same timestamp and text).

## 4. Editing containers, and an Images page

**Status: built** (2026-12-09). The form is a page of its own
(`/servers/{id}/containers/{name}/edit`), and the Images page is at
`/servers/{id}/images`. Four things the plan did not say:

- An account without `container.view_env` gets the environment as `********`
  from the API, so for it the environment is shown but not editable: saving
  the stars would overwrite the real values.
- Without `container.publish_ports`, ports can still be bound to 127.0.0.1.
- A container with a tmpfs or another kind of mount keeps its mounts as they
  are: the form shows volumes and server folders only.
- An image with several names loses them one by one, and is deleted with the
  last: Docker refuses to delete such an image by its ID without force.

A Docker image cannot be changed: it is read-only, and a changed image is a
new build. What can be changed is a **container**. Docker does not change a
running container's settings either, so the container is replaced by a
changed copy. Kaze's API already does this
(`POST /servers/{id}/docker/containers/{cid}/recreate`, permission
`container.edit`, puts the old container back if the new one fails to
start), but the dashboard has no form for it.

### Edit container

- An "Edit" action on the container page opens a form with the current
  settings: image and tag, environment, published ports (needs
  `container.publish_ports`, as in the API), mounts, restart policy.
- **Environment** opens as rows of name and value, values hidden until
  "Show" (item 5). An "Edit as text" switch turns the rows into one field of
  `NAME=value` lines and back; changes carry over both ways. In text mode
  the whole field is hidden until "Show".
- Saving says first what happens: the container is replaced, data kept
  outside a volume is lost, it is offline for a few seconds.
- Containers that belong to a Compose project do not get the form: their
  next deploy would undo the change. The action links to the project's
  Compose file instead.

### Images page

A per-server **Images** page, using operations the API already has (list,
pull, tag, remove, prune):

- The list shows each image's name and tags, size, when it was made, and
  which containers use it.
- **Pull** an image by name, with the group's registry logins.
- **Remove** an image. An image that a container still uses is refused, and
  the message lists those containers. There is no force.
- **Remove unused** removes every image that no container uses, tagged ones
  included. It first shows the list and the space it frees and asks to
  confirm.

## 5. Environment values hidden until "Show"

**Status: built** (2026-12-09).

**Today.** Environment values are shown in plain text in three places: the
Details tab of a container (`pages/container.tsx`, "Environment"), the
`.env` field of the Compose editor (`features/compose-editor.tsx`), and the
saved `.env` in a Compose project's history (`pages/compose-project.tsx`).

**Decided.**

- Container environment: names shown, values replaced by `••••••`. "Show
  values" reveals them; "Hide" hides them again.
- Compose `.env` field and history: the text is not shown until "Show .env"
  is clicked. Editing needs it shown.
- Hidden again whenever the page is opened; the choice is not remembered.
- The Edit container form of item 4 hides values the same way.

This guards against eyes and screen sharing, not access: whoever may open
the page may still read the values, and the API returns them as today.

## 6. The shadcn Calendar for dates, and better audit filters

**Status: built** (2026-12-09). The list of actions comes from a new
operation, `GET /audit/actions`, which reads the `x-kaze-audit` values of the
spec Kaze runs with. It also lists `access.` and the operation's ID for each
read that needs a permission, which is what a refused read records.

**Today.** The audit log's "From" and "To" filters are browser date inputs
(`pages/audit.tsx`, `type="date"`), which look different in every browser.
The project has no Calendar or Popover component. The audit API filters by
`action`, but only by exact name, and the dashboard sets it only when an
action in a row is clicked.

**Decided.**

- Add shadcn's `calendar` and `popover` components (they bring
  `react-day-picker`). A `DatePicker` in `src/components` shows the chosen
  date on a button and opens the Calendar in a Popover; a range variant picks
  a start and an end in one Calendar. Every date input uses it;
  `web/DESIGN.md` says so.
- The audit log's two date inputs become one range picker.
- The audit log gets an **Action** filter: a dropdown of every action,
  grouped by area (Containers, Servers, Users, …), that can be typed in to
  search. A whole area can be picked too ("every container action").
- **Backend.** The `action` parameter of the audit list also takes an area,
  written `container.*`, which matches every action that starts with
  `container.`. The list of actions comes from the `x-kaze-audit` values of
  `api/openapi.yaml`, so it cannot drift from what Kaze records.

## 7. The sidebar marks the current page with the primary colour

**Status: built** (2026-12-09).

**Today.** The current page's item has the grey accent background and a
2 px stripe in the sidebar's text colour (`components/app-shell.tsx`).

**Decided.** The stripe and the item's icon use `--sidebar-primary` (the red
accent), on a faint tint of the same colour; the label keeps the normal text
colour. `web/DESIGN.md` gets the rule.

A fully red item with white text was considered and not taken: the light
text on `--sidebar-primary` is about 4.4:1 in the light theme and 3.5:1 in
the dark one, both under the 4.5:1 that small text needs.

## 8. Searching the log

**Status: built** (2026-12-09).

**Today.** The log has no search; the browser's own find works only on the
lines on screen and loses its place as new lines arrive.

**Decided.** A search field in the log toolbar; the `/` key, while the log
has focus, jumps to it.

- Matches are highlighted. "3 of 41" with previous and next buttons, and
  Enter / Shift+Enter, scrolls to each. Moving to a match stops following
  live until "Jump to newest".
- "Only matching lines" hides the rest.
- Plain text, upper and lower case alike. No regular expressions.
- It searches the lines on screen, up to the limit of item 3, and says how
  many it searched. To search further back, load more lines (Previous 1000)
  or pick a range first. Docker cannot search a log for Kaze.

## 9. Agents of older versions keep working

**Status: built** (2026-12-09). The range is `tunnel.MinProtocolVersion` to
`tunnel.ProtocolVersion`, and `hub.Protocol` gives the version of a
connected agent. Step B of item 2 is the first feature that checks it. A test pins the bytes of an upgrade stream, so a change that an
older agent could not follow fails. Two things the plan did not say:

- An agent **newer** than Kaze is turned away too. Kaze and the agent both
  say which is older, so the log says whether to upgrade Kaze or replace
  the agent.
- The dashboard already offers "Upgrade agent" whenever the agent's version
  differs from Kaze's, so it needed no change.

**Not needed before the first release:** no agent is in the field yet, so
the protocol can still change freely. It must be in place before the first
change to the protocol after the release, which is item 2 step B.

**Today.** Every agent sends its `tunnel.ProtocolVersion` when it connects.
Kaze accepts only its own version and turns any other away with "Upgrade
the agent" (`internal/api/handler_agent.go`). Upgrades travel over that
same connection, so an agent that is turned away cannot be upgraded from
the dashboard: someone has to replace the binary on every server by hand.

**Decided.**

- Kaze accepts a range of protocol versions, from a lowest one it still
  supports up to its own. It keeps the version each connected agent speaks.
- A feature that needs a newer protocol checks the agent's version first.
  With an older agent Kaze keeps the old behaviour, and the dashboard says
  what an upgrade would add ("Upgrade the agent to keep terminals open
  across reloads.").
- The upgrade stream never changes in a way an older agent cannot follow,
  so every agent that can connect can be upgraded with one click.
- Kaze stops supporting an old version only on purpose, by raising the
  lowest version in a release whose notes say so. Only agents below it are
  turned away.

**Not this item:** an agent whose new binary passes the checks of an
upgrade and then fails to run. It never connects, so the versions Kaze
accepts do not help it. Decided to leave it: the old binary is not kept,
and such a server is fixed by hand.
