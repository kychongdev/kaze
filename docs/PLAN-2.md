# Kaze: plan for the next features

Status: proposed, 2026-12-08. Phases 10 to 14 are built (2026-12-10); the others are not. Phases 15 to 18 were added on 2026-12-10; phase 15 was agreed and built on 2026-12-11. Each "Open questions" item has a recommendation; it becomes a decision when the phase starts.

This plan follows [PLAN.md](PLAN.md), whose phases 1 to 8 are built. Phase 9 (Swarm) stays in PLAN.md and is not scheduled; the phases below can come before or after it. The rules of PLAN.md hold here too: every operation declares its access and audit, schema changes go in a new migration and need a human review, secrets are never logged, and tests never touch the developer's own Docker.

## Contents

1. [Phase 10: deploy hooks](#phase-10-deploy-hooks)
2. [Phase 11: agent install over SSH](#phase-11-agent-install-over-ssh)
3. [Phase 12: uptime checks](#phase-12-uptime-checks)
4. [Phase 13: scheduled cleanup](#phase-13-scheduled-cleanup)
5. [Phase 14: volume backups](#phase-14-volume-backups)
6. [Phase 15: container alerts](#phase-15-container-alerts)
7. [Phase 16: newer images](#phase-16-newer-images)
8. [Phase 17: server updates](#phase-17-server-updates)
9. [Phase 18: API tokens](#phase-18-api-tokens)
10. [Ideas not scheduled](#ideas-not-scheduled)
11. [Git deploy, and why it is not here](#git-deploy-and-why-it-is-not-here)

## Phase 10: deploy hooks

Status: built, 2026-12-10. The project page has a "Deploy hooks" section and a "Runs" list with each run's output.

A URL that, when called, pulls the newest images of a Compose project and deploys it. CI calls it after it pushed an image:

```
build image → push to registry → curl -X POST https://kaze.example.com/api/v1/hooks/<secret>
```

### Behaviour

- A Compose project can have deploy hooks. Each has a name ("GitHub Actions"), a secret URL, and is on or off. The secret is 32 random bytes, shown once when the hook is made; Kaze stores only its SHA-256, like agent credentials. A hook can be given a new secret, which ends the old one.
- Calling the hook runs what the dashboard's Pull and Deploy buttons run: `docker compose pull`, then `docker compose up --detach --remove-orphans`, with the project's current files and the group's registry logins.
- The call answers `202 Accepted` at once with a run ID; the deploy goes on in the background. CI does not wait for minutes, and a lost connection does not stop the deploy.
- One run per project at a time. A call that arrives during a run is remembered, and one more run follows when the current one ends; ten calls during a run still give one more run, not ten.
- What a run printed is kept (see "Deploy output" below), and the project page lists the runs: when, which hook, how it ended.
- A failed run notifies the alert channels the hook names. When calls of several hooks were served by one run, the channels of all of them are told, each once, and the message names every hook. The run itself names the hook whose call added it. Kaze remembers the others in memory, so after a restart only that hook's channels are told. The messages are sent apart from the runs: a channel that does not answer does not hold up the project's next run.
- Choosing a hook's channels takes `alert.view` as well as `compose.deploy`. Alert channels belong to all of Kaze, and deploying is given per group.
- The secret is in the URL, because many senders (Docker Hub, some registries and CI tools) cannot set headers. `Authorization: Bearer <secret>` against `/api/v1/hooks` works too, for those that can.
- The hook URL is never logged: the request log writes `/api/v1/hooks/…`. The reference deployment's Caddyfile keeps no access log; a note in it says how to keep the hook path out of one that is added.
- Calls are rate limited per source address and per hook: 30 a minute for a hook, and for an address `KAZE_AUTH_RATE_LIMIT` a minute (20 unless set), which it shares with logins and the other endpoints that take a secret. Where CI and people share one address, raise it. An unknown secret answers 404 and is not written to the audit log, like a wrong enrollment token.

### Deploy output

Today only the exit code of a deploy is kept (PLAN.md, phase 7). With hooks nobody watches, so the output of every Compose command, from the dashboard or from a hook, is stored with its run: at most 1 MiB per run, the end kept when it is longer, for 90 days.

A project has one running run at most. A run that still counts as running when Kaze starts is ended then: Kaze stopped during it. One whose end could not be written down, as when the database was away at that moment, is ended by the project's next run, which says so in its place; it does not hold that run up.

### Permissions and audit

- Making, changing and removing hooks needs `compose.deploy` for the project's group.
- A run is written to the audit log as `compose.hook_deploy`, with no user and the hook's name as the actor. `audit_log.user_id` already allows no user.

### API

| Method and path | Purpose |
|---|---|
| `GET, POST /servers/{id}/compose/{name}/hooks` | List and make hooks; making one answers the secret URL, once |
| `PATCH, DELETE /servers/{id}/compose/{name}/hooks/{hookId}` | Rename, turn on or off, remove |
| `POST /servers/{id}/compose/{name}/hooks/{hookId}/rotate` | A new secret; the old one stops working |
| `GET /servers/{id}/compose/{name}/runs`; `GET …/runs/{runId}` | The runs of a project, and one run with its output |
| `POST /hooks/{secret}`, `POST /hooks` with a bearer secret | The hook itself. Access `public`; the secret is the proof |

### Schema

In `internal/store/migration/00010_compose_hooks.sql`. Needs a human review.

- `compose_hooks`: `id`, `project_id`, `name` (unique in the project), `secret_hash` (SHA-256, unique), `is_enabled`, `created_by`, `created_at`, `updated_at`.
- `compose_hook_channels`: the alert channels a hook notifies, as a table of its own like `alert_rule_channels`, so a removed channel leaves no dangling ID.
- `compose_runs`: `id`, `project_id`, `action` (`deploy`, `rollback`, `pull`, `restart`, `down`, `hook_deploy`), `hook_id` with a copy of `hook_name`, or `user_id`, `version_id`, `requested_at`, `started_at`, `ended_at`, `exit_code`, `error`, `output` (gzip, 1 MiB before compression), `is_truncated`.
- A hook's run is written before it starts, with `started_at` NULL, so a call is not lost when Kaze restarts. A unique index allows one waiting run per project, so ten calls give one more run; another allows one running run. Kaze ends with an error a run that was running when it stopped.

Decided (2026-12-10):

- The output is stored compressed, not encrypted. Compose prints image names and progress, rarely a value from `.env`; whoever may see the project may read it.
- The dashboard's Deploy, Rollback, Pull, Restart and Down write runs too, so their output is kept the same way.
- While a hook's run runs, the dashboard's actions on the project are refused as they are today when two overlap ("another action is running for this project").

### Open questions

- ~~Whether a hook may name the image tag to deploy.~~ Decided (2026-12-10): no. A hook always pulls the images exactly as the project's Compose file names them, and takes no tag or other input. To deploy a new version, the CI pushes it under the tag the file names (such as `:latest`), or the tag is changed in the project's files.
- ~~Whether Swarm stacks get hooks too.~~ Decided (2026-12-10): yes, built with phase 9. A stack's hook works like a project's: it pulls the images the stack file names and deploys the current version, its runs are kept the same way, and it uses the same tables.

Done when: a GitHub Actions job pushes an image and calls the hook, and the project runs the new image, with the run and its output on the project page.

## Phase 11: agent install over SSH

Status: built, 2026-12-10. "Add server" has an "Install over SSH" tab, an offline server's page has "Repair over SSH", and the servers list has an "Agent" column and "Upgrade agents". Not built: pasting the expected fingerprint before connecting. The dialog always reads the host key first and shows it to compare, with the `ssh-keygen -lf` command that prints it on the server.

Adding a server today means logging in to it and running three commands. With this, the dashboard does it: you give an SSH login once, Kaze connects, installs the agent and forgets the login.

This is not the "agentless SSH connections" that PLAN.md leaves out. SSH is used only to install, repair or upgrade the agent. Everything else still goes through the agent.

### Install

1. In "Add server", choose "Install over SSH". Enter the address, port (22), user, and a private key (pasted, with its passphrase if it has one). The user is root, or a user that may use sudo without a password.
2. Kaze connects and shows the server's host key fingerprint. You compare it and confirm. You can also paste the expected fingerprint before connecting, and Kaze then refuses any other.
3. Kaze checks the machine and says what it found: OS and CPU type (`uname -sm`), whether it can become root, whether Docker and the Compose plugin are installed, whether `/usr/local/bin/kaze` and a `kaze-agent` service already exist.
4. Kaze copies the agent binary for that CPU type (from `KAZE_AGENT_DIR`, as agent upgrades do) to `/usr/local/bin/kaze`, checks its SHA-256 on the server, makes an enrollment token for it, and runs `kaze agent enroll` and `kaze agent install`.
5. Each step is shown as it happens. The server shows as online when the agent connects.

Docker is not installed by Kaze itself. A server without it is refused with words that say how to install it, unless the setup script installs it.

### Setup script (added 2026-12-10)

One shell script can be saved on the "Settings" page under Administration, such as to upgrade packages and install Docker. "Install over SSH" then offers "Run the setup script first", ticked by default, with a link to see the script.

- Changing it takes `settings.manage`, a Kaze-wide permission: held for any group, it applies to all of Kaze. Superadmins have it anyway. In a Kaze that already runs, a superadmin adds it to the Admin role by hand, as with `server.install_ssh`.
- Whoever has `server.install_ssh` in any group may read it, to see what would run. The Settings entry in the sidebar shows for whoever may read or change it.
- `x-kaze-access` takes several permissions for this, separated by commas, of which any one is enough. Only an operation that spans groups may name more than one.
- It may run more than once on a server, so it should be written so that a second run does no harm.
- It never runs on a repair.

- The script is kept in the `app_state` table, key `setup_script`; no new table. Saving an empty script removes it.
- It runs as root after the check (so a server that already has an agent is refused before it changes anything) and before the copy. It is copied to a private temporary file first and runs with no stdin, for 15 minutes at most. Its output streams to the dialog as `output` events.
- A first line `#!` names the program that runs it, such as `#!/bin/bash` or `#!/usr/bin/env bash`; without one it runs with `sh`, which is dash on Debian and Ubuntu.
- The limit is kept on the server: the script runs under `timeout`, which stops it and what it started, and kills it 30 seconds later. Closing the SSH session would not stop it. When the connection is lost, or a server has no `timeout` that can kill, Kaze says the script may still be running and should be checked before trying again.
- Docker and the Compose plugin are looked for again after it.
- Kaze never reboots the server. When `/var/run/reboot-required` exists afterwards, the step says so.
- The audit log keeps the script's SHA-256, on save (`settings.setup_script`) and on each install that ran it, never its text.

### Repair and upgrade over SSH

The same connection also fixes an agent that cannot be reached through its tunnel:

- an agent from before phase 8, which cannot upgrade itself;
- an agent whose protocol version is too old to connect (`agent_outdated`);
- an agent that is stopped or broken.

"Repair over SSH" on a server's page replaces the binary with Kaze's version and restarts the service. It keeps the agent's config file and credential.

### Seeing and upgrading versions

- The servers list gets an "Agent" column with the version, and marks agents that are not Kaze's version.
- "Upgrade all agents" upgrades every online agent that needs it, through the tunnel, a few at a time, and shows which worked. Agents that cannot be reached are listed with "Repair over SSH".

### Security

- The SSH login is used once and kept in memory only for the run. It is never stored, logged or written to the audit log. The host key fingerprint and the user name are written to the audit log.
- Kaze has to reach the server's SSH port. A server behind a firewall that only lets the agent dial out cannot be installed this way; the three commands still work.
- Kaze connecting over SSH to an address someone types is a way into the network Kaze runs in. It needs a new permission, `server.install_ssh`, which only the Admin starter role has.
- Host keys are always checked. "Accept any host key" is not offered.

### API

| Method and path | Purpose |
|---|---|
| `POST /groups/{id}/ssh-install` | Starts an install; the body has the address, login and expected or confirmed fingerprint. Server-sent events report each step |
| `POST /groups/{id}/ssh-host-key` | Connects without logging in and answers the host key fingerprint, for step 2 |
| `POST /servers/{id}/ssh-repair` | Replaces the binary and restarts the agent over SSH; events as above |
| `POST /agents/upgrade` | Upgrades every agent that needs it and that the user may upgrade; events per server |

### Decided (2026-12-10)

- **A private key only, and no sudo password.** Kaze never sends a password to the server: the user is root, or may run `sudo -n`. A password typed into sudo could reach the command behind it, such as the enrollment token's read, when sudo turns out not to ask for one.
- **No SSH login is kept**, for repairs either. A stored root key in Kaze is a large target; a repair asks for the login again.
- **`golang.org/x/crypto/ssh` alone.** The binary goes over the session's stdin with `cat`, to a private temporary file, and is moved into place as root only after its SHA-256 matches. No SFTP library.
- **The enrollment token goes over stdin too**, never on a command line, so it does not show in the server's process list.
- **The host key is read under a group**, `POST /groups/{id}/ssh-host-key`, so the permission is checked for that group like the install.
- **A server that already has a Kaze agent is not installed over.** Its config file would be replaced and its old server left behind in Kaze. The words say to use "Repair over SSH" on its page, or to remove `/etc/kaze/agent.json` first.
- **A repair checks it reached the right machine**: the host name must be the one the agent last reported.
- **Existing databases:** the Admin starter role is made once, so in a Kaze that already runs, a superadmin adds `server.install_ssh` to the roles that should have it. Superadmins have it anyway.

Done when: a fresh Linux server with Docker is added from the dashboard without opening a terminal on it, and an agent from before phase 8 is upgraded from the dashboard over SSH.

### Reboot (added 2026-12-10)

A setup script may leave a server that asks for a reboot, and Kaze never reboots by itself. A server's page has a "Reboot" button for that.

- It goes through the agent, which runs `systemctl reboot`: a new stream type, `reboot`, and `tunnel.ProtocolVersion` 3. Over SSH there is the terminal for it.
- It takes `terminal.open` for the server's group: whoever may open a shell there could reboot it from there. No new permission. Audit action `server.reboot`.
- The button shows only when the server says `can_reboot`: its agent is connected and of protocol 3 or later, and it is not the server Kaze runs on. The API refuses the rest too.
- The confirmation names the server, says containers come back as their restart policies say, and counts the open terminals that end. No typing of the name.
- The page shows "Rebooting…" until the agent is online on a new connection: the server's `connected_since` differs from the one noted at the click. That works in a tab that was hidden, which does not poll, and needs no comparison of clocks. After 5 minutes without that the page says so; once back it stays back.
- An agent that runs a Compose command or an upgrade refuses, and once it rebooted it takes no Compose command until it is gone.

## Phase 12: uptime checks

Status: built, 2026-12-10. The sidebar has "Uptime": every check with its state, and a page per check with a Day / 30 days chart, the outages and the last failures. Alert rules have the two new kinds. Not built: checks run from an agent, and a public status page.

Kaze checks the apps themselves, not only the servers: an address is called every minute, and an alert is sent when it stops answering or its certificate is about to run out.

### Behaviour

- A check has a name, a group (for access), a URL, a method (GET or HEAD), the expected status codes (200–399 by default), optionally a text the answer must contain, a timeout (10 seconds) and an interval (30 seconds to 1 hour, 1 minute by default).
- TCP checks too: a host and port that must accept a connection.
- Checks run from the Kaze process, a few at a time. A check is "down" after a number of failures in a row (2 by default), so one dropped packet does not wake anyone, and "up" at the first success.
- For HTTPS addresses Kaze reads the certificate's expiry date at every check.
- Each result is stored: when, up or down, response time, status code, and the error in words. Raw results are kept 30 days, hourly summaries (uptime percent, average and slowest response) a year, in the same way as metrics.
- Redirects are followed up to 5 times, and the check reports the last answer.

### Alerts

Two new alert rule kinds, using the channels of phase 8:

- `check_down`: a check is down; it recovers when the check is up again.
- `cert_expiring`: a certificate runs out within a number of days (14 by default).

A rule applies to one check, the checks of a group, or every check, the way server rules apply to servers.

### Dashboard

An "Uptime" area: every check with its state, uptime over 24 hours and 30 days, response time, and certificate expiry. A check's page shows the response time chart, the outages, and the last errors.

### Permissions

`check.view` and `check.manage`, per group. Like webhook addresses, a check can point anywhere Kaze can reach, including the network Kaze runs in; see the SSRF item in PLAN.md section 18.

### Open questions

- Whether checks may run from an agent instead of Kaze, to check addresses only reachable inside a server's network. Recommendation: later; it needs a new stream type.
- Whether to offer a public status page. Recommendation: later, if wanted; it is a page without a login and needs its own design.

### Decided (2026-12-10)

- Checks run from Kaze only, at most 8 at once. Agent-run checks and a public status page are left for later.
- A failure that has not yet made a check down is tried again after 20 seconds, not at the next interval, so a site that is down is noticed sooner.
- The timeout is 1 to 60 seconds and must be shorter than the interval.
- Changing a check starts it afresh: its state is cleared and an open outage is ended.
- The certificate counted is the one of the first answer, before any redirect. An expired certificate still gives its date.
- Kaze keeps outages: when a check went down, when it came back, and the first error. Ended outages are kept a year, like the hourly summaries.
- A group that has checks cannot be deleted; its checks must be moved or deleted first.
- The migration gives `check.view` to every role that has `alert.view`, and `check.manage` to every role that has `alert.manage`. The Viewer role has `check.view`.
- The audit entry of a check names only the host of its address, not the whole address, which may hold a token.
- Check rules apply to one check, the checks of a group, or every check. A `check_down` rule may also wait "for N minutes" after the check went down; a `cert_expiring` rule has days instead.

Done when: a check of a site that is stopped sends a notification within two minutes, and one of a site whose certificate runs out within 14 days sends one too.

### Changed after review (2026-12-11)

- A check that failed but not yet often enough in a row reads "Failing, 1 of 3" with the error, not "Not checked yet". The API sends `failures_in_row`.
- Each check says when it was last called. A check that is on and was not called for three intervals plus its timeout reads "Not checked since 14:02" (`is_stale`), not "Up".
- Saving a check names the `updated_at` it was read with; a check changed meanwhile is refused with 409. A new name or group alone keeps the state and an open outage; other changes still start the check afresh, and the form says so only then.
- A failed refresh keeps the page and an open form as they are, with a short note. The form says under each field why it cannot be saved, in the server's words.
- The uptime figures say how many calls they are of, and "checked for part of the time" when the check made fewer calls than its interval allows. A share of time up is left for later. The figures add the calls of the hours not summed yet, so a new check has a 30-day figure at once.
- The day figure is the last 24 to 25 whole hours, from the hourly sums and the calls since the start of the hour before. The check's page reads only its own figures. The chart of a day is read every minute, that of 30 days every 5 minutes.
- The chart breaks where two points are more than two intervals apart (two hours over 30 days), and marks answers that failed the check, such as a 500.
- The certificate date is read for an address in any case (`HTTPS://`). A certificate that ran out higher in the chain, or is not valid yet, is named with its own date. After a certificate failure the check shows "Not valid" and why, not the old date.
- Checks that are due start longest waiting first; a check that starts more than one interval late is logged.
- A TCP host with a port, such as `db:5432`, is refused.
- The pages and the menu need `check.view` or `check.manage`, as the API does.

## Phase 13: scheduled cleanup

Old images and build cache fill disks; this is the usual cause of a full-disk alert. Kaze can already prune by hand (`system.prune`). This phase runs it on a schedule, and shows first what it would remove.

Status: built, 2026-12-10. The sidebar has "Cleanup": plans, a preview of each with "Clean up now", and the runs of every plan.

### Behaviour

- A cleanup plan applies to a server, a group or every server, and says when it runs (daily or weekly, at a time in Kaze's time zone) and what it removes:
  - stopped containers older than N days;
  - images not used by any container, older than N days (dangling images only, or all unused);
  - build cache older than N days;
  - unused networks.
- Volumes are never removed by a plan. They hold data; removing them stays a manual action.
- Anything with the label `kaze.keep=true` is kept. Images used by the current version of a Compose project are kept even if its containers are stopped.
- "Preview" lists what the plan would remove on each server now, and how much space it would free, without removing anything.
- Each run is recorded per server: what was removed, how much space was freed, what failed. A server that is offline at the time is done when it is back, once.
- A run that fails notifies the channels the plan names. A run is written to the audit log as `docker.scheduled_prune`, with the plan as the actor.

### Permissions

Making plans needs `system.prune` where the plan applies.

### Open questions

- Whether to also offer "Clean up now" for a plan. Recommendation: yes; it runs the plan once, after the preview.

### Decided (2026-12-10)

- "Clean up now" is in the preview dialog. It runs the plan once on the servers its preview showed (see below).
- Kaze removes one thing at a time, with a short pause between, instead of one big prune. A big prune is what made the server slow.
- A stopped container counts from when it stopped, not from when it was made. Unused images count from when they were made.
- The images of a Compose project's current version are read from its files, with the variables of its `.env` file put in. A name that needs a variable Kaze cannot know is not kept by this rule.
- Kaze's time zone is the `TZ` of its process; `deploy/compose.yaml` sets `TZ` (UTC by default).
- A server that is offline gets one waiting run per plan. It starts when the server is back, at most four servers at once.
- A run is checked again before it starts: a plan that was deleted, turned off, or no longer covers the server is not run.
- Runs are kept 90 days. A run cut short because Kaze stopped is ended when Kaze starts again.
- The audit entry `docker.scheduled_prune` names the plan as its target. A scheduled run has no user; "Clean up now" names who pressed it.
- A failed run sends `cleanup_failed` to the plan's channels (webhook event `cleanup.failed`).

### Changed after review (2026-12-11)

- A cleanup runs on a server only while no backup, restore or Compose action runs there, and none of those starts while it runs (`internal/serverjob`). A cleanup run waits; a restore or Compose action is refused with "A cleanup is running on this server"; a Compose hook waits.
- A container that stopped less than ten minutes ago is never removed, whatever the plan's days.
- "Clean up now" runs only on the servers whose preview was seen and that are online; the others are left out and named. It is refused when the plan changed since its preview, and the dialog asks for a new preview when its preview is more than five minutes old. A run that waits can be cancelled.
- Saving a plan names the `updated_at` it was read with; a plan changed meanwhile is refused.
- A preview waits 20 seconds for a server and 45 seconds in all.
- An image with names in several repositories is removed one name at a time. A conflict on an image is a failure with Docker's words, unless a container uses the image again. A container that started again since it was listed is not a failure.
- The backup helper image (`KAZE_BACKUP_IMAGE`) is always kept.
- Kaze's own time zone, when it has no name, is shown as its offset, such as "UTC+08:00".

Done when: a weekly plan removes old images from two servers and the dashboard says how much space it freed on each.

## Phase 14: volume backups

Status: built, 2026-12-10. The sidebar has "Backups": plans with "Back up now", the backups with "Restore", the restores, the runs, and the destinations. Not built: backing up Kaze's own database, and bind mounts.

Backups of the data in Docker volumes, on a schedule, to storage outside the server, and a way to restore them.

### Where backups go

S3-compatible storage: AWS S3, Cloudflare R2, Backblaze B2, MinIO and others. A destination has an endpoint, bucket, path prefix, access key and secret, stored encrypted in Kaze like registry passwords. Recommendation: S3-compatible only at first; SFTP to another server can follow.

### Behaviour

- A backup plan names what to back up (named volumes of a server, or the volumes of a Compose project), a destination, a schedule, and how many to keep (for example the last 7 daily, 4 weekly and 6 monthly).
- The agent does the work, so the data goes from the server straight to the storage and never through Kaze:
  1. It starts a small helper container with the volume mounted read-only.
  2. It streams the volume out as a tar file, compressed with zstd and encrypted.
  3. It uploads that to the destination in parts.
- **Consistency.** Copying the files of a running database can give a broken backup. A plan says, per volume, one of:
  - copy while running, for files that do not change much;
  - stop the containers that use the volume, copy, start them again;
  - run a command in a container first (for example `pg_dump` into the volume) and copy the result.
- **Encryption.** Every backup is encrypted before it leaves the server, with a key per destination that Kaze makes and stores encrypted. The dashboard shows the key once and asks to keep a copy: without it, backups cannot be restored if Kaze itself is lost.
- **Restore** puts a backup into a new volume, or into the old one after its containers are stopped and after a confirmation. A backup can be restored to another server.
- Each run is recorded with its size and duration. A failed run notifies the plan's channels. Old backups beyond what the plan keeps are deleted from the storage.
- Kaze's own database can be backed up to the same destination, with `pg_dump`, on a schedule. Recommendation: include it; today that is a manual step in deploy/README.md.

### Agent and protocol

Two new stream types, `backup` and `restore`. Like `upgrade`, they need no new protocol version: an older agent refuses them with words, and phase 8 upgrades it from the dashboard. The storage credentials travel in the stream header, over the tunnel, for that run only; the agent does not keep them.

### Permissions

`backup.view`, `backup.manage` (plans and destinations) and `backup.restore`, per group. Restoring over an existing volume is the most dangerous action in Kaze and is audited with the volume's name.

### Open questions

- Whether bind mounts (host folders) can be backed up too. Recommendation: yes, folders under a list the agent's config allows, so Kaze cannot read arbitrary host files.
- Which encryption. Recommendation: `age`, an established format with a Go library, so a backup can also be opened without Kaze.

### Decided (2026-12-10)

- S3-compatible storage only. The storage client is minio-go, uploading in 16 MiB parts, so one volume can be up to about 160 GB.
- A backup is a tar file, compressed with zstd and encrypted with `age`, named `.tar.zst.age`. The key is an age hybrid post-quantum key (recipient `age1pq1…`, identity `AGE-SECRET-KEY-PQ-1…`), because age 1.4 deprecates its X25519 keys. A backup opens without Kaze: `age -d -i key.txt backup.tar.zst.age | zstd -d | tar -x`.
- Kaze makes the key when a destination is made and shows its secret half once. The secret key of the storage and the age identity are stored sealed, like registry passwords. A destination belongs to a group, stays in it, and its key never changes. Kaze checks the storage when a destination is saved by writing and deleting `<prefix>/.kaze-check`.
- Backups are stored at `<prefix>/<server id>/<volume>/<time>.tar.zst.age`.
- The mode is per plan, not per volume: copy while running, stop the containers that use the volumes, or run a command (`sh -c`, 30 minutes at most) in a named container first. A plan is simpler to read with one mode, and a project with two kinds of volume can have two plans.
- A plan covers one server, and its destination must be in the server's group. A plan for a Compose project finds the project's volumes by their `com.docker.compose.project` label each time it runs, so volumes added later are backed up too.
- The helper container is `busybox:1.37` by default (`KAZE_BACKUP_IMAGE`). It is created but never started, without a network, with the volume mounted read-only for a backup; the agent copies the files out of it through the Docker API.
- What is kept is grandfather-father-son: the newest backup of each of the last `keep_daily` days, `keep_weekly` ISO weeks and `keep_monthly` months, and always the newest backup. Old ones are deleted from storage after each run, then from Kaze's list.
- Restore reads and decrypts the backup before it touches anything, so a wrong key or a missing backup leaves the volume as it was. A volume that does not exist is made. One that exists needs "replace": its containers stop, its files are deleted, the backup is unpacked and the containers start again. A backup can be restored onto any server the user may restore on, under any volume name.
- Contrary to the plan above, the two streams came with a new protocol version, 4: a header of a new stream type is the kind of change CLAUDE.md asks a version for. Kaze says "the agent is too old, upgrade it first" instead of opening the stream. Backups and restores count as Compose commands on the agent, so an upgrade or reboot waits for them.
- Runs work like cleanup runs: one waiting run per plan for a server that is offline, at most four at once, six hours at most, kept 90 days, and ended when Kaze starts if Kaze stopped during one. Restores are kept 90 days too.
- A failed run sends `backup_failed` to the plan's channels (webhook event `backup.failed`).
- Audit: `volume.backup` (target the plan) and `volume.restore` (target the volume) for what the agent did; `backup_destination.*`, `backup_plan.*` and `backup.restore` for what the user asked. A plan's audit names the container of its command but never the command, which may hold a password.
- Kaze's own database and bind mounts are left for later.
- Tests use the `adobe/s3mock` image as the storage, because MinIO no longer publishes its Docker images.

### Changed after review (2026-12-11)

- **Restore.** Before it empties a volume that exists, the agent reads the whole backup once to its end (a second download), so a cut or broken backup leaves the volume as it was. If unpacking still fails after emptying, the containers stay stopped and the error says "The volume holds part of the backup. Its containers were left stopped: a, b. Restore again". A new volume that fails half way is named, to be removed or restored again.
- **One job per server.** A backup run and a restore claim their server: a restore is refused while a backup or another restore runs there, and a run waits. A unique index on `backup_restores (server_id, volume) WHERE ended_at IS NULL` (migration 00016) keeps two restores of one volume apart. A "stop" backup and a replacing restore keep Compose off the server while they run: a Compose action is refused with "A backup or restore has stopped containers on this server", and a Compose hook waits.
- **Agent crash.** Before it stops containers, the agent creates a helper container labelled with them. When the agent starts, it starts the containers listed on such helpers again and removes every helper left over.
- **Commands.** A plan that runs a command needs the right to open a shell (`container.exec`) on the server to be made, changed or run by hand. Only managers see the command and the run's command output; alert channels get "exited with code N" without the output. The audit records `command_sha256` (the first 8 bytes of its SHA-256, in hex) and `command_changed`, never the command.
- **A run cut short.** A run writes the keys it is about to upload before it asks the agent. If the agent does not answer, or Kaze restarts during the run, Kaze looks the keys up in storage and records those it finds. A run states "2 of 3 volumes stored"; failures to delete old backups are kept apart from the run's failures. A waiting run says whether its server is offline or busy with another job. A Compose project with more than 64 volumes is a failure, not a silent cut.
- **Retention** works per plan, server, destination and volume, and deletes through each backup's own destination: moving a plan to another destination leaves the old backups listed and restorable.
- **Destinations.** Changing the endpoint or bucket of a destination that has backups is refused unless the newest backup is found at the new place. The folder can change freely, because Kaze keeps each backup's full key. The delete dialog shows the number of backups, says Kaze's copy of the key goes with the destination, and asks for its name. The key of a new destination shows straight from the answer, with its public half (`age1pq1…`), which the list shows too.
- **Plans** show their last run and when they last stored a backup. Saving a plan or a destination names the `updated_at` it was read with; a change made meanwhile is refused.
- **Restore dialog.** It chooses no server unless the backup's own server is allowed. It says whether the volume exists on the chosen server, and which Compose project it belongs to. Replacing needs the volume name typed, cleared when the server or the volume changes, and Enter does not replace. The restores list says "Restored", and "Allowed to replace the volume" for a restore that asked for it.
- Times in the backup lists name the browser's time zone.
- **Storage settings, for the bucket owner:**
  - Add a lifecycle rule that aborts unfinished multipart uploads after a few days. A run that is cut short can leave parts behind, and they are billed.
  - A managed server holds the storage keys during a run, so a server taken over could read or delete backups. Turn on versioning or object lock on the bucket, so a deleted backup can be brought back.
- **Not done:** carrying on a restore after its stream closes (it needs a protocol change); showing a new destination's key again later.

Done when: a Compose project with a PostgreSQL volume is backed up every night to S3-compatible storage, the oldest backups are deleted as planned, and a backup is restored to a second server and the database works there.

## Phase 15: container alerts

Status: built, 2026-12-11. Part 1: rules for a container that crashed, keeps restarting or is unhealthy, a "Restart loop" mark in the container lists, and a "Watch for container alerts" box on a container's Details tab and on a Compose project's page. Part 2: rules for a container's memory and CPU, with the number of containers a rule reads shown in the rule form. Not built: the container's page showing its open alert, and the rule list saying that a named container is not on the server now. See "Decided" below, which wins where it differs from the text above it.

How part 1 is built: `internal/containerwatch` follows Docker's events of every connected server and keeps what it learns in memory. A rule names one container or one project by a text field, not a picker. The watch box is a checkbox, like the other on/off settings in the dashboard. In part 2 the alert checks tell the watcher which containers the usage rules cover; it reads those every 30 seconds, four of a server at a time, and keeps the newest reading. A container's CPU limit is read once, when it is first measured.

Today alerts watch the server (offline, CPU, memory, disk) and uptime checks. Nothing says "this container stopped by itself" or "this container uses too much". This phase adds both, and keeps quiet about what Kaze itself did.

### Behaviour

Three new alert rule kinds, using the channels of phase 8:

- `container_down`: a container that was running ended by itself: a crash, or the kernel ended it for using too much memory. It recovers when the container runs again. The message says the exit code, and "out of memory" when that was the cause.
- `container_restarting`: a container started again N times within M minutes (3 times in 10 minutes by default). This is the restart loop that a restart policy hides: the container is "running" most of the time and never works.
- `container_unhealthy`: Docker's health check says unhealthy for a set time (2 minutes by default). Containers without a health check are not judged.

A rule applies to one container, the containers of a Compose project, a server, a group or every server. A container is named by its name on its server, not by its ID: an edit or a deploy gives it a new ID and the rule must still hold.

A container that a person stopped is not "down". Docker reports a stop or kill that was asked for before the container ends, and Kaze does not count those. So `docker stop` on the server does not alert; a crash does.

### Usage

Two more rule kinds, for what a container uses. Today a container's CPU and memory are shown live on its page and nowhere else.

- `container_memory`: a container is above N percent of its memory limit for a set time (90 percent for 5 minutes by default). A container without a limit is measured against the server's memory. Memory the kernel can take back (file cache) is not counted, as `docker stats` does not count it.
- `container_cpu`: a container is above N percent CPU for a set time (90 percent for 5 minutes by default). 100 percent is the container's CPU limit, or one core when it has none, as `docker stats` counts it.

They have the same scopes as the rules above. An alert's message says the value and the limit ("412 MiB of 512 MiB").

Kaze measures only the containers that a usage rule covers, every 30 seconds, through the `docker` stream (`GET /containers/{id}/stats`, one reading). A rule for "every server" therefore measures every running container; the rule form says how many that is. Only the newest reading of each container is held, in memory. Nothing is stored: a chart of what a container used last week stays out of scope (PLAN.md, section 19).

A container that is not running is not judged; `container_down` is the rule for that. After a restart of Kaze, a condition counts from its first new reading.

### What Kaze did itself

Kaze holds back alerts for things it caused. Nobody should have to mute anything first.

- Stop, Restart, Kill, "Edit and recreate" and Remove from the dashboard.
- A Compose deploy, rollback, restart or down, from the dashboard or from a deploy hook, for the containers of that project, while the run lasts.
- A backup that stops containers (phase 14), from the stop until they are started again. If they do not come back, the backup's own failure says so.
- A reboot from the dashboard (phase 11): the server's `offline` rule and its container rules wait for the reboot's five minutes. A server that is still away after that alerts as usual.
- An agent upgrade: the short time the agent is away does not count as offline. The offline rule's minute already covers this; it is listed so that it stays true.

The hold ends with the action. A container that crashes one minute after a deploy does alert.

### How Kaze learns of it

Kaze keeps one `docker` stream open per online server and reads Docker's events (`GET /events`, filtered to containers) through it. When the agent connects, Kaze first reads the list of containers, so what happened while the agent was away is not missed; an event stream that breaks is opened again the same way.

This needs no new agent and no new protocol version: the `docker` stream exists since protocol 1.

### Dashboard

- The alert rule form has the three kinds and a place to choose a container or a project.
- An alert names the container and links to its page. The container's page shows its open alert.
- The container list marks a container in a restart loop, also without a rule.

### Permissions and audit

No new permission: rules take `alert.manage`, and seeing alerts `alert.view`, as today. A rule about one container or project needs `container.view` or `compose.view` for its group to choose it.

### Decided (2026-12-11)

- Two parts, each shipped on its own: first `container_down`, `container_restarting` and `container_unhealthy` (Docker's events), then `container_memory` and `container_cpu` (readings).
- `container_down` fires when a container is still not running after the rule's time, 1 minute by default. A crash that the restart policy recovers from at once sends nothing; a crash that repeats is caught by `container_restarting`. Rules look at containers every 15 seconds, so even a time of 0 reports only a crash that is still down at a check; a crash the restart policy undoes in between is caught by `container_restarting` alone.
- Only a non-zero exit code or an out-of-memory end counts as down. A container that exits with code 0 has finished its job.
- A removed container is not down. A rule for one container stays when it is removed, the rule list says it is not on the server now, and a container of that name is watched again when it comes back.
- While a server is offline, its container rules wait: `offline` covers it. When the agent connects again, Kaze reads the container list, and a container that ended with a non-zero exit code while Kaze could not see it counts as down from when it stopped.
- One notification per container, as with the other rules. Grouping several into one message can come later.
- The container list marks a restart loop (3 starts in 10 minutes) even when no rule covers the container.
- Kaze makes no rule by itself. The empty rule list offers "Tell me when a container crashes on any server", which opens the rule form filled in.
- Defaults: down after 1 minute; restarting 3 times in 10 minutes; unhealthy for 2 minutes; memory and CPU above 90 percent for 5 minutes. Readings every 30 seconds, a few containers of a server at a time.
- CPU percent: 100 is one core when the container has no CPU limit, as `docker stats` and the container's page count it.
- There is no cap on how many containers a usage rule measures. The rule form says how many it measures now.
- Every container is watched by default. A switch on a container's page, and one on a Compose project's page for all its containers, takes it out of every container rule and stops its readings, at once and without a redeploy. Kaze stores only the containers that are switched off, by server and container name, so the setting outlives a redeploy or "Edit and recreate". Changing it takes `alert.manage` and is audited. This needs a new table, in a new migration. There is no label for it: one way to do it.
- Not in this phase: Swarm services (with phase 9), matching containers by label, and storing usage for charts.

Done when: a container that is killed with `kill -9` from the server sends a notification within a minute, one in a restart loop sends one too, Stop from the dashboard and a Compose deploy send none, and a container held above 90 percent of its memory limit for 5 minutes sends one.

## Phase 16: newer images

Status: proposed, 2026-12-10.

Kaze deploys images that are built elsewhere, but it cannot say that the `nginx:1.27` on a server is older than the `nginx:1.27` in the registry. This phase shows that. It never updates anything by itself.

### Behaviour

- Once a day, and on "Check now", Kaze compares for every running container the digest of its image with the digest the registry has for the same name and tag.
- The question is put to the Docker daemon of that server (`GET /distribution/{name}/json`), with the group's registry logins as a pull uses them. So a registry only the server can reach works, and Kaze needs no registry client of its own. No new agent and no new protocol version.
- An image is asked once per server and check, however many containers use it. Servers are done a few at a time, with a pause between questions, so a registry does not see a burst.
- What cannot be compared is said so, not hidden: an image named by digest (it is pinned on purpose), an image built on the server (it has no registry), and a registry that did not answer, with its error in words.
- The result is kept per server and image: the digest that runs, the digest the registry has, when it was checked.

### Dashboard

- A badge "newer image" on the container, in the container list and on its page, with when the registry's image was first seen.
- A Compose project's page says how many of its images have a newer one, next to the Pull and Deploy buttons that exist.
- One list of everything that is behind, across servers, in the Images area.

### Alerts

One new rule kind, `image_outdated`: a container runs an image that has a newer one in the registry for more than N days (0 by default, so at the next check). It recovers when the container runs the new image. A rule applies to a container, a project, a server, a group or every server, like the rules of phase 15.

### Permissions and audit

Seeing the result takes `image.view`. "Check now" takes `image.pull`, since it uses the registry logins. The daily check has no user and is not written to the audit log; "Check now" is, as `image.check_updates`.

### Open questions

- Whether a check counts against Docker Hub's pull limit. Recommendation: measure it first with a free account. If it counts, check Docker Hub images at most once a day and never on page load.
- Whether to offer "Update" on a single container (pull, then recreate with the same settings). Recommendation: yes, as a second step; it is "Edit and recreate" with the same image name, and takes `container.edit` and `image.pull`.
- Whether Kaze should update by itself on a schedule. Recommendation: no. A new image under an old tag can break an app; a person or a deploy hook decides.
- Whether stopped containers are checked. Recommendation: no.

Done when: an image is pushed again under the tag a running container uses, and within a day the container shows "newer image", the project page counts it, and a rule sends a notification.

## Phase 17: server updates

Status: proposed, 2026-12-10.

Kaze can reboot a server (phase 11) and a setup script already says when a reboot is needed. This phase shows, for every server and all the time, whether it waits for a reboot and how many updates wait. It only shows; it installs nothing.

### Behaviour

- The agent reports, once an hour and when it connects:
  - whether the server needs a reboot (`/var/run/reboot-required` on Debian and Ubuntu, `needs-restarting -r` on Fedora, RHEL and their kin), and since when;
  - how many package updates wait, and how many of them are security updates, where the system can tell;
  - when the package lists were last refreshed, so "0 updates" from lists that are a month old is not read as good news.
- The agent only reads. It does not run `apt-get update` or anything else that changes the server. A server whose lists are never refreshed shows that fact.
- A system the agent does not know (no `apt`, `dnf` or `yum`) reports "not known", and the dashboard says so.

### Agent and protocol

The report travels in the `metrics` stream as a new, rare kind of sample. That changes what a stream carries, so it needs a new `tunnel.ProtocolVersion`. An older agent keeps working and its server shows "the agent is too old to report updates", with the upgrade button of phase 8.

### Dashboard

- The server list has a mark for "reboot needed" and the count of security updates.
- The server's page shows the three facts, and the Reboot button of phase 11 next to "reboot needed".

### Alerts

Two new rule kinds, with server, group or every server as scope:

- `reboot_needed`: a server has waited for a reboot for more than N days (7 by default).
- `updates_waiting`: security updates have waited for more than N days (7 by default).

### Permissions

Seeing takes `server.view`. No new permission.

### Open questions

- Whether Kaze should also install updates. Recommendation: not in this phase. It is a root command with long output that can break a server; if it comes, it is a button per server with the output streamed, like the setup script, and its own permission.
- Whether to list the packages by name. Recommendation: the counts first; a list on the server's page can follow.
- How often to report. Recommendation: hourly. Counting updates takes a second or two of CPU on a small server.

Done when: a Debian server with waiting security updates shows their number, a kernel update makes it show "reboot needed", and after Reboot from the dashboard both are gone.

## Phase 18: API tokens

Status: proposed, 2026-12-10.

Deploy hooks (phase 10) give CI one narrow door: deploy this project. A script that wants to list servers or restart a container has no way in, since a login needs a password and a TOTP code. This phase gives a person tokens for scripts.

### Behaviour

- A user makes tokens under their own account. A token has a name ("backup script"), an expiry (required, at most a year) and is shown once. Kaze stores only its SHA-256, like deploy hooks and agent credentials.
- A token acts as its user: the same groups and permissions, checked at every call. It can be made narrower when it is made: "read only" allows only the operations that read.
- It is sent as `Authorization: Bearer <token>`. It starts with a fixed prefix (`kaze_pat_`), so secret scanners can find one that leaked.
- Making a token asks for the user's TOTP code again, since a token is a login that needs no code afterwards.
- A token stops working when it expires, when it is revoked, when its user is disabled, and when all of the user's sessions are ended (`session_epoch`).
- The list shows each token's name, when it was made, when it expires and when and from which address it was last used. Never the token.
- A superadmin sees every user's tokens (names and dates only) and can revoke them.

### What a token cannot do

- Anything under `/auth`: change the password or TOTP, make or revoke tokens.
- Open a host terminal or a shell in a container. These are for a person at a screen, and a leaked token must not be a root shell.
- Manage users, roles and groups.

Each operation in `api/openapi.yaml` says whether a token may call it (`x-kaze-token`), next to `x-kaze-access` and `x-kaze-audit`, and the spec is refused when one is missing. So a new operation is closed to tokens until someone decides.

### Audit and limits

- Every audit entry made with a token names the user and the token's name.
- Making and revoking a token is audited (`token.create`, `token.revoke`).
- A wrong token answers 401 and counts against the address's rate limit, the one logins and hooks share. Tokens are never logged.

### API

| Method and path | Purpose |
|---|---|
| `GET, POST /auth/tokens` | List one's own tokens; make one (answers the token, once) |
| `DELETE /auth/tokens/{tokenId}` | Revoke one |
| `GET /users/{id}/tokens`, `DELETE /users/{id}/tokens/{tokenId}` | For a superadmin: see and revoke a user's tokens |

### Schema

In a new migration. Needs a human review.

- `api_tokens`: `id`, `user_id`, `name` (unique per user), `token_hash` (SHA-256, unique), `is_read_only`, `session_epoch` (the user's, when it was made), `expires_at`, `last_used_at`, `last_used_ip`, `revoked_at`, `created_at`.

### Open questions

- Whether a token can be limited to some groups or roles of its user. Recommendation: later. "Read only" or everything covers the first needs; for more, make a user for the script with the role it needs.
- Whether there are accounts that are not people (service accounts). Recommendation: later, for the same reason.
- Whether `last_used_at` is written at every call. Recommendation: at most once a minute per token, so a busy script does not write a row per call.

Done when: a script lists the servers and restarts a container with a token, the audit log names the token, the same token is refused a terminal, and a revoked one is refused everything.

## Ideas not scheduled

Suggested on 2026-12-08 and not chosen yet:

- ~~Container alerts: a container stopped, keeps restarting, or fails its health check.~~ Now phase 15 (2026-12-10).
- Publishing the container image to GitHub's registry on each release tag, so updating Kaze is `docker compose pull`.

Suggested on 2026-12-10 and not chosen yet:

- Muting alerts by hand: "no alerts for this server or check for N hours", for work done outside Kaze. Phase 15 already keeps quiet about what Kaze itself did.
- Compose files from a Git repository: a project takes its `compose.yaml` and `.env` from a repository (GitHub, GitLab and others, with a read-only token or deploy key stored like a registry login) instead of from the editor, and a push or a deploy hook fetches the newest files and deploys them. Kaze only fetches files; it builds no image, so "Git deploy, and why it is not here" below still holds. Put off on 2026-12-10.

## Git deploy, and why it is not here

"Git deploy" means Kaze itself watches a Git repository. On every push it fetches the code, builds the images from the Dockerfiles in it, and deploys the Compose file from the repository. That is how Coolify, Dokploy or Heroku work. Kaze would then be the CI system: it would need build machines, build caches, Git credentials and a place to keep build logs.

PLAN.md leaves it out (section 19), and that is settled (2026-12-08): Kaze will not become a CI system. It does not build images or read code from Git; it deploys images that are already built. The deploy hooks of phase 10 cover the same need in the usual way: the CI you already use (GitHub Actions, GitLab CI) builds and pushes the image, then calls Kaze to deploy it.
