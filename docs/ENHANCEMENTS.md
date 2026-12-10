# Kaze: dashboard enhancements

Status: agreed, 2026-12-10. Both items are built (2026-12-10). The earlier list of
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
