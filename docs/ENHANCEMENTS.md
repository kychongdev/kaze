# Kaze: dashboard enhancements

Status: proposed, 2026-12-10. Nothing here is built yet. The earlier list of
enhancements was all built and is in git history (before this file was
rewritten). These are smaller changes than the phases in [PLAN-2.md](PLAN-2.md);
each item can be built and shipped on its own. Each says what is there today,
what to change, and a recommendation. The rules of [PLAN.md](PLAN.md) hold:
every new operation declares its access and audit, schema changes go in a new
migration and need a human review, a change to what a tunnel stream carries
needs a new `tunnel.ProtocolVersion`, and UI work follows `web/DESIGN.md`.

## Order

1. Item 1 (timestamps on by default): one line, visible at once.
2. Item 2 (a time picker for the log range).
3. Item 4, step A (say what "Remove unused" costs), then step B if it is still
   a problem.
4. Item 3 (busy shells stay open): needs an agent change and a protocol
   version.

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

## 2. A time picker for the log range

Today: the log range "From" and "To" fields are a `DatePicker` (a shadcn
calendar in a popover) next to a browser `<input type="time" step=1>`. The
time field looks different in every browser, and in some it is hard to type
seconds or to tell the field from the date button beside it.
`web/DESIGN.md` (Dates) asks for "a time field to the second" beside a date,
but does not say what that field looks like.

Change: one control per moment. The date button opens the calendar popover,
and under the calendar sit three small fields for hours, minutes and seconds
(24-hour, two digits each, arrow keys step them), with a "Now" button. The
button shows the whole moment, for example "10 Dec 2026, 14:05:09". shadcn has
no time picker of its own; this follows the shadcn "date and time picker"
pattern (Calendar plus inputs in one Popover) built from our own
`Calendar`, `Popover` and `Input`.

- Lives in `src/components/date-picker.tsx` as `DateTimePicker`, next to
  `DatePicker` and `DateRangePicker`.
- `log-viewer.tsx`'s `MomentField` uses it; the audit page's range stays
  days only.
- `web/DESIGN.md` Dates says a time beside a date is picked in the same
  popover, to the second, 24-hour.
- Times are local, as today; the API still gets UTC.

Recommendation: build `DateTimePicker` and use it for the log range only.

## 3. Long-running programs keep a terminal open

Today: a kept terminal ends after its idle limit (30 minutes by default) with
nothing typed and nothing printed (`internal/agent/shells.go`, `touch`). Output
counts, so `top` keeps the terminal open, but a long job that prints nothing
for a while does not: `sleep 3600`, a quiet backup, a `docker compose pull`
that waits, or `tail -f` on a quiet file are ended mid-run. The terminal says
"A program that keeps printing, such as top, keeps it open."
(`web/src/features/terminal.tsx`, `KeptOpen`).

Change, two steps:

- A. Words only, today's behaviour: "A program that keeps printing, such as
  top, keeps it open. A quiet one does not." Right away; no agent change.
- B. Behaviour: the agent treats a shell as busy while a program runs in its
  foreground, and does not end it for being idle. It checks the terminal's
  foreground process group (`tcgetpgrp` on the pty) against the shell's own
  process: when they differ, something is running. The day-long limit still
  ends it. The text then reads: "Any program still running, such as top or a
  long build, keeps it open." Needs a new `tunnel.ProtocolVersion`, since what
  the dashboard says depends on what the agent does; agents on an older
  version keep the old rule and the old words.

  A program left in the background (`cmd &`) or a shell waiting at its prompt
  is not busy. Without step B, `tmux` or `nohup` is the way to keep a quiet
  job alive.

Recommendation: A now, B next. B is what the user asked for, and it is what
people expect from "idle".

## 4. "Remove unused" images makes the server slow

Today: Images → "Remove unused" calls `POST /servers/{id}/docker/images/prune`
with `all: true`. Kaze sends one `ImagePrune` call to Docker
(`internal/docker/system.go`, `Prune`), the same as `docker image prune -a`,
and waits for the answer. Kaze itself does no work while it waits. Docker
then deletes every image no container uses: each layer is a folder of many
small files on disk, and deleting tens of gigabytes of them is heavy disk
work. On a small server that shows as a CPU spike (much of it waiting for the
disk), and other containers slow down until it ends. It runs once, then stops.

Change, two steps:

- A. Say so before it runs. The dialog names how many images and how much
  space, and adds: "Docker deletes them all at once. On a busy server this
  can slow the containers for a minute or more." No API change.
- B. Remove them gently. Instead of one prune, Kaze removes the unused images
  one by one (`ImageRemove`), with a short pause between them, and shows
  progress ("12 of 40 removed"). The same permission and audit
  (`system.prune`) apply, and the audit entry keeps the totals. It takes
  longer, but the disk is never flooded and it can be stopped halfway. The
  list of what to remove is worked out again on the server, not taken from
  the browser, so an image a container started using meanwhile is kept.

Not proposed: running Docker's own work at a lower priority. Kaze cannot set
the priority of dockerd's work from outside, and lowering dockerd's priority
would slow every container.

Recommendation: A now. B if the slowdown still matters after that; it is the
only fix that spreads the disk work out.
