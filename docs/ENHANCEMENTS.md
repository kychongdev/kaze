# Kaze: dashboard enhancements

Status: proposed, 2026-12-09. Nothing here is built yet. These are smaller
changes to the dashboard than the phases in [PLAN-2.md](PLAN-2.md); each can
be built and shipped on its own. Each item says what is there today, what
changes, and the decisions taken. The rules of [PLAN.md](PLAN.md) hold:
every new operation declares its access and audit, and UI work follows
`web/DESIGN.md`.

Suggested order, smallest and most visible first: 1, 7, 5, 8, then 3 with 6,
then 2, then 4.

## 1. A signed-in user who opens /login goes to the dashboard

**Today.** `/login` has no check (`web/src/router.tsx`, `loginRoute`). A
signed-in user who opens it sees the sign-in form again.

**Change.** `loginRoute` gets a `beforeLoad` that asks for the current user
(`meQuery`). If that succeeds, it redirects to the `redirect` search value,
or to `/` without one. A 401 shows the form as today; any other error shows
the form too, so a broken server never locks someone out of the sign-in
page.

- The redirect target is only followed when it is a path on this site
  (starts with `/`, not `//`). The same check the form uses after a sign-in.
- `/setup/$token` is left alone: a setup link opened while signed in as
  someone else must still work.

## 2. More than one terminal at a time, in tabs

**Today.** The server terminal (`pages/server-terminal.tsx`) and the
container terminal (the Terminal tab of `pages/container.tsx`) each show one
session.

**Change.** A row of tabs above the terminal: "Terminal 1", "Terminal 2", …
and a "+" button. Each tab is its own session with its own connection, so
the backend does not change: Kaze already records each session on its own in
the terminal record and the audit log.

- Tabs that are not shown stay mounted and connected; switching tabs does
  not end a session. Closing a tab ends its session; closing the last one
  leaves an "Open a terminal" button.
- At most 5 tabs per page, so one browser cannot hold dozens of shells open
  on a server by accident.
- A tab whose session ended (exit, idle timeout, agent offline) says so in
  its label and offers "Start again" in place.
- Tabs live as long as the page. A reload or leaving the page ends them all,
  as today. Reattaching to a running shell after a reload is not part of
  this.
- Phone width: the tab row scrolls sideways.

## 3. Container logs: how many lines, and a time range

**Today.** The log always opens with the newest 500 lines and follows live
(`features/log-viewer.tsx`, `TAIL = 500`; at most 5000 kept on screen). The
API already takes `tail` and `since`
(`/servers/{id}/docker/containers/{cid}/logs`).

**Change.** A toolbar above the log:

- **Lines:** 100, 500 (default), 1000, 5000, 10 000. It sets `tail` and how
  many lines are kept on screen. More than 10 000 is not offered: the
  browser slows down, and a time range is the better tool.
- **Range:** "Live" (default: newest lines, then follow) or "Between" a start
  and an end, picked with the date picker of item 6 plus a time. With a
  range the log does not follow; it shows the lines in the range, up to the
  line limit, and says when the limit cut it short.
- **Timestamps:** on or off, shown in front of each line.

The API gets one new query parameter, `until` (Docker's `until`, a
date-time), on the same operation; access and audit stay as they are. When
`until` is given, `follow` is ignored.

The choices are kept in the page's URL (`?lines=1000&since=…&until=…`), so a
link to "the log of this container between 14:00 and 14:10" can be shared.

## 4. Changing settings: containers, not images

**What was asked.** "In Docker image, is it possible to change the
settings."

**What is possible.** A Docker image cannot be changed: it is read-only, and
a changed image is a new build. What can be changed is a **container**: its
image or tag, environment, ports, mounts and restart policy. Docker does not
change these on a running container either, so the container is replaced by
a changed copy. Kaze's API already does exactly this
(`POST /servers/{id}/docker/containers/{cid}/recreate`, permission
`container.edit`, puts the old container back if the new one fails to start),
but the dashboard has no form for it.

**Change.** An "Edit" action on the container page, which opens a form with
the container's current settings:

- image and tag; environment (masked as in item 5); published ports (needs
  `container.publish_ports`, as in the API); mounts; restart policy.
- Saving explains what happens first: the container is replaced, data kept
  outside a volume is lost, it is offline for a few seconds.
- Containers that belong to a Compose project do not get the form. Their
  next deploy would undo the change, so the action links to the project's
  Compose file instead.

**Also noticed.** The dashboard has no Images page, though the API lists,
pulls, tags, removes and prunes images. A per-server Images page (list with
size and which containers use each image, pull, remove, prune unused) fits
here and uses only operations that exist.

## 5. Environment values hidden until "Show" is clicked

**Today.** Environment values are shown in plain text in three places: the
Details tab of a container (`pages/container.tsx`, "Environment"), the
`.env` field of the Compose editor (`features/compose-editor.tsx`), and the
saved `.env` in a Compose project's history (`pages/compose-project.tsx`).

**Change.** Each of the three starts hidden, with a "Show" button:

- Container environment: names shown, values replaced by `••••••`. "Show
  values" reveals all of them; "Hide" hides them again.
- Compose `.env` field and history: the text is not shown until "Show .env"
  is clicked. Editing needs it shown.
- Hidden again whenever the page is opened. The choice is not remembered.

This is protection against eyes and screen sharing, not access control:
whoever may open the page may still read the values, and the API returns
them as today. The new container form of item 4 uses the same masking.

## 6. Dates are picked with the shadcn Calendar

**Today.** The audit log's "From" and "To" filters are browser date inputs
(`pages/audit.tsx`, `type="date"`), which look different in every browser.
The project has no Calendar or Popover component yet.

**Change.** Add shadcn's `calendar` and `popover` components (they bring
`react-day-picker`). A small `DatePicker` in `src/components` shows the
chosen date on a button and opens the Calendar in a Popover; a range variant
picks a start and an end in one Calendar.

- The audit log's two inputs become one range picker.
- The log range of item 3 uses it, with a time field next to each date.
- Every later date input uses it. `web/DESIGN.md` says so.

## 7. The sidebar marks the current page with the primary colour

**Today.** The current page's item has the grey accent background and a
2 px stripe in the sidebar's text colour (`components/app-shell.tsx`).

**Change.** The stripe and the item's icon use `--sidebar-primary` (the red
accent), on a faint tint of the same colour; the label keeps the normal text
colour.

A fully red item with white text was considered and not taken: the light
text on `--sidebar-primary` is about 4.4:1 in the light theme and 3.5:1 in
the dark one, both under the 4.5:1 that small text needs. The stripe, icon and tint carry the colour without that
problem. `web/DESIGN.md` gets the rule.

## 8. Searching the log

**Today.** The log has no search; the browser's own find works only on the
lines on screen and loses its place as new lines arrive.

**Change.** A search field in the log toolbar (and the `/` key, while the
log has focus, jumps to it):

- Matches are highlighted; "3 of 41" with previous and next buttons, and
  Enter / Shift+Enter, scrolls to each. Moving to a match stops following
  live until "Jump to newest".
- "Only matching lines" hides the rest.
- Case-insensitive plain text. Regular expressions are not part of this.
- It searches the lines Kaze has loaded, up to the limit of item 3. To
  search further back, pick more lines or a range first; the field says how
  many lines it searched. Docker cannot search a log for Kaze, so a search
  of a whole large log would mean downloading all of it.
