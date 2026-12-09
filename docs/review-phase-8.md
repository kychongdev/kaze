# Review of phase 8 (alerts, email, agent upgrades)

Reviewed on 2026-12-08. Commits `77d9812..f9d736f` on `main`.

No serious bug was found. There are 4 medium findings and some small ones. No code was changed by this review.

Checks on the tree at `f9d736f`: `make lint`, `make test-integration`, `make audit` and `make web-check` all pass.

## Medium

### 1. CPU, memory and disk rules can judge by an old sample

- `Latest` in `internal/metrics/metrics.go` (line 286) returns the newest sample with no age check. Its comment says "from the last few minutes", but old samples are only dropped when a new one arrives.
- If the agent stays connected but its samples stop being accepted (for example its clock steps back), a firing alert never recovers and a new problem never fires.
- Fix: ignore a sample older than about a minute in `read` in `internal/alerts/evaluate.go`.
- **Fixed** in `5096d12`: rules read only a sample Kaze received in the last minute (`LatestWithin`).

### 2. The upgrade button can be offered again right after an upgrade

- The API answers before the agent restarts, so the server page can still show the old version for a few seconds (`web/src/features/upgrade-agent.tsx`, line 42).
- A second click gives an error toast after the success toast.
- The banner also shows when the agent is newer than Kaze, and the "upgrade" would then be a downgrade (`web/src/pages/server.tsx`, line 142).
- Fix: keep a "restarting" state until the version changes, and offer the upgrade only to older agents.
- **Fixed** in `04f2073`: the banner says "Restarting with agent X" until the new version shows. Build names cannot be put in order, so the banner says the versions differ instead of offering only an "upgrade".

### 3. An upgrade cuts open host terminals and container shells without warning

- The gate in `internal/agent/upgrade.go` (line 80) only waits for Compose commands.
- Fix: say so in the confirm dialog. That is simpler than blocking the upgrade.
- **Fixed** earlier: the dialog says open terminals and log views end.

### 4. A notification can be lost when Kaze restarts

- The event is saved first, then the notification waits in memory, with retries of up to 35 seconds.
- If Kaze stops in that time, nothing is sent. After the restart Kaze sees the open event and, by design, does not notify again.
- Fix: mark an event as notified in the database and send the missing ones at start. This needs a new column, so a migration that needs a human review.
- **Fixed**: migration `00009_alert_notified.sql` records when each notification was finished, and Kaze sends the unfinished ones when it starts.

## Small

- **Rule form scope:** a group manager can get "Every server" preselected if they click "Add rule" before groups load. Saving then returns 403 (`web/src/pages/alerts.tsx`, line 619). **Fixed** in `5d4ee65`.
- **Email channels with SMTP off:** they cannot be renamed, because every edit fails with "email is not set up". Edit is still offered. **Fixed** in `5d4ee65`: Edit is off for them while email is off.
- **Test button:** all rows share one request state. Testing B while A is running re-enables A, so A can be sent twice (`web/src/pages/alerts.tsx`, line 953). **Fixed** in `5d4ee65`.
- **"Tells" column:** it shows "Nobody" while channels are still loading. **Fixed** in `5d4ee65`.
- **Form validation:** the form accepts a threshold of 150 or 0 minutes for offline. The server refuses with a clear sentence, so nothing wrong is saved. **Fixed** in `5d4ee65`.
- **Upgrade failure:** the reason is only a toast, and the sentence is long. **Fixed** in `04f2073`.
- **Live metrics Retry:** the charts now go blank until data arrives. Before the `useEffect` refactor the old samples stayed on screen. **Fixed** in `8e9ddbc`.
- **ESLint rule:** it misses `React.useEffect` through a namespace import. A namespace import was already refused; a default import under another name was not. **Fixed** in `df9b185`.

## Already known, a decision for the owner

- **Webhooks to private addresses:** Kaze posts to any address, including ones inside its own network. This is in the open-questions table of `docs/PLAN.md`. Only people with `alert.manage` for every group can add a channel. Recommendation: leave it for now.
- **No way back after a bad upgrade:** the agent checks the size, the SHA-256 and that the new binary prints the right version, then replaces itself. A binary that passes those but fails to run needs a manual fix on the server.
- **Migration `00008_alerts.sql`:** it needs a human review, like the earlier ones. Nothing wrong was seen in it.

## Good

- Channel secrets are encrypted and never returned. They are also kept out of errors, the audit log and logs.
- Redirects are not followed, and email headers cannot be injected.
- SMTP refuses to send a password without TLS.
- Permissions per group are checked on both the old and the new scope of a rule.
- The `useEffect` refactor broke nothing in the terminal, log viewer, theme or copy button.

## Not checked

- Nothing was tried in a browser.
- No real SMTP server, Telegram or Slack was used.
- No real agent upgrade was run on Linux.
- The dashboard findings come from reading code.
