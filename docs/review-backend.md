# Kaze backend review: the 10 findings, checked

The findings come from a backend review of `main` at `d90b432` (UI excluded). They were checked again on 2026-12-08 against `main` at `f9d736f`.

All 10 were true, and all 10 are fixed. Finding 2 came last, with tunnel protocol version 2.

## Summary

| # | Finding | True? | How it was checked | Rating |
|---|---|---|---|---|
| 1 | Anonymous volumes lost on recreate | Yes | Read | High |
| 2 | Compose revision made current before the agent saves the files | Yes | Read, both sides | Medium |
| 3 | YAML merge cycle crashes Kaze | Yes | Test | High |
| 4 | Two grant replacements can leave the union | Yes | Read | Medium |
| 5 | Stale password change after recovery | Yes | Read | Low |
| 6 | Two setup-link reissues leave two valid links | Yes | Read | Medium |
| 7 | Pending login survives a password change | Yes | Read | Low |
| 8 | Secondary networks lost on recreate | Yes | Read | Medium |
| 9 | Delayed samples missing from minute and hour history | Yes | Read | Low |
| 10 | Login audit records the typed email | Yes | Read | Decision |

The ratings are from the second check. The first review rated 1 to 6 high and 7 to 10 medium.

## Findings

### 1. Preserve anonymous volumes during container recreation

- [x] Fixed on 2026-12-09. Where: `internal/docker/recreate.go` (`keepUnnamedVolumes`)
- Problem: an unrelated edit, such as changing the restart policy, starts the new container with an empty volume. Only the volume paths are carried over, never the old volume names, so Docker makes a new volume. The old data stays on the server, attached to nothing.
- Fix: when mounts are unchanged, reattach the volumes by their names from `InspectResponse.Mounts`.

### 2. Wait for the agent to save Compose files before promoting a revision

- [x] Fixed on 2026-12-09, with tunnel protocol version 2 (the earlier `docs/ENHANCEMENTS.md`, item 2 step B, now in git history). Where: `internal/compose/action.go` (`saysInstalled`), `internal/agent/command.go`. The agent sends `OutputInstalled` once the files are on disk, and Kaze makes the revision current only then. Agents on protocol version 1 keep the old behaviour: the revision is made current once the files are sent.
- Where: `internal/compose/action.go:491`
- Problem: Kaze marks a revision current after writing the files to the stream. If the agent cannot write them to disk, the database points to a revision the server never installed.
- How likely: narrow. It needs a full disk or an unwritable folder on the server. The deploy still shows as failed.
- Fix: promote the revision only after the agent says the files are installed. This needs a new message from the agent, so a tunnel protocol change.
- Note: this is the next step after the phase 7 fix, which moved the promotion to after the files are sent.

### 3. Bound YAML merge traversal

- [x] Fixed on 2026-12-08. Where: `internal/compose/check.go` (`lookUp`)
- Problem: the Compose check follows merge aliases without a limit. A service whose `<<:` points at itself makes it call itself forever.
- Proof: a test with `services: {web: &a {<<: *a}}` ends in `fatal error: stack overflow`.
- Why it is the worst one: Go cannot recover from a stack overflow, so the whole Kaze server stops. Anyone who may save a Compose file can do it.
- Fix: detect cycles on the path being followed, and limit repeated visits to shared mappings.

### 4. Serialize permission replacements per user

- [x] Fixed on 2026-12-09 (`f50d618`). The user's row is locked first. Proven with a test that merges both sets on the old code.
- Where: `internal/access/grant.go:67`
- Problem: replacing grants is a delete followed by an insert, with no lock. Two administrators doing it at the same time can leave the union of both sets.
- Fix: lock the target user row before deleting and inserting.

### 5. Reject stale password changes after account recovery

- [x] Fixed on 2026-12-09 (`065e9bf`). The update is conditional on the session epoch read before the hash.
- Where: `internal/identity/login.go:156`
- Problem: a password change that was verified before a recovery can overwrite the recovered password afterward. The final update has no condition on the session epoch.
- How likely: narrow. The window is the fraction of a second the password hash takes.
- Fix: make the final update conditional on the epoch seen during verification.

### 6. Serialize setup-link reissues per user

- [x] Fixed on 2026-12-09 (`dc77142`). Reissue, opening and completion all lock the user first, then the link. Proven with a test that left two links on the old code.
- Where: `internal/identity/setup.go:41`
- Problem: two reissues at the same time each close the earlier links and then each create one, so two valid links exist. There is no lock on the user and no unique index on open links.
- Fix: lock the user before replacing links, in the same lock order as setup completion.

### 7. Invalidate pending logins after a password change

- [x] Fixed on 2026-12-09 (`065e9bf`). The password step stores the epoch; the code step refuses a stale one.
- Where: `internal/api/session.go:41`
- Problem: the password step stores only the user ID and the time. For up to five minutes a valid TOTP code can finish that earlier login, even after the password changed.
- How likely: narrow. The attacker still needs a valid TOTP code.
- Fix: store the epoch at the password step and check it at completion.

### 8. Preserve secondary networks during container recreation

- [x] Fixed on 2026-12-09 (`58e480c`). Proven with a test that lost the network on the old code.
- Where: `internal/docker/recreate.go:276`
- Problem: networks are only rebuilt when the container's main network is user-defined. A container made on the default bridge loses the networks and aliases it joined later.
- Fix: restore those endpoints from the inspected network settings.

### 9. Include delayed metrics in minute and hourly history

- [x] Fixed on 2026-12-09 (`a62fd1d`). The next rollup reaches back to the oldest late sample. Proven with a test.
- Where: `internal/metrics/metrics.go:563`
- Problem: the rollup only looks back 20 minutes. Samples written later than that, after a database outage, are in the raw rows but missing from the minute and hour history.
- How likely: only after a database outage of 5 minutes or more. The agent's own backlog is already covered.
- Fix: make the affected buckets again when delayed samples are written.

### 10. Remove submitted email addresses from login audit detail

- [x] Fixed on 2026-12-09 (`065e9bf`), as recommended: the email is recorded only for an account that exists. `docs/PLAN.md` says so.
- Where: `internal/api/handler_auth.go:19`
- Problem: the handler records the typed email before checking the password, also for unknown accounts. The code does this on purpose, but `docs/PLAN.md` line 698 says emails are never logged.
- Decision needed: drop the email from the audit detail, or change the sentence in the plan.
- Recommendation: drop it for unknown accounts only.

## Overlap with other reviews

- Phase 8 review (`docs/review-phase-8.md`): no overlap. These findings are in code from before alerts and upgrades.
- Phase 7 review: finding 2 continues a fix from it, and finding 3 is in code that review covered and missed.

## Suggested order

3 first, then 1, then 4, 6 and 8, then the rest. Findings 2 (protocol change) and 10 (decision) need an answer before work starts.
