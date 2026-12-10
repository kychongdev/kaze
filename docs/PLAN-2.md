# Kaze: plan for the next features

Status: proposed, 2026-12-08. Phases 10, 11, 12 and 13 are built (2026-12-10); the others are not. Each "Open questions" item has a recommendation; it becomes a decision when the phase starts.

This plan follows [PLAN.md](PLAN.md), whose phases 1 to 8 are built. Phase 9 (Swarm) stays in PLAN.md and is not scheduled; the phases below can come before or after it. The rules of PLAN.md hold here too: every operation declares its access and audit, schema changes go in a new migration and need a human review, secrets are never logged, and tests never touch the developer's own Docker.

## Contents

1. [Phase 10: deploy hooks](#phase-10-deploy-hooks)
2. [Phase 11: agent install over SSH](#phase-11-agent-install-over-ssh)
3. [Phase 12: uptime checks](#phase-12-uptime-checks)
4. [Phase 13: scheduled cleanup](#phase-13-scheduled-cleanup)
5. [Phase 14: volume backups](#phase-14-volume-backups)
6. [Ideas not scheduled](#ideas-not-scheduled)
7. [Git deploy, and why it is not here](#git-deploy-and-why-it-is-not-here)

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

- "Clean up now" is in the preview dialog. It runs the plan once on every server it covers.
- Kaze removes one thing at a time, with a short pause between, instead of one big prune. A big prune is what made the server slow.
- A stopped container counts from when it stopped, not from when it was made. Unused images count from when they were made.
- The images of a Compose project's current version are read from its files, with the variables of its `.env` file put in. A name that needs a variable Kaze cannot know is not kept by this rule.
- Kaze's time zone is the `TZ` of its process; `deploy/compose.yaml` sets `TZ` (UTC by default).
- A server that is offline gets one waiting run per plan. It starts when the server is back, at most four servers at once.
- A run is checked again before it starts: a plan that was deleted, turned off, or no longer covers the server is not run.
- Runs are kept 90 days. A run cut short because Kaze stopped is ended when Kaze starts again.
- The audit entry `docker.scheduled_prune` names the plan as its target. A scheduled run has no user; "Clean up now" names who pressed it.
- A failed run sends `cleanup_failed` to the plan's channels (webhook event `cleanup.failed`).

Done when: a weekly plan removes old images from two servers and the dashboard says how much space it freed on each.

## Phase 14: volume backups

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

Done when: a Compose project with a PostgreSQL volume is backed up every night to S3-compatible storage, the oldest backups are deleted as planned, and a backup is restored to a second server and the database works there.

## Ideas not scheduled

Suggested on 2026-12-08 and not chosen yet:

- Container alerts: a container stopped, keeps restarting, or fails its health check.
- Publishing the container image to GitHub's registry on each release tag, so updating Kaze is `docker compose pull`.

## Git deploy, and why it is not here

"Git deploy" means Kaze itself watches a Git repository. On every push it fetches the code, builds the images from the Dockerfiles in it, and deploys the Compose file from the repository. That is how Coolify, Dokploy or Heroku work. Kaze would then be the CI system: it would need build machines, build caches, Git credentials and a place to keep build logs.

PLAN.md leaves it out (section 19), and that is settled (2026-12-08): Kaze will not become a CI system. It does not build images or read code from Git; it deploys images that are already built. The deploy hooks of phase 10 cover the same need in the usual way: the CI you already use (GitHub Actions, GitLab CI) builds and pushes the image, then calls Kaze to deploy it.
