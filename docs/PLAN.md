# Kaze: server management tool plan

Status: agreed design, 2026-12-08. Nothing is built yet.

Kaze is a self-hosted dashboard for managing servers. It gives you full Docker management, a terminal into each server, preview URLs for containers, and CPU/RAM/disk/network monitoring. The backend is Go (chi, Postgres 19). The React UI starts once remote Docker management works.

## Contents

1. [Decisions made](#1-decisions-made)
2. [Architecture](#2-architecture)
3. [Libraries and components](#3-libraries-and-components)
4. [Project layout](#4-project-layout)
5. [Users, roles and permissions](#5-users-roles-and-permissions)
6. [Database schema](#6-database-schema)
7. [Agent protocol](#7-agent-protocol)
8. [HTTP API](#8-http-api)
9. [Docker features](#9-docker-features)
10. [Preview URLs](#10-preview-urls)
11. [Compose projects](#11-compose-projects)
12. [Monitoring and alerts](#12-monitoring-and-alerts)
13. [Swarm](#13-swarm)
14. [Security requirements](#14-security-requirements)
15. [Testing](#15-testing)
16. [Deployment](#16-deployment)
17. [Phases](#17-phases)
18. [To confirm during the build](#18-to-confirm-during-the-build)
19. [Out of scope](#19-out-of-scope)

## 1. Decisions made

### What Kaze is

| Topic | Decision |
|---|---|
| Audience | An internal tool for one organisation; no outside customers, no multi-tenancy |
| Size | About 50 servers; one control plane instance |
| Managed servers | Linux (amd64 or arm64) with systemd and Docker Engine 25 or newer |
| Where Kaze runs | A container next to Postgres 19, behind Caddy |
| Dashboard address | A real domain with HTTPS, always |
| Network assumption | The control plane is reachable from the public internet and is hardened for that |

### Agents

| Topic | Decision |
|---|---|
| How Kaze reaches servers | An agent on each server dials out to the control plane |
| Kaze's own host | Managed through an agent like every other server |
| Trust | The agent trusts the control plane fully and passes Docker traffic through unfiltered |
| Upgrades | The control plane serves the agent binary; an admin triggers the upgrade |

### Login and access

| Topic | Decision |
|---|---|
| Login | Local email and password; no single sign-on |
| Two-factor | TOTP, required for every user, from phase 1 |
| Email | None at first; superadmins hand out one-time setup links |
| Access model | About 50 permissions, grouped into roles that can be created and edited |
| Starter roles | Admin, Operator and Viewer, all editable |
| Scope | A role or permission is given for one server group or for all groups |
| Direct permissions | Can be given to a user on top of roles; they only add, never deny |
| Who manages access | Superadmins only |
| Sessions | End after 12 hours idle or 7 days in total |
| Audit log | Kept 1 year |

### Features

| Topic | Decision |
|---|---|
| Docker scope | The whole Docker API except image builds, file copy in and out of containers, and plugins |
| Editing containers | "Edit and recreate" for ports, environment, volumes, image version and restart policy |
| Public ports | Docker's own port mapping, with a warning and one list of every open port |
| Host terminal | Opens as root by default; a per-agent setting can name another user; closes after 30 minutes idle |
| Terminal audit | Records who, where and when; not what was typed |
| Preview URLs | Through the Kaze server and the agent tunnel; random names on `sslip.io` over plain HTTP |
| Preview access | Anyone with the link; no expiry; web traffic only |
| Monitoring storage | Plain Postgres, sampled every 5 seconds |
| Metrics retention | 24 hours raw, 14 days at 1 minute, 1 year at 1 hour |
| Container stats | Live only, no stored history |
| Alerts | Offline, CPU, memory and disk rules; webhook first, email second |
| Compose and stacks | The agent runs the Docker CLI; files are stored encrypted with version history |
| Projects started by hand | Shown read-only until Kaze is given their file |
| Swarm | Built last; adopts existing swarms automatically |

### API, UI and operations

| Topic | Decision |
|---|---|
| Router | `go-chi/chi/v5` |
| API contract | JSON endpoints are OpenAPI-first with `oapi-codegen`; streaming endpoints are written by hand |
| UI | React with Vite, TypeScript, Tailwind and shadcn/ui in `web/`. TanStack Router for pages, TanStack Query for data, xterm.js for the terminal, and API types generated from `api/openapi.yaml` |
| TLS | Caddy handles certificates; Kaze listens on plain HTTP behind it |
| First superadmin | Created by a command on the Kaze server |
| Backups | The operator's responsibility, with documentation; no built-in backup |

## 2. Architecture

One binary, two modes:

- `kaze server` is the control plane: the chi API, Postgres access, the preview proxy, and the embedded React UI.
- `kaze agent` is a small daemon on each managed server. It opens one outbound WebSocket to the control plane and keeps it open.

```
 Browser ──HTTPS──▶ Caddy ──▶ kaze server ──▶ Postgres 19
 Preview visitor ──HTTP──▶ Caddy ──┘   ▲
                                       │ one WebSocket per agent,
                                       │ yamux streams inside it
              ┌────────────────────────┼────────────────────────┐
         kaze agent               kaze agent               kaze agent
         (Kaze's host)            (server B)               (server C)
         docker.sock              docker.sock              docker.sock
         PTY / metrics            PTY / metrics            PTY / metrics
```

The agent is a "dumb pipe". yamux splits the single connection into many independent streams, and each stream is one of five kinds:

| Stream | Opened by | What the agent does |
|---|---|---|
| `docker` | Server | Pipes bytes to and from `/var/run/docker.sock` |
| `terminal` | Server | Spawns a shell in a PTY |
| `tcp` | Server | Connects to a port on a container on that host (used by preview URLs) |
| `command` | Server | Runs one Docker CLI command from a fixed allowlist (Compose, later stacks) |
| `metrics` | Agent | Pushes host samples every 5 seconds |

Consequences of this design:

- All Docker logic lives in the server. The official Docker client runs there with a custom dialer that opens a yamux stream, so it works against any server unmodified.
- Every server is reached the same way, through a `Connector` interface that returns a Docker client for a server ID. A direct-socket connector exists for local development only.
- Agents rarely need upgrading, because new Docker features are server-side changes.
- Live agent sessions are held in memory, so the control plane is a single instance.

## 3. Libraries and components

| Purpose | Library | Notes |
|---|---|---|
| Router | `go-chi/chi/v5` | Plus `go-chi/httprate` for rate limiting |
| API contract | `oapi-codegen/oapi-codegen` | Generates chi handler interfaces and Go types from `api/openapi.yaml` |
| Postgres driver | `jackc/pgx/v5` with `pgxpool` | The de facto standard driver |
| Queries | `sqlc-dev/sqlc` | Generates type-safe Go from SQL; no ORM |
| Migrations | `pressly/goose/v3` | Embedded in `internal/store/migration`; the server applies them on start unless `KAZE_AUTO_MIGRATE=false`, and `kaze migrate` runs them as a separate step |
| Docker and Swarm | `moby/moby/client` and `moby/moby/api` | Official SDK. `docker/docker` is deprecated as of Docker v29 and gets no further updates |
| Host metrics | `shirou/gopsutil/v4` | CPU, memory, disk, network, load |
| PTY | `creack/pty` | Standard for spawning shells |
| WebSocket | `coder/websocket` | Context-aware and actively maintained |
| Multiplexing | `hashicorp/yamux` | Many streams over one connection |
| Sessions | `alexedwards/scs/v2` with `pgxstore` | Server-side cookie sessions |
| Password hashing | `golang.org/x/crypto/argon2` | argon2id |
| Two-factor | `pquerna/otp` | TOTP |
| IDs | `google/uuid` | UUIDv7, generated in Go |
| Request validation | `getkin/kin-openapi` (`openapi3filter`) | Every request is checked against `api/openapi.yaml` before a handler runs. Rules the spec cannot express live in the feature packages |
| CLI | `spf13/cobra` | `server`, `agent`, `migrate`, `user` subcommands |
| Logging | `log/slog` | Standard library |
| Config | `caarlos0/env/v11` | Environment variables into a struct. Chosen over Viper: Kaze has no config file and no flags that mirror settings |
| Preview proxy | `net/http/httputil` | Standard library reverse proxy |
| Integration tests | `testcontainers/testcontainers-go` | Real Postgres and Docker-in-Docker |
| Test assertions | `stretchr/testify` | `assert` and `require` only |
| Lint and security scans | `golangci-lint` v2, `govulncheck`, `gosec` | Config in `.golangci.yml`; the scanners and `oapi-codegen` are pinned in `go.tool.mod` |
| Releases | `goreleaser` | Linux amd64 and arm64 binaries |
| Compose file checks (optional) | `compose-spec/compose-go/v2` | Validate a file and detect `build:` sections before deploying |

Other components:

| Component | Role |
|---|---|
| Postgres 19 | The only data store |
| Caddy | TLS for the dashboard; receives preview URLs; proxies both to Kaze |
| `sslip.io` | Public wildcard DNS used for preview hostnames when no domain is configured |
| Vite, React 19, Tailwind 4, shadcn/ui | The dashboard UI in `web/`. shadcn/ui uses the Base UI primitives, the `sera` style and Remix icons (preset `b2dJpEB0dd`). Packages are managed with npm. The look and feel is written down in `web/DESIGN.md` |
| TanStack Router, TanStack Query | Pages with type-checked links, and loading data with caching and refetching. Lists that change by themselves (servers, containers) are fetched again every 5 seconds |
| `openapi-typescript`, `openapi-fetch` | `npm run generate` writes `web/src/api/schema.d.ts` from `api/openapi.yaml`, so a changed API breaks the dashboard's build instead of its users |
| xterm.js | The terminal in the browser. It is loaded only when someone opens a terminal |

Why the Compose library is not embedded: Compose v5 ships an official Go SDK (`docker/compose/v5`), but it still depends on the deprecated `docker/docker` module, which conflicts with `moby/moby/client`. It also pulls in the Docker CLI, buildx and BuildKit, and it needs local access to files on the target server. Having the agent run `docker compose` avoids all three problems.

## 4. Project layout

```
api/openapi.yaml   the API contract; Go types and handler interfaces are generated from it
cmd/kaze/          the commands, one file each: server, migrate, user, token, agent, genkey, version. No logic
internal/
  app/         the one place services are wired together (manual constructors); runs the server
  config/      env config
  api/         chi router, middleware, handlers; api/openapi is the generated code
  identity/    users, passwords, TOTP, setup links, login throttling
  secret/      AES-256-GCM sealing, random tokens and keys
  access/      permission catalog, roles, groups, grants, the Can() check
  audit/       audit log writer, reader and monthly partitions
  store/       sqlc-generated code, queries/*.sql and migration/*.sql
  fleet/       servers, enrollment tokens, agent credentials and the registry logins of groups
  tunnel/      many streams over one connection (yamux); how a stream starts
  hub/         the live tunnel of every connected agent; implements Connector
  agent/       what runs on a managed server: enroll, reconnecting tunnel, Docker pipe, systemd install
  docker/      Docker operations over the moby client; the `Connector` interface and the direct connector
  testdb/      PostgreSQL in Docker for integration tests (build tag `integration`)
  testdocker/  a Docker daemon in a container for integration tests (build tag `integration`)
  preview/     preview hostnames, their storage and the reverse proxy
  compose/     Compose projects: storage, versions, deploy
  metrics/     ingest, rollups, retention, history and live fan-out
  alerts/      rules, channels, the checks every 15 seconds, delivery
  mail/        plain-text email over SMTP
  upgrade/     the agent binaries Kaze hands out, and upgrading an agent to them
  terminal/    host terminals over the tunnel; the record of sessions
  swarm/       cluster routing, Swarm resources, stacks               (phase 9)
web/           the dashboard (React, Vite, shadcn/ui). `web/embed.go` puts its build into the binary when built with the `embedui` tag
deploy/        the reference deployment (Dockerfile, compose.yaml, Caddyfile, README.md) and compose.dev.yaml (development database)
.github/       CI: tests, lint, security scans; release builds on a version tag
Makefile, .golangci.yml, .goreleaser.yaml, .env.example, CLAUDE.md
docs/PLAN.md
```

The layout is flat and by feature: one package per feature, no layers inside them. Packages are singular and lowercase. Interfaces are added only where a second implementation exists (the `Connector` in phase 2 is the first).

## 5. Users, roles and permissions

### The model

- **Superadmin** is a flag on the user. A superadmin can do everything everywhere and cannot be locked out by editing a role. Only superadmins manage users, roles, permissions and server groups.
- **Permissions** are a fixed list defined in code (the catalog below). Each one allows one kind of action on one kind of thing.
- **Roles** are named sets of permissions, stored in the database. Superadmins create, edit, copy and delete them.
- **Role assignments** give a user a role for one server group, or for all groups.
- **Direct permissions** give a user a single permission for one group or for all groups, on top of their roles. They only add.
- **Server groups** hold servers (for example `staging`, `production`). Every server belongs to exactly one group.

A user's access to a server is everything their roles give for that server's group, plus their direct permissions for it. There are no deny rules.

One function, `can(user, permission, server)`, is the only place this is decided. A chi middleware calls it on every route, including WebSocket and SSE upgrades.

### Permission catalog

| Area | Permission | Allows |
|---|---|---|
| Servers | `server.view` | See the server, its status and Docker information |
| | `server.enroll` | Create enrollment tokens for the group; replace a server's agent credential |
| | `server.edit` | Rename a server |
| | `server.remove` | Remove a server and revoke its agent |
| | `server.upgrade_agent` | Trigger an agent upgrade |
| | `server.install_ssh` | Install and repair agents over SSH; Kaze connects to the address typed in (PLAN-2 phase 11) |
| | `terminal.open` | Open a host terminal |
| | `metrics.view` | See live and historical metrics |
| Containers | `container.view` | List and inspect containers; live stats |
| | `container.view_env` | See environment variables unhidden |
| | `container.logs` | Read container logs |
| | `container.create` | Create containers |
| | `container.edit` | Edit and recreate a container; rename it |
| | `container.start_stop` | Start, stop, restart, kill, pause and unpause |
| | `container.remove` | Remove containers |
| | `container.exec` | Open a shell inside a container |
| | `container.publish_ports` | Create or edit a container with a port open to the internet |
| Images | `image.view` | List and inspect images |
| | `image.pull` | Pull and tag images |
| | `image.remove` | Remove images |
| Volumes | `volume.view` | List and inspect volumes |
| | `volume.create` | Create volumes |
| | `volume.remove` | Remove volumes |
| Networks | `network.view` | List and inspect networks |
| | `network.create` | Create networks; connect and disconnect containers |
| | `network.remove` | Remove networks |
| System | `system.prune` | Prune unused images, volumes, networks and build cache |
| Registries | `registry.view` | See which private registries the group has |
| | `registry.manage` | Add, change and remove registry logins |
| Previews | `preview.view` | See open previews |
| | `preview.create` | Open a preview URL for a container |
| | `preview.remove` | Close a preview |
| Compose | `compose.view` | List projects and their containers |
| | `compose.view_file` | Read the stored Compose and `.env` files |
| | `compose.deploy` | Save a new version, deploy, roll back, import, pull, restart, take down |
| | `compose.remove` | Delete a project, and remove its volumes when taking it down |
| Alerts | `alert.view` | See rules and past alerts |
| | `alert.manage` | Create and change rules and delivery channels |
| Uptime | `check.view` | See uptime checks, their history and outages (PLAN-2 phase 12) |
| | `check.manage` | Create, change and delete uptime checks; Kaze calls the address typed in |
| Backups | `backup.view` | See backup plans, destinations, runs and backups |
| | `backup.manage` | Create and change backup plans and destinations; holds the storage keys |
| | `backup.restore` | Restore a backup into a volume, also over the files of an existing one |
| Audit | `audit.view` | Read audit entries for the group's servers |
| Swarm | `swarm.view` | See clusters and nodes |
| | `swarm.manage_nodes` | Promote, demote, drain, label and remove nodes |
| | `swarm.manage_membership` | Init, join and leave |
| | `swarm.join_tokens` | Read and rotate join tokens |
| | `service.view` | List and inspect services and tasks |
| | `service.logs` | Read service logs |
| | `service.deploy` | Create, update, scale and roll back services |
| | `service.remove` | Remove services |
| | `stack.deploy` | Deploy and roll back stacks |
| | `stack.remove` | Remove stacks |
| | `secret.view` | List secrets and configs by name |
| | `secret.manage` | Create and remove secrets and configs |
| Settings | `settings.manage` | Change Kaze-wide settings, such as the setup script (PLAN-2 phase 11). It applies to all of Kaze, whatever group it is given for |

### Starter roles

These are seeded on first start and can be edited, copied or deleted like any other role.

| Role | Contains |
|---|---|
| Viewer | Every `*.view` permission except `container.view_env` and `compose.view_file`, plus `container.logs`, `service.logs` and `metrics.view` |
| Operator | Viewer, plus creating, editing, starting, stopping and removing containers; pulling and removing images; creating and removing volumes and networks; previews; Compose and stack deploys; `container.view_env` and `compose.view_file` |
| Admin | Every permission in the catalog, including `terminal.open`, `container.exec`, `container.publish_ports`, `system.prune`, registry and server management, alerts and audit |

## 6. Database schema

All IDs are UUIDv7 unless noted. All tables have `created_at`; mutable ones have `updated_at`.

### Identity and access

| Table | Columns | Notes |
|---|---|---|
| `users` | `id`, `email` (citext, unique), `name`, `password_hash`, `is_superadmin`, `totp_secret_enc`, `totp_confirmed_at`, `totp_last_step`, `session_epoch`, `disabled_at` | A user cannot log in until a password and TOTP are set. `totp_last_step` stops a code being used twice. Raising `session_epoch` ends all of the user's sessions |
| `setup_links` | `id`, `user_id`, `token_hash`, `totp_secret_enc`, `created_by`, `expires_at`, `used_at` | One-time link to set a password and enrol TOTP; 24 hour expiry. Also used for resets |
| `sessions` | `token` (pk), `data`, `expiry` | The `scs` pgxstore table |
| `server_groups` | `id`, `name` (unique), `description` | |
| `roles` | `id`, `name` (unique), `description`, `is_starter` | |
| `role_permissions` | `role_id`, `permission` | Primary key is both columns |
| `role_assignments` | `id`, `user_id`, `role_id`, `group_id` (nullable) | A null `group_id` means all groups |
| `user_permissions` | `id`, `user_id`, `permission`, `group_id` (nullable) | Direct, add-only grants |

### Servers and agents

| Table | Columns | Notes |
|---|---|---|
| `servers` | `id`, `group_id`, `name` (unique), `hostname`, `os`, `arch`, `kernel`, `agent_version`, `docker_version`, `is_kaze_host`, `last_seen_at` | Online status is in memory; `last_seen_at` is for display. A group cannot be deleted while it has servers. The Swarm columns (`cluster_id`, `swarm_node_id`, `swarm_role`) come in phase 9 |
| `enrollment_tokens` | `id`, `token_hash` (unique), `group_id`, `server_name`, `server_id` (nullable), `is_kaze_host`, `created_by`, `expires_at`, `used_at` | Single use, 1 hour expiry. `server_id` is set when the token gives an existing server a new credential. Tokens are deleted a day after they expire |
| `agent_credentials` | `server_id` (pk), `token_hash` (unique), `rotated_at`, `revoked_at` | SHA-256 of a random 32-byte token. A server has at most one |
| `registries` | `id`, `group_id`, `name`, `host`, `username`, `password_enc` | For private image pulls. `host` is the registry as image names write it (`ghcr.io`, `registry.example.com:5000`); one login per group and host. Kaze picks the login by the host in the image name |

### Previews and projects

| Table | Columns | Notes |
|---|---|---|
| `previews` | `id`, `server_id`, `container_id`, `container_name`, `port`, `name` (unique, 16 random characters), `created_by`, `created_at` | The row is deleted when the preview is closed, and with its server. The container name lets a preview survive "edit and recreate". One port of one container has one preview: opening it again returns the same link |
| `projects` | `id`, `kind` (`compose` or `stack`), `server_id` (nullable), `cluster_id` (nullable), `name`, `current_version_id` | A Compose project belongs to a server; a stack belongs to a cluster |
| `project_versions` | `id`, `project_id`, `version`, `compose_enc`, `env_enc`, `created_by`, `deployed_at` | The last 20 versions are kept |

### Audit

| Table | Columns | Notes |
|---|---|---|
| `audit_log` | `id` (bigint identity), `at`, `user_id`, `ip`, `action`, `server_id`, `target`, `detail` (jsonb), `result` (`ok`, `denied`, `error`) | Append only; partitioned by month; partitions older than 1 year are dropped |
| `terminal_sessions` | `id`, `user_id`, `user_email`, `server_id`, `server_name`, `kind` (`host` or `exec`), `container_id`, `client_ip`, `started_at`, `ended_at` | Who had a shell, where and when. Content is not recorded. The email and the server name are kept so the row still says who and where after the user or the server is deleted. A shell is not opened when its row cannot be written. A kept shell's ID is its row's ID. Open rows are checked against the agent's list when it connects and once a minute |

### Metrics

| Table | Columns | Retention |
|---|---|---|
| `metric_host` | `server_id`, `at`, `cpu_pct`, `load1`, `load5`, `load15`, `mem_used`, `mem_total`, `swap_used`, `swap_total` | 24 hours |
| `metric_disk` | `server_id`, `at`, `mount`, `used`, `total` | 24 hours |
| `metric_net` | `server_id`, `at`, `iface`, `rx_bps`, `tx_bps` | 24 hours |
| `metric_host_1m`, `metric_disk_1m`, `metric_net_1m` | Same keys, with average and maximum per minute | 14 days |
| `metric_host_1h`, `metric_disk_1h`, `metric_net_1h` | Same keys, with average and maximum per hour | 1 year |

- Raw and 1-minute tables are range-partitioned by day on `at`. Kaze creates yesterday's, today's and tomorrow's partitions at start and every hour, and drops a day once all of it is older than the retention, so there is no extension to install. Raw data is therefore kept between 24 and 48 hours.
- The 1-hour tables are small and not partitioned; old rows are deleted.
- Every table has a foreign key to `servers` with `ON DELETE CASCADE`: a deleted server's history goes with it.
- At 50 servers this is roughly 7 million raw rows a day across the three tables, all dropped after 24 hours.

### Added in later phases

| Phase | Tables |
|---|---|
| 8 (alerts) | `alert_channels`, `alert_rules`, `alert_rule_channels` and `alert_events`, in `00008_alerts.sql`. A channel's settings are stored encrypted; an alert keeps the rule's and server's names, so it outlives both |
| 9 (Swarm) | `clusters` (`id`, `group_id`, `swarm_cluster_id`, `name`) |

## 7. Agent protocol

### Enrollment

1. A user with `server.enroll` creates an enrollment token for a group and a server name. The token is shown once, expires in 1 hour and works once. On the Kaze machine itself `kaze token create --group <name> --server-name <name>` does the same, which is how the first server is added.
2. On the target server: `kaze agent enroll --server https://kaze.example.com --token <token>`. The token can also come from the `KAZE_ENROLL_TOKEN` environment variable, to keep it out of the process list.
3. The agent posts the token and host facts to `/api/v1/agent/enroll`. The server creates the `servers` row, generates a 32-byte credential, stores its SHA-256 and returns the server ID and credential.
4. The agent writes them to `/etc/kaze/agent.json` (mode 0600, root). It refuses to read that file if others can read it, and refuses to replace it without `--force`.
5. `kaze agent install` writes a systemd unit, enables it and starts it. `kaze agent run` is what the unit runs.

The agent only talks to an `https://` address. Plain `http://` is accepted for this machine itself (localhost), for development. It follows no redirects, so the token and the credential cannot be sent anywhere else.

**Replacing a credential.** `POST /servers/{id}/rotate-credential` takes the credential away at once: the agent is disconnected and cannot come back. The answer is a new enrollment token for the same server. Someone runs `kaze agent enroll --force` with it on the server, and the server is back under its old ID. This is a manual step on purpose: when a credential may have leaked, whoever holds it must not be handed the new one over the old connection.

### Connection

- The agent opens `wss://<server>/api/v1/agent/connect` with `Authorization: Bearer <credential>`, plus its agent version (`X-Kaze-Agent-Version`) and protocol version (`X-Kaze-Protocol`, now `3`).
- The server checks the credential and protocol version, upgrades to WebSocket and wraps the connection in a yamux session. Either side can then open streams.
- One session per server. A new connection from the same server replaces the old one.
- The server marks the server offline the moment the session closes. Each side pings the other every 30 seconds and gives the connection up when no answer comes within 10, so a server that lost power is noticed in under a minute.
- The agent reconnects with exponential backoff and jitter, from 1 second up to a 60 second cap. After a connection that worked it starts from 1 second again.
- Kaze speaks every protocol version from `tunnel.MinProtocolVersion` up to its own, and keeps the version each connected agent speaks (`hub.Protocol`), so a feature that needs a newer one can keep the old behaviour with an older agent. A version outside that range, older or newer, is rejected with status 426 and the server's version in the `X-Kaze-Protocol` response header, and the server is shown as `agent_outdated`. Kaze keeps that in memory only; the agent retries once a minute, so it is known again soon after a restart.
- A credential that is refused (401) cannot be fixed by trying again quickly. The agent logs what to do and retries once a minute.
- Once an agent is connected, Kaze asks the server's Docker what kind of machine it is (hostname, OS, kernel, Docker version) and stores the answer. What the agent sent at enrollment is used until then.
- When Kaze shuts down it closes every tunnel first. The HTTP server would otherwise wait for connections that never end by themselves.

### Streams

Every stream starts with a 1-byte type and a length-prefixed JSON header (4 bytes of length, at most 64 KiB). The other side answers with one byte: `0` to accept, or `1` followed by a length-prefixed reason to refuse. So a stream that cannot be served fails with words ("Docker is not reachable on this server"), not with a connection that just closes.

`docker`, `terminal`, `tcp`, `command`, `upgrade`, `shell` and `reboot` (opened by Kaze) and `metrics` (opened by the agent) are served. An agent refuses a type it does not know and says that it must be upgraded; Kaze refuses every stream an agent opens except `metrics`.

Serving `terminal` and `metrics` did not need a new protocol version: version 1 already described the stream, and an agent from before phase 4 refuses it with words ("upgrade the agent") while its Docker streams keep working. A new version would have locked those agents out of everything. The same holds for `upgrade` (phase 8), with more reason: a new version would have locked out the very agents that need upgrading.

`reboot` did get protocol 3, though nothing else changed: the server page offers the button only to an agent that can reboot, and the version is how Kaze knows before it asks. Kaze speaks 1 to 3, so older agents still connect.

| Type | Header | Body |
|---|---|---|
| `docker` | none | Raw bytes, copied both ways to the Docker socket |
| `terminal` | `cols`, `rows` | Frames of 1 byte kind, 4 bytes length and a payload of at most 32 KiB: `data` (1, terminal bytes, both ways), `resize` (2, columns and rows as 2 bytes each, from Kaze), `exit` (3, the exit code as 4 bytes, from the agent, last) |
| `shell` (protocol 2) | `action` (`open`, `attach`, `end`, `list`), `id`, and to open: the size, the idle limit and warning, and for a container shell its `container`, `command` and `user` | A shell the agent keeps when no stream is attached, with its last 256 KiB of output. `open` and `attach` carry the frames of `terminal`, plus `idle_warning` (4, seconds left as 4 bytes), `closed` (5, why the agent let the stream go as 1 byte: idle, ended, taken over by another stream, agent stopping) and `replayed` (6, empty); `attach` replays the kept output first, and `replayed` says where it ends, so the browser's terminal does not answer questions in old output. `end` closes once the shell is gone. `list` answers one JSON line of the shells it keeps |
| `tcp` | `container` (a name or an ID), `port` | Raw bytes, copied both ways to that container's port |
| `command` | `name` (from the allowlist), typed arguments, `project` | Stdin carries the files; frames back: `stdout`, `stderr`, `exit`, and from protocol 2 `installed` once the project's files are on disk |
| `metrics` | none | Newline-delimited JSON samples, from the agent, at most 64 KiB each, 64 disks and 64 interfaces |
| `upgrade` | `version`, and per platform (`linux/amd64`) the binary's `sha256` and `size` | One JSON line from the agent once it is done: empty, or `error` in words |
| `reboot` (protocol 3) | none | The agent runs `systemctl reboot`, then answers one JSON line: empty, or `error` in words. The line may not come: the server going down takes the stream with it, which Kaze takes as a reboot under way. Refused while a Compose command or an upgrade runs |

Rules for specific streams:

- **`tcp`:** the agent looks up the container's address from Docker itself and connects only to that. It will not connect to arbitrary hosts or ports: the header must look like a container name, and what is not a container on that server is refused. A container on the host's own network is reached at 127.0.0.1; one on several networks at the address of the first network by name. A refusal says why in words ("The container is not running."), and the preview page repeats them.
- **`command`:** the allowlist is `compose_up`, `compose_pull`, `compose_restart` and `compose_down`; phase 9 adds `stack_deploy` and `stack_rm`. The project's files follow the header, and the agent sends back what the command prints, then its exit code. The agent builds the argument list from typed fields and never runs a string from the server through a shell.

### Agent settings

| Setting | Default | Purpose |
|---|---|---|
| `shell_user` | `root` | The user the host terminal runs as. Set at enrollment with `--shell-user`. An agent that is not root can only start a shell as itself |
| `no_terminal` | off | Disables the terminal stream on this host. Set at enrollment with `--no-terminal`. It lives in the agent's own config file, so Kaze cannot turn the terminal back on |
| `ca_file` | system roots | A private CA for verifying the control plane |
| `docker_host` | `unix:///var/run/docker.sock` | Where the Docker daemon listens |
| `projects_dir` | `/var/lib/kaze/projects` | Where Compose files are written before running. Each project gets a folder of its own, readable by root only |

Settings live in `/etc/kaze/agent.json`, next to the address of Kaze, the server ID and the credential. All of these exist now.

### Other behaviour

- The agent runs as root, because it needs the Docker socket and has to spawn shells.
- While disconnected it keeps the last 10 minutes of samples in memory and sends them on reconnect.
- **Upgrades (phase 8):** Kaze opens an `upgrade` stream with its version and the SHA-256 and size of each binary it has. The agent downloads the binary for its own platform from `GET /api/v1/agent/binary` with its credential, checks size and checksum, runs it once to see that `kaze version` names the expected version, renames it over its own binary and then replaces its process with it (`exec`), keeping the process ID, so systemd sees only a new version. It refuses while a Compose command runs, and no command starts while it upgrades. Any failure leaves the old binary in place and says why.

## 8. HTTP API

Everything is under `/api/v1`. Conventions:

- `api/openapi.yaml` is the source of truth for JSON endpoints. Handler interfaces and types are generated from it, and the TypeScript client for the UI is generated from the same file.
- Streaming endpoints (WebSocket and server-sent events) are in the spec like every other endpoint, so they get the same permission check and audit entry. What flows over them is written by hand and described in the spec in words.
- JSON errors use RFC 9457 problem details.
- Cookie session auth for browsers; bearer credential for agents. In the spec an agent operation is marked `x-kaze-access: agent`: no user can call it, not even a superadmin, and a credential opens nothing else.
- WebSocket for two-way streams (terminal, exec). Server-sent events for one-way streams (logs, stats, events, pull progress, live metrics).
- List and action endpoints return Kaze-defined types. Inspect endpoints pass Docker's JSON through, with environment variables hidden unless the user has `container.view_env`.
- A server or group the user may not know about answers 404, in the same words as one that does not exist. One the user can see, but without the needed permission, answers 403.
- Docker's own failures keep Docker's words: 404, 409 and 400 as Docker gave them, 502 when the daemon itself failed (for example "port is already allocated"), 503 when the server is offline.

### Auth and access

| Method and path | Purpose |
|---|---|
| `POST /auth/login` | Step 1: email and password |
| `POST /auth/login/totp` | Step 2: the 6-digit code; starts the session |
| `POST /auth/logout` | End the session |
| `GET /auth/me` | Current user and their effective permissions per group |
| `GET, POST /auth/setup/{token}` | Open a setup link; set a password and enrol TOTP |
| `POST /auth/password` | Change own password |
| `GET, POST /users`; `GET, PATCH, DELETE /users/{id}` | Superadmin only |
| `POST /users/{id}/setup-link` | Issue a setup or reset link; superadmin only |
| `GET /permissions` | The permission catalog |
| `GET, POST /roles`; `GET, PATCH, DELETE /roles/{id}` | Superadmin only for writes |
| `GET, PUT /users/{id}/access` | A user's role assignments and direct permissions; superadmin only |
| `GET, POST /groups`; `GET, PATCH, DELETE /groups/{id}` | Superadmin only for writes |
| `GET /audit` | Filter by user, server, action and time |

### Servers and agents

| Method and path | Purpose |
|---|---|
| `GET /servers`; `GET, PATCH, DELETE /servers/{id}` | Only servers the user can see. Each has a `status`: `online`, `offline` or `agent_outdated`. Removing a server disconnects its agent for good |
| `POST /groups/{id}/enrollment-tokens` | Create an enrollment token |
| `POST /servers/{id}/rotate-credential` | Take the agent's credential away and get a token to enroll the server again |
| `POST /servers/{id}/upgrade-agent` | Upgrade the agent to this Kaze's version; answers once the new binary is in place |
| `GET /servers/{id}/terminal` | WebSocket host terminal (phase 4) |
| `GET /servers/{id}/terminals`; `GET /servers/{id}/terminals/{tid}/attach`; `DELETE /servers/{id}/terminals/{tid}` | The caller's open terminals the agent keeps (everyone's for a superadmin who asks), reconnecting to one (owner only), ending one (owner or superadmin) |
| `POST /agent/enroll` | Called by `kaze agent enroll`. No login: the token is the proof. Rate limited like a login |
| `GET /agent/connect` | Called by `kaze agent run`. The agent's tunnel (WebSocket) |
| `GET /agent/binary?os=&arch=` | Called by an upgrading agent, with its credential. The binary for its platform |

### Docker, per server

All under `/servers/{id}/docker`.

| Resource | Endpoints |
|---|---|
| System | `GET /info`, `GET /version`, `GET /df`, `GET /events` (SSE), `POST /prune` |
| Containers | `GET, POST /containers`; `GET, DELETE /containers/{cid}`; `POST /containers/{cid}/{start,stop,restart,kill,pause,unpause,rename}`; `POST /containers/{cid}/recreate` (edit and recreate); `GET /containers/{cid}/logs` (SSE); `GET /containers/{cid}/stats` (SSE); `GET /containers/{cid}/top`; `GET /containers/{cid}/exec` (WebSocket) |
| Images | `GET /images`; `POST /images/pull` (SSE progress); `GET, DELETE /images/{iid}` (`DELETE ...?tag=name` takes one name off and keeps the image); `POST /images/{iid}/tag`; `POST /images/prune` |
| Volumes | `GET, POST /volumes`; `GET, DELETE /volumes/{name}`; `POST /volumes/prune` |
| Networks | `GET, POST /networks`; `GET, DELETE /networks/{nid}`; `POST /networks/{nid}/{connect,disconnect}`; `POST /networks/prune` |

Across servers:

| Method and path | Purpose |
|---|---|
| `GET /ports` | Every published port on every server the user can see, each marked public or not. Servers that did not answer are listed by ID |
| `GET, POST /groups/{id}/registries`; `PATCH, DELETE /registries/{rid}` | Private registry logins. A password goes in and never comes out |

Event streams (SSE) send named messages with a JSON body:

| Stream | Messages |
|---|---|
| Logs | `log` for each line, then `end` (unless following) |
| Stats | `stats` about once a second, then `end` when the container stops |
| Events | `event` for each Docker event |
| Pull | `progress`, then `done` |

A failure before the first message is a normal error response. After that it is a last message named `error` with a problem body. A quiet stream gets a `: ping` comment every 15 seconds. A pull is written to the audit log when it ends, with its real outcome.

Exec (WebSocket): binary messages are terminal bytes in both directions. The browser may send the text message `{"type":"resize","cols":120,"rows":40}`. The server sends `{"type":"exit","code":0}` and closes when the command ends, and `{"type":"idle"}` and closes after `KAZE_TERMINAL_IDLE` without activity: a message from the browser or output from the shell. A minute before, it sends `{"type":"idle_warning","seconds":60}` (half the limit when the limit is shorter than two minutes); any activity starts the wait over. Anything else closes the connection. The host terminal speaks the same messages. A browser on another site is refused by its `Origin`.

### Previews

| Method and path | Purpose |
|---|---|
| `GET /previews` | Every open preview the user can see, and whether previews are set up at all |
| `GET /previews/tls-check` | For the web server in front of Kaze: is this hostname an open preview? No login |
| `POST /servers/{id}/previews` | Open a preview for a container and port; returns the URL |
| `DELETE /previews/{pid}` | Close a preview |

Preview traffic itself is not under `/api/v1`. Any request whose hostname falls under the preview domain goes to the preview proxy.

### Compose projects

All under `/servers/{id}/compose`.

| Method and path | Purpose |
|---|---|
| `GET /` | List projects, including ones started by hand (marked read-only) |
| `GET, DELETE /{name}` | Project detail; take down and delete |
| `PUT /{name}` | Save a new version and deploy it (SSE output) |
| `GET /{name}/versions`; `GET /{name}/versions/{n}` | Version history and file contents |
| `POST /{name}/rollback` | Redeploy an earlier version |
| `POST /{name}/{down,pull,restart}` | Project actions |
| `POST /{name}/import` | Give Kaze the file for a hand-started project |

### Metrics, alerts and health

| Method and path | Purpose |
|---|---|
| `GET /servers/{id}/metrics?from=&to=` | History, the last hour by default and at most 400 days; picks the raw, 1-minute or 1-hour table from the range and says which |
| `GET /servers/{id}/metrics/live` | SSE, one event per sample |
| `GET /metrics/overview` | Latest sample for every visible server |
| `GET, POST /alert-rules`; `PUT, DELETE /alert-rules/{id}` | Rules, filtered and checked by the groups the user holds `alert.view` and `alert.manage` for. A rule for every server needs the permission for every group |
| `GET, POST /alert-channels`; `PATCH, DELETE /alert-channels/{id}`; `POST /alert-channels/{id}/test` | Channels; changing them needs `alert.manage` for every group, as a channel can be told about any server. A webhook address or bot token is never sent back |
| `GET /alert-events?open=&before_id=&limit=` | The alerts that fired, newest first |
| `GET /healthz`, `GET /readyz` | Liveness and readiness; no auth |

Swarm endpoints are listed in [section 13](#13-swarm).

## 9. Docker features

### In scope

Containers, images, volumes, networks, system information, events, logs, stats, exec, pruning and private registries: everything in the per-server table above.

### Left out

- Building images. Kaze pulls images built elsewhere.
- Copying files in and out of containers.
- Docker plugins.

### Edit and recreate

Docker cannot change most settings on an existing container, so editing means recreating it.

1. Kaze reads the container's full configuration.
2. The user changes ports, environment variables, volumes, the image version or the restart policy.
3. Kaze shows what will change. If the container has data outside a volume, it warns that the data will be lost. (This step is the dashboard's; the API only applies the edit.)
4. Kaze pulls the image if needed, stops and renames the old container, creates and starts the new one, then removes the old one. If the new one fails to start, the old one is put back.

A container that was stopped stays stopped. A container that removes itself when it stops (`--rm`) is refused, because there would be nothing to put back. Containers that belong to a Compose project are not treated differently yet; whether editing them here should be refused is still open (section 18).

This also covers "update to a newer image".

### Public ports

- A public port is Docker's own port mapping, for example container port 3306 on host port 3306. You connect to `server-ip:3306`.
- Adding or changing a port on an existing container goes through edit and recreate.
- Publishing a port needs the `container.publish_ports` permission, separate from creating a container.
- "Public" means bound to any host address that is not the server's own loopback address. A port left without an address is bound to every address, so it is public.
- Kaze warns when a port is opened to all addresses, and `GET /ports` backs one page that lists every public port on every server.
- Kaze does not restrict which IP addresses can connect. A database opened this way is visible to the whole internet and needs a strong password.

### Kaze's own containers

Kaze's own host is a normal server in the dashboard (`servers.is_kaze_host`). Kaze warns before stopping, recreating or removing its own containers or its Postgres. The warning comes with the dashboard and the reference deployment (phase 3); the API does not have it yet.

## 10. Preview URLs

A preview URL lets anyone with the link open a web app running in a container, without publishing a port.

### How a request flows

```
Visitor ──HTTP──▶ Caddy ──▶ Kaze preview proxy ──tcp stream──▶ agent ──▶ container port
```

1. A user with `preview.create` picks a container and a port.
2. Kaze generates a 16-character random name and returns `http://<name>.<preview domain>`.
3. A visitor opens the URL. DNS resolves it to the Kaze server, and Caddy passes it to Kaze.
4. Kaze sees the hostname is under the preview domain, looks up the name, and opens a `tcp` stream to that server's agent.
5. The agent connects to the container's port, and the request and response flow through.

### The preview domain

One setting, `KAZE_PREVIEW_DOMAIN`, controls the hostnames. Without it there are no previews: Kaze cannot know its own public address, and guessing one would hand out links that do not work. A bare host name means plain http; `https://` in front means https; a port is kept in every link (`http://preview.localhost:8080` on a development machine).

Kaze refuses to start when the preview domain is the dashboard's host name, a parent of it, or under it (the last is allowed for `localhost`, in development).

| Setup | Value | Example URL | Protocol |
|---|---|---|---|
| No domain of your own | `<kaze-server-ip>.sslip.io` | `http://k3f9x2ab7q1m8z4w.203.0.113.10.sslip.io` | HTTP |
| Own domain | `preview.example.com`, with a wildcard DNS record pointing at the Kaze server | `https://k3f9x2ab7q1m8z4w.preview.example.com` | HTTPS |

`sslip.io` is a public DNS service that resolves any hostname containing an IP address to that address, so no DNS setup is needed. With your own domain, Caddy issues a certificate for each preview hostname the first time it is used, after asking Kaze whether that name is a real open preview.

Caddy configuration for the `sslip.io` setup:

```
kaze.example.com {
    reverse_proxy kaze:8080
}

http://*.203.0.113.10.sslip.io {
    reverse_proxy kaze:8080
}
```

### Rules

- **Access:** anyone with the link can open it. The random name is the only protection.
- **Lifetime:** no expiry. A preview stays open until someone closes it. One page lists every open preview.
- **Traffic:** HTTP and WebSockets only. Databases and other protocols use public ports ([section 9](#9-docker-features)).
- **Targets:** ordinary containers on a network the host can reach. Swarm services are added in phase 9, and only for services that publish a port.
- **Recreated containers:** a preview follows its container by name, so it keeps working after edit and recreate.
- **Stopped containers:** the URL shows a plain "not running" page and the preview stays listed.
- **Not for production:** all preview traffic passes through the Kaze server.
- **Isolation:** preview hostnames are never under the dashboard's hostname, and the session cookie is host-only, so a previewed app cannot read a Kaze login.

## 11. Compose projects

- **Storage:** Kaze stores each project's Compose file and `.env` file in Postgres, encrypted, and keeps the last 20 versions.
- **Deploy:** Kaze sends the files to the agent over a `command` stream. The agent writes them to `/var/lib/kaze/projects/<name>/` and runs `docker compose up -d`. Output streams back to the browser.
- **Rollback:** redeploys an earlier stored version.
- **Status:** Kaze lists a project's containers server-side by the `com.docker.compose.project` label, so status does not need the CLI.
- **Hand-started projects:** projects found by label that Kaze has no file for are shown read-only. Importing their file makes them manageable.
- **Builds:** files with a `build:` section are refused, because builds are out of scope.
- **Relative paths:** bind mounts with relative paths resolve under the project directory on the server.
- **Git:** there is no deploy-from-Git. Files are pasted or edited in the dashboard.
- **Requirement:** the `docker compose` plugin must be installed on the server. The agent reports whether it is.

## 12. Monitoring and alerts

### Monitoring (phase 6)

- **Sampling:** the agent samples every 5 seconds with gopsutil: CPU percent, load, memory, swap, per-mount disk use and per-interface network rates.
- **Live view:** the server keeps the latest samples in memory and fans them out to SSE subscribers. Live graphs do not read the database.
- **Storage:** every sample is written to the raw tables in batches, every 5 seconds or at 1000 samples. Each minute a rollup computes 1-minute and 1-hour averages and maximums again for the last minutes and hours.
- **Buffering:** an agent keeps the last 10 minutes of samples while it is disconnected and sends them when it is back. Kaze skips samples more than 15 minutes old or from the future.
- **Resolution:** a range up to 2 hours is read from the raw table, up to 3 days from the 1-minute table, anything longer from the 1-hour table. A range older than a table's retention moves to the next one.
- **Retention:** raw data is dropped after 24 hours, 1-minute data after 14 days and 1-hour data after 1 year. All three are config values.
- **Container stats:** streamed live from Docker's stats endpoint on request, not stored.

### Alerts (phase 8)

- **Rules:** server offline, and CPU, memory and disk above a threshold for a set time. For disk the fullest disk counts. An offline rule waits at least a minute, so a restart does not wake anyone.
- **Scope:** a rule applies to a server, a group or all servers.
- **Checks:** every 15 seconds, in the Kaze process. A condition counts from the first check that sees it; the rule fires once it has lasted the rule's time, and recovers at the first check that no longer sees it. Metric rules are judged only while the server is online and has a sample, so an offline server does not also fire its CPU rule. A server whose agent never connected is skipped. Alerts that are open are loaded at start, so a restart of Kaze does not notify twice.
- **Delivery:** five kinds of channel: a generic webhook (Kaze's own JSON with `event`, `rule`, `server`, `message`, `text`, `started_at`, `resolved_at` and `url`), Slack (or anything that takes `{"text"}`, such as Mattermost), Discord, Telegram (bot token and chat) and email (`KAZE_SMTP_*`). Four senders work through a queue and try three times, after 5 and 30 seconds. Redirects are not followed; errors never repeat an address, since for Slack, Discord and Telegram the address is the secret. What failed is kept on the alert and shown in the dashboard.
- **Behaviour:** one notification when a rule starts firing and one when it recovers. Changing, turning off or deleting a rule closes its open alerts without a notification.
- **History:** alerts are kept for a year.

## 13. Swarm

Swarm is the last phase and is not needed early. The design is recorded here and will be detailed when the phase starts.

- **Cluster detection:** when an agent connects, the server reads `docker info`. If the node is in a swarm, the server finds or creates the cluster for that Swarm cluster ID and links the server to it. Existing swarms are adopted this way, with no import step.
- **Group rule:** a cluster belongs to one server group, taken from its first server. Servers in a cluster must be in that group.
- **Routing:** Swarm API calls only work on managers. Cluster requests go to any online manager's agent, and fail over to the next manager on a connection error.
- **Agents on every node:** managers and workers both run an agent. Nodes without one are shown as "not enrolled".
- **Exec into a task:** the server maps the task's node to a server and opens the exec on that server's agent.
- **Stacks:** deployed by the agent running `docker stack deploy`, stored and versioned exactly like Compose projects. Stacks deployed outside Kaze are read-only until imported.
- **Join tokens and the unlock key:** fetched from a manager on demand, audited and never stored.
- **Previews:** only for services that publish a port.

Endpoints, all under `/clusters/{id}`:

| Resource | Endpoints |
|---|---|
| Cluster | `GET /clusters`, `GET /clusters/{id}`, `PATCH /clusters/{id}` (rename) |
| Nodes | `GET /nodes`; `GET, PATCH, DELETE /nodes/{nid}` |
| Services | `GET, POST /services`; `GET, PATCH, DELETE /services/{sid}`; `POST /services/{sid}/{scale,rollback}`; `GET /services/{sid}/logs` (SSE); `GET /services/{sid}/tasks` |
| Tasks | `GET /tasks`; `GET /tasks/{tid}`; `GET /tasks/{tid}/exec` (WebSocket) |
| Secrets and configs | `GET, POST /secrets`; `DELETE /secrets/{sid}`; `GET, POST /configs`; `GET, DELETE /configs/{cid}` |
| Stacks | `GET /stacks`; `GET, PUT, DELETE /stacks/{name}`; `POST /stacks/{name}/{rollback,import}` |
| Join tokens | `GET /join-tokens`; `POST /join-tokens/rotate` |
| Membership | `POST /servers/{id}/docker/swarm/{init,join,leave}` |

## 14. Security requirements

Docker socket access is root-equivalent, so Kaze holds root on every enrolled server. A compromised control plane, or a compromised superadmin account, means every managed server is compromised. These apply from phase 1:

- **Dashboard transport:** the dashboard and the agent connection are HTTPS only. Plain HTTP is accepted only for preview hostnames.
- **Two-factor:** TOTP is required for every user. There is no way to log in with a password alone.
- **Setup and reset:** new users and resets go through a one-time setup link that expires in 24 hours. A lost superadmin account is recovered with `kaze user reset` on the Kaze server.
- **Passwords:** argon2id, a minimum length, and login rate limiting by IP and by account.
- **Sessions:** the cookie is `__Host-kaze_session`: `HttpOnly`, `Secure`, `SameSite=Strict` and host-only (on `http://localhost` in development it is `kaze_session` without `Secure`). Only a hash of the token is stored. Sessions end after 12 hours idle or 7 days in total, and at once when the user is disabled, deleted or changes their password. Cross-site requests are refused by Go's `http.CrossOriginProtection` (`Sec-Fetch-Site` and `Origin`).
- **Rate limits:** 600 requests a minute per address for the API, 20 a minute per address (`KAZE_AUTH_RATE_LIMIT`) for the endpoints that take a password, a code, a setup or enrollment token or the secret of a deploy hook, counted together, and 5 failed logins per account in 15 minutes.
- **Browser headers:** every response sets a deny-all Content-Security-Policy, `X-Frame-Options: DENY`, `nosniff`, `Referrer-Policy: no-referrer`, `Cache-Control: no-store`, and HSTS when served over HTTPS. The dashboard's own page gets a wider policy: scripts, fonts and connections from Kaze itself only, no inline script and no `eval`. Styles may be inline, because the terminal and the toast library add style elements while running.
- **Dashboard:** it is served from the same origin as the API, so the session cookie stays `SameSite=Strict` and no CORS is needed. After sign-in it only returns to a path inside the dashboard, never to another site.
- **Logs:** the request log and the audit log record the route as written in the spec, never the real path, so setup tokens are not logged. Emails, passwords, tokens and the database address are never written to the request log. The audit log names the account an action was for, by email; a failed login names one only when the account exists, so what was typed for an unknown account is not kept.
- **WebSockets and SSE:** every upgrade checks the `Origin` header and the user's permission for that server.
- **Proxy headers:** Kaze trusts `X-Forwarded-For` only from Caddy, so audit entries and rate limits see the real client address.
- **Agent credentials:** random 32 bytes, stored only as a hash, revocable and rotatable per server. Enrollment tokens are stored the same way. Neither is ever logged or written to the audit log. A wrong credential or token is answered 401 and not audited (anyone on the internet can send one); a server that did enroll is.
- **Agents:** talk only to the `https://` address they were enrolled with, follow no redirects, and keep their credential in a file only root can read.
- **Stored secrets:** registry passwords, TOTP secrets and Compose files are encrypted with AES-256-GCM using a key from the environment (`KAZE_SECRET_KEY`), not kept in the database.
- **Audit:** every change, every request refused for lack of permission, every failed login, every preview opened or closed and every terminal or exec session is written to `audit_log`. Requests from nobody at all (a 401 before login) are only in the request log: writing them to the audit log would let anyone on the internet fill it.
- **Agent limits:** `command` streams use a fixed allowlist with typed arguments; `tcp` streams reach container ports only.
- **Bootstrap:** the first superadmin is created with a CLI command on the Kaze server, so there is no unauthenticated setup page.

## 15. Testing

| Layer | Approach |
|---|---|
| Permissions | Table-driven tests of `can()` across roles, direct permissions, group scope and all-groups scope; a test that every route declares a permission |
| Auth | Login, TOTP, setup links, session expiry and rate limiting |
| Tunnel framing | Unit tests for the stream header and frame codecs |
| Store | sqlc queries against a real Postgres 19 started by testcontainers |
| Tunnel | Unit tests over an in-memory connection: opening, refusing, many streams at once, a closed session, cancellation. The agent is tested against a fake Kaze and a fake Docker daemon: reconnect, a refused credential, an outdated protocol |
| Docker | Integration tests against a real Docker daemon, including edit-and-recreate with rollback, exec, and a pull from a private registry that wants a login |
| Previews | A test web server in a container, reached through the proxy and tunnel, including WebSockets |
| Compose | Deploy, redeploy, rollback and import against Docker-in-Docker |
| API | `httptest` with the real router, database and Docker daemon, including the event streams and the exec WebSocket; responses checked against the OpenAPI spec. The test server is reached the real way: an agent runs inside the test and connects over a WebSocket, so every Docker call of every test goes through the tunnel |
| End to end | A Compose file that starts Postgres, Caddy, the server and two Docker-in-Docker hosts with agents |

Tests that need PostgreSQL carry the build tag `integration` and get their own database from `internal/testdb`, so they run in parallel. `make test` runs the unit tests only; `make test-integration` runs everything.

Tests that need Docker never use the developer's own daemon: a prune test would delete their containers and images. `internal/testdocker` starts a separate daemon inside a container (Docker-in-Docker) and the tests talk only to that one.

CI (GitHub Actions, `.github/workflows/`): `go mod tidy` and generated code are up to date, `go vet`, `golangci-lint`, `go test -race -tags=integration`, `govulncheck`, `gosec`, and lint and build of `web/`.

## 16. Deployment

### Control plane

- Shipped as a container image and as a single static binary. A version tag (`v0.3.0`) builds the Linux binaries with goreleaser into a draft release. The image is built from `deploy/Dockerfile`; publishing it to a registry is not set up yet.
- Reference setup in `deploy/`: a Compose file with Postgres 19, Kaze and Caddy, plus a Caddyfile. `deploy/README.md` is the step-by-step guide.
- Needs one domain name for the dashboard, pointed at the Kaze server.
- Migrations run on start; `kaze migrate` runs them separately.
- First user: `kaze user create --superadmin` prints a setup link.
- Kaze's own host is enrolled with an agent like any other server: `kaze token create --kaze-host` makes its token, and the agent binary is copied out of the Kaze image, since both are the same binary.

| Setting | Purpose | Default |
|---|---|---|
| `KAZE_DATABASE_URL` | Postgres connection | required |
| `KAZE_LISTEN_ADDR` | Address Kaze listens on behind Caddy. The default is this machine only; in a container set `:8080` and publish the port to Caddy only | `127.0.0.1:8080` |
| `KAZE_PUBLIC_URL` | The dashboard's HTTPS address | required |
| `KAZE_SECRET_KEY` | Key for encrypting stored secrets | required |
| `KAZE_PREVIEW_DOMAIN` | Domain for preview hostnames | none: previews are off |
| `KAZE_SESSION_IDLE`, `KAZE_SESSION_MAX` | Session limits | 12 hours, 7 days |
| `KAZE_SETUP_LINK_TTL` | How long a setup link works | 24 hours |
| `KAZE_TRUSTED_PROXIES` | Addresses or CIDR ranges of Caddy; `X-Forwarded-For` is believed only from these | none |
| `KAZE_AUTH_RATE_LIMIT` | How many requests a minute one address may make to the endpoints that take a password, a code, a token or the secret of a deploy hook, counted together (5 to 600). Raise it when a CI that calls deploy hooks shares its address with the people who log in | 20 |
| `KAZE_AUTO_MIGRATE` | Apply migrations when the server starts | `true` |
| `KAZE_DB_MAX_CONNS` | Size of the Postgres connection pool | 10 |
| `KAZE_LOG_FORMAT`, `KAZE_LOG_LEVEL` | `json` or `text`; `debug`, `info`, `warn`, `error`. Logs go to stderr | `json`, `info` |
| `KAZE_DEV_DOCKER_HOST` | Development only: a Docker daemon (`unix://...` or `tcp://...`) that Kaze controls directly, shown as a server named `local`. Refused unless `KAZE_PUBLIC_URL` is plain `http://localhost` | off |
| `KAZE_TERMINAL_IDLE` | Terminal idle timeout: a terminal ends once nothing was typed or printed in it for this long, whether a browser is connected to it or not. The owner of a terminal the agent keeps may choose another number of minutes (1 to 1440, `idle_minutes`) when opening it; the dashboard's field starts with this one. Every terminal also ends 24 hours after it was opened, busy or not | 30 minutes |
| `KAZE_AUDIT_RETENTION` | Audit log retention | 1 year |
| `KAZE_METRICS_RAW`, `KAZE_METRICS_1M`, `KAZE_METRICS_1H` | Metrics retention | 24 hours, 14 days, 1 year |
| `KAZE_SMTP_HOST`, `KAZE_SMTP_PORT`, `KAZE_SMTP_SECURITY`, `KAZE_SMTP_USERNAME`, `KAZE_SMTP_PASSWORD`, `KAZE_SMTP_FROM` | The mail server for email alerts. Security is `starttls`, `tls` or `none` (only without a password). Username and password go together | none: no email; port 587, `starttls` |
| `KAZE_AGENT_DIR` | A folder of agent binaries named `kaze-<os>-<arch>`, which agents are upgraded to. Kaze's own binary always counts for its own platform. The image sets it to `/usr/local/lib/kaze/agents`, which holds the linux amd64 and arm64 builds | none |
| `KAZE_BACKUP_IMAGE` | The image of the container a volume is mounted in while an agent backs it up or restores it. Servers pull it when they do not have it; set it to a copy in a private registry when servers cannot reach Docker Hub | `busybox:1.37` |

### Backups

Kaze has no built-in backup. The documentation will cover a scheduled `pg_dump` and safe storage of `KAZE_SECRET_KEY`. Losing the key means stored registry passwords, Compose files and TOTP enrolments cannot be decrypted.

### Agents

- A native binary with a systemd unit, for Linux amd64 and arm64.
- Install is three commands: download the binary, `kaze agent enroll`, `kaze agent install`. `kaze token create` prints the last two ready to copy; the dashboard will do the same when an enrollment token is created.
- The server and agent must speak a compatible protocol version; the server reports agents that need upgrading.
- A server whose agent is not Kaze's version says so on its page, with a button that upgrades it (section 7). An agent from before phase 8 is upgraded by hand once.

### Local development

- `cp .env.example .env`, put the output of `kaze genkey` in `KAZE_SECRET_KEY`, then `make dev-db` (PostgreSQL 19 on port 54320) and `make run`.
- `make help` lists the targets: `build`, `generate`, `lint`, `fmt`, `test`, `test-integration`, `audit`.
- To manage this machine's Docker without an agent, set `KAZE_DEV_DOCKER_HOST=unix:///var/run/docker.sock` in `.env`. Kaze then creates a group `Local` with a server `local` and logs a warning on every start. Everyone who can log in controls that Docker daemon, so the setting only works on `http://localhost`.
- `make build` builds the dashboard and a binary that serves it. `make build-api` builds the binary without it and needs no Node; such a binary says "this build has no dashboard" at `/`.
- While working on the dashboard: `npm run dev` in `web/` serves it on port 5173 with live reload and passes `/api` on to `kaze server` on port 8080. Set `KAZE_PUBLIC_URL=http://localhost:5173` so setup links point at it.
- `make web-check` lints and tests the dashboard, checks its formatting, and checks that its generated API types are up to date.

## 17. Phases

Each phase ends with something usable. Phases 1 to 3 are backend only. The React UI starts after phase 3 and grows alongside every later phase.

### Phase 1: foundations

**Status: built** (December 2026). Unit and integration tests pass with the race detector, lint and both security scanners are clean, and the flow below was run by hand against PostgreSQL 19.

- Project layout, config, logging, graceful shutdown.
- Postgres pool, goose migrations, sqlc and `oapi-codegen` pipelines.
- Users, sessions, password login, TOTP, setup links, `kaze user create` and `kaze user reset`.
- Permission catalog, roles, role assignments, direct permissions, starter roles, the `can` function and its middleware.
- Server groups.
- Audit log writer.
- CI pipeline.

Done when: a superadmin can log in with two-factor, create users, groups and roles, assign access, and every request is permission-checked and audited.

### Phase 2: Docker

**Status: built** (December 2026). Every endpoint in the per-server Docker table is tested through the real router against a real Docker daemon (Docker 29 in a container), with the race detector on. Lint and both security scanners are clean.

Not in this phase, on purpose: enrolling servers (phase 3; until then the only reachable server is the development one), the warning for Kaze's own containers and the "what will change" view (they come with the dashboard), and an idle timeout for exec sessions (phase 4, with the host terminal).

- `Connector` interface with the direct-socket implementation for development.
- Containers, images, volumes, networks and system endpoints.
- SSE streams for logs, stats, events and pull progress.
- Container exec over WebSocket.
- Edit and recreate.
- Public ports: the permission, the warning and the ports list.
- Private registries.

Done when: every endpoint in the per-server Docker table works against a local Docker daemon.

### Phase 3: agent and tunnel

**Status: built** (December 2026). Every phase 2 test now reaches Docker through a real agent tunnel: the tests start an agent that connects to the API over a WebSocket. Lint and both security scanners are clean.

Not in this phase, on purpose: the agent binary download and self-upgrade (phase 8), publishing the container image, and replacing a credential without a visit to the server (see section 7). The reference deployment was checked piece by piece (the image builds and runs, the Compose file and the Caddyfile are valid) but has not been run as a whole on a real domain.

- Enrollment tokens and the enroll endpoint.
- WebSocket and yamux tunnel with the `docker` stream.
- Hub of live sessions; `Connector` implementation over the tunnel.
- Agent reconnect, online status, credential rotation.
- `kaze agent enroll` and `kaze agent install`; goreleaser builds.
- Reference deployment: Compose file, Caddyfile, Kaze's own host enrolled.

Done when: all of phase 2 works against a remote server through its agent.

**The React UI starts here.** First screens: login with two-factor, servers, containers, logs and exec.

**Status of the first screens: built** (December 2026). Sign-in with two-factor, the account setup page behind a setup link, the servers list with "add server", a server's containers with start, stop and restart, and a container's live log, terminal and details. Each was clicked through in a browser against a real Kaze with an agent and test containers, in the light and the dark theme and at phone width. Not there yet: images, volumes, networks, registries, creating and editing containers.

**Status of users and access: built** (December 2026). Superadmins get three more areas: groups (add, rename, delete), roles (the three built-in ones and their own, with every permission of the catalog to tick) and users (add with a setup link, rename, make superadmin, disable, delete, a new setup link to reset password and two-factor). A user's page says what they may do: roles and single permissions, each for all groups or for one. The areas are in a sidebar that folds to icons and is a panel on a phone. People who are not superadmins do not see the three new areas, and a person with no access yet is told so on the servers page instead of getting an error. Clicked through in a browser against a real Kaze, in both themes and at phone width.

**Status of the audit log screen: built** (December 2026). Everyone who holds `audit.view` gets an "Audit log" area: entries newest first, 100 at a time with "load older", narrowed by day range or by picking a user or an action in a row. The filter is in the address, so a view can be sent to a colleague. "More" on a row shows everything the entry holds. The API filters an action by its exact name only, so there is no free-text search.

### Phase 4: host terminal

**Status: built** (December 2026). A user with `terminal.open` gets a real login shell on a remote server through its agent, in the dashboard (a "Terminal" button on the server's page); a user without it is refused. Tested through the real router with a real agent and a real shell: output, resize, exit code, the idle limit, every refusal, and that the shell does not outlive its terminal. Tried by hand in a browser against an agent on a Mac. Lint and both security scanners are clean.

Container shells got the same idle limit and are recorded in `terminal_sessions` as well, which settles the open question about recording when an exec session ends.

Not in this phase, on purpose: a screen that lists terminal sessions (the rows are written; the audit log shows every opening), and a host terminal for the development server, which has no agent.

- `terminal` stream with PTY spawn, resize and exit.
- Browser WebSocket bridge, 30 minute idle timeout.
- `terminal.open` permission, `shell_user` and `no_terminal` settings, `terminal_sessions` records.

Done when: a user with `terminal.open` gets a shell on a remote server, and a user without it is refused.

### Phase 5: preview URLs

**Status: built** (December 2026). A web app in a container on a remote server opens from a random link in a browser with no login: tried by hand with nginx in a container, an agent next to it, and a browser. The tests go through the real router, a real agent and its tunnel to a web app, and cover plain requests, WebSockets, streamed answers, every page Kaze shows when there is nothing to show, who may open, see and close previews, and that a preview hostname never reaches the API.

Two things differ from the first plan. There is no automatic `sslip.io` default: previews are off until `KAZE_PREVIEW_DOMAIN` is set (see section 10), which settles that open question. And the reference deployment has the two Caddy blocks as comments to uncomment, not turned on.

Not checked: the own-domain HTTPS mode with a real Caddy and a real wildcard record. The endpoint Caddy asks is tested; Caddy asking it is not.

Known limits: the agent reaches a container at its Docker address, which works for an agent installed on the server but not for one that runs in a container on another Docker network. Preview traffic is not rate limited. A visitor's address is not passed to the app (`X-Forwarded-For` holds the last hop).

- `tcp` stream on the agent.
- Preview names, the `previews` table and the three endpoints.
- Host-based routing and the reverse proxy, including WebSockets.
- `sslip.io` default and the own-domain HTTPS mode.
- The open-previews list.

Done when: a web app in a container on a remote server opens from a random URL in a browser with no login.

### Phase 6: monitoring

**Status: built** (December 2026). Tried by hand with Kaze, an agent on a Mac and a browser: the servers list shows CPU, memory and the fullest disk; a server's metrics page shows them live and over an hour, in light and dark and at phone width. The tests take samples from a real agent through its tunnel to the overview, the live stream and the history, and cover rollups, partitions, retention, bad ranges and who may see what.

What differs from the first plan. The `metrics` stream has no header: what the host is was already known from Docker. The history has no `step` parameter; Kaze picks the resolution and says which in the answer. Raw data is kept 24 to 48 hours, because a whole day's partition is dropped at once. The dashboard draws charts with Recharts, through the shadcn `chart` component, loaded only with the metrics page.

Known limits: an agent that runs in a container measures that container, not the host, unless it is given the host's `/proc`. macOS lists every APFS volume as a disk; managed servers run Linux. Kaze's own development Docker (`KAZE_DEV_DOCKER_HOST`) has no metrics, as it has no agent.

**Fixed after a review** (December 2026):

- A name with a NUL byte passed the protocol's check but not PostgreSQL's, and the refused row failed every batch it was in, for every server, until it fell out of the queue. Names with control characters are refused now, and a batch the database refuses is halved until the one sample at fault is found and dropped.
- An agent could send samples at any pace and open any number of metrics streams. Kaze keeps at most one sample a second per server and serves one metrics stream per agent.
- The agent did not notice when Kaze ended the metrics stream and kept sending into nothing; and while it waited to open the stream again it also held back reconnecting, by up to 30 seconds. Both are fixed.
- A server whose clock is so far off that its samples are skipped now says so: `clock_ahead_seconds` on the server, and a notice on its metrics page.
- With raw samples kept for less than a day, yesterday's partitions were made and dropped again every hour.
- The metrics page: see the commit "fix(web): say what the metrics page knows instead of going quiet".

The backend fixes of this list are in the commit "feat(agent): run docker compose commands for kaze": it was made while they were still uncommitted in the same folder and took them along.

- Agent sampler and the `metrics` stream, with buffering while disconnected.
- Partitioned tables, batch ingest, rollups and retention jobs.
- History, live and overview endpoints.
- Charts on the dashboard.

Done when: live and historical CPU, memory, disk and network data is available for every online server.

### Phase 7: Compose projects

**Fixed after a review** (December 2026):

- A command was meant to run to its end whatever happens to Kaze, but it ran on the context of the connection: a lost connection or a restart of Kaze interrupted `docker compose up` halfway. It now runs on the agent's own lifetime. The agent does not wait for it before it connects again, and the project stays locked until the command has ended. Only stopping the agent interrupts a command.
- A new version became the current one as soon as it was saved. When the server was offline or the agent refused, the "current" version was one the server never got, and pull and restart used its files. A version now becomes current when its files have reached the server. A first deploy that never got there leaves no project behind.
- A request with a Compose file was capped at 1 MiB in all, though each of the two files may be 1 MiB. Compose requests may now be 5 MiB.
- Output is cut by size on its way to the browser; a character cut in two is now put together again, and so is a line.
- The dashboard: what is typed survives the server dropping out and a failed refresh; leaving with text that was not deployed asks first; "New project" refuses a name that is taken instead of overwriting that project; deploying text that started from an older version than the current one says so; a connection that broke off is not called a failed deploy; the log keeps 5000 lines and does not pull a reader back to its end.
- `TestServer_RateLimitCredentials` counted twenty wrong passwords within one real minute, which a busy machine does not manage. It uses wrong enrollment tokens now, which are refused at once and count against the same limit.

Not done: the output of a command is still not kept. Whoever was not watching sees only the exit code.

- `command` stream with the Compose allowlist.
- Project and version storage, encrypted.
- Deploy, rollback, down, pull and restart.
- Detection and import of hand-started projects.

Done when: a Compose project can be created, changed, rolled back and removed from the dashboard on a remote server.

**Status: built** (December 2026). Clicked through in a browser against a real Kaze, with an agent whose Docker was a throwaway daemon in a container: a file with a `build` section refused with the reason, a project deployed, changed and deployed again, the files of an old version read, a rollback, down, deploy again and delete, in light and dark and at phone width. The tests run real `docker compose` against a Docker daemon in a container, at the level of the agent, the service and the API.

What differs from the first plan:

- The agent runs `compose_restart` too. It does not run `compose_ps`: Kaze reads a project's containers from Docker by label.
- Deploys run `docker compose up --detach --remove-orphans`, so a service dropped from the file is removed. The group's registry logins go with each command, in a `DOCKER_CONFIG` folder that is deleted afterwards. A command keeps running when Kaze goes away, at most an hour, and one command runs per project at a time.
- The agent does not report up front whether the Compose plugin is installed. A command on a server without it is refused with words that say so.
- Taking a project down needs `compose.deploy`, as deploying a different file can already remove every container; removing its volumes needs `compose.remove`. Deleting removes only the `compose.yaml` and `.env` Kaze wrote, and the folder if nothing else is in it. "Only forget it" deletes the project in Kaze and leaves the server as it is; for a server that cannot be reached it is the only choice.
- Rollback saves a copy of the old version as a new one, so the history says what ran when. The current version is never pruned.
- The page for a new project is at `/servers/{id}/new-compose-project`, so a project named `new` has a page of its own.
- What the agent needs: the `docker` command line with its Compose plugin. The test suite needs it too, on the machine that runs it.

### Phase 8: alerts, email and agent upgrades

- Alert rules, evaluation and webhook delivery.
- SMTP settings and email delivery.
- Agent upgrade served by the control plane and triggered from the dashboard.

Done when: an offline server or a full disk produces a notification, and an agent can be upgraded without logging in to its server.

**Status: built** (December 2026). Clicked through in a browser against a real Kaze and agent: a webhook channel added and tested, an offline rule and a memory rule added, the memory alert fired and reached the webhook, changing its rule closed it, stopping the agent fired the offline rule after a minute, in light and dark and at phone width. An agent built as `0.0.1-old` was upgraded from the server page in under a second and came back as the new version with the same process ID. The tests cover the checks against a fake clock, delivery to each kind of channel, email against a fake SMTP server, the API's scopes, and a real agent upgrading itself through the API.

What differs from the first plan:

- Delivery has five kinds of channel instead of "webhook first": Slack, Discord and Telegram each get the format they expect, next to Kaze's own webhook JSON and email.
- Channels are shared by all groups, so changing them needs `alert.manage` for every group. A rule belongs to a server, a group or all servers, and needs the permission where it applies.
- The mail server is set with `KAZE_SMTP_*` variables, not in the dashboard.
- The agent restarts by replacing its own process, not through systemd. That works with or without systemd and keeps the process ID. The systemd unit's `Restart=always` stays as the safety net.
- The binaries come from `KAZE_AGENT_DIR` and Kaze's own executable; the image carries both Linux builds. The agent checks the new binary's version by running it before it replaces itself.
- `GET /auth/me` now says Kaze's version (`kaze_version`), so the dashboard knows when an agent is behind.

Not done:

- Notifications waiting in the queue are lost if Kaze stops before they are sent. The alert itself is stored and shows in the dashboard.
- There is no "upgrade all agents" button; each server is upgraded on its own page.

### Phase 9: Swarm

- Cluster detection and manager routing with failover.
- Nodes, services, tasks, secrets, configs and join tokens.
- Swarm init, join and leave.
- Stack deploy, rollback, remove and import.
- Task exec routed to the right node; previews for services with a published port.
- Deploy hooks and runs for stacks, as Compose projects have them ([PLAN-2.md](PLAN-2.md#phase-10-deploy-hooks)).

Done when: every endpoint in the Swarm table works against a multi-node test swarm.

Later phases (deploy hooks, agent install over SSH, uptime checks, scheduled cleanup, volume backups) are planned in [PLAN-2.md](PLAN-2.md).

## 18. To confirm during the build

| Item | When |
|---|---|
| The exact minimum Docker Engine version the `moby/moby/client` SDK supports (planned: 25) | Confirmed in phase 2: client 0.6 speaks API 1.40 and up, which is Docker 19.03. Kaze itself has only been tested against Docker 29, so 25 stays the promise until older versions are tried |
| A human review of `internal/store/migration/00002_servers.sql` (the `servers` and `registries` tables) | Before the first real deployment |
| A human review of `internal/store/migration/00003_agents.sql` (the `enrollment_tokens` and `agent_credentials` tables) | Before the first real deployment |
| Whether replacing a credential should stay a manual step on the server. It is the safe choice after a leak, but it means a visit to every server for a routine rotation. A second, automatic way over the live tunnel could be added for routine use | Before the first real deployment |
| Whether Kaze should cap how much of a Docker answer it reads into memory. A server that was broken into controls what its agent sends back, and a very large answer could use up the memory of the Kaze machine | Before servers that are not fully trusted are added |
| A first run of the reference deployment on a real domain, and a first tagged release, to confirm `deploy/` and `.goreleaser.yaml` end to end | Before the first real deployment |
| A human review of `internal/store/migration/00004_terminal_sessions.sql` (the `terminal_sessions` table) | Before the first real deployment |
| Whether agents from before a new stream type should count as "needs upgrade" in the servers list. Today such an agent shows as online and only the new feature says "upgrade the agent" | Before agents in the field lag behind Kaze |
| The remaining UI tooling: router, data fetching, charts, terminal widget (the build tool and component library are already chosen) | Settled at the start of the UI, except charts: TanStack Router, TanStack Query and xterm.js. Charts were chosen in phase 6: Recharts, through the shadcn `chart` component |
| A designed logo. The dashboard shows a small green wind mark drawn as a stand-in | Whenever one exists |
| A human review of `internal/store/migration/00005_previews.sql` (the `previews` table) | Before the first real deployment |
| A human review of `internal/store/migration/00006_metrics.sql` (the nine metrics tables, their keys and partitioning). The size estimate in section 6 has not been measured | Before the first real deployment |
| A first run of the own-domain preview mode: Caddy's on-demand certificates asking `GET /previews/tls-check` | Before the first real deployment that uses it |
| Whether preview traffic needs a rate limit, and whether the visitor's address should be passed to the app when the request came through a trusted proxy | Before previews are used on the open internet for long |
| Whether sqlc and the other tools fully support Postgres 19, which was released on 2026-11-19 | Confirmed in phase 1: sqlc 1.31.1, pgx 5.13, goose 3.30 and testcontainers all work against `postgres:19` |
| A human review of `internal/store/migration/00001_init.sql` (column types, indexes, the monthly audit partitions). It was written during the build and has only been tested on small data | Before the first real deployment |
| A human review of `internal/store/migration/00007_projects.sql` (the `projects` and `project_versions` tables) | Before the first real deployment |
| Whether editing or removing a container that belongs to a Compose project should be refused on the container's page. Today it is allowed, and the next deploy of the project puts the container back as the file says | Before the first real deployment |
| A human review of `internal/store/migration/00008_alerts.sql` (the `alert_channels`, `alert_rules`, `alert_rule_channels` and `alert_events` tables) | Before the first real deployment |
| Whether webhook channels should be kept from private addresses. Today Kaze posts to any `http(s)` address an alert manager enters, including addresses inside the network Kaze runs in; only people with `alert.manage` for every group can set one | Before alert management is given to people who are not fully trusted |
| Whether the agent binaries handed out should be signed, not only checked against the checksum Kaze sends. Today an agent trusts what its own Kaze sends over TLS | Before agents run on machines whose Kaze may be someone else's |
| Whether a superadmin who has not finished setup should count as "active" when Kaze refuses to remove the last superadmin (today it does; `kaze user reset` is the way out) | Before the first real deployment |

## 19. Out of scope

These were considered and left out. Each can be added later without undoing anything above.

- Preview URLs served by a proxy on each managed server, for production traffic.
- Public ports forwarded through the Kaze server, for servers behind a firewall.
- Restricting public ports by IP address (firewall management).
- Deploying Compose projects from a Git repository.
- Building images, copying files in and out of containers, Docker plugins.
- Single sign-on.
- Stored per-container metrics history.
- Recording terminal session content.
- A highly available control plane (more than one instance).
- Agentless SSH connections.
- Kubernetes.
- Windows and macOS as managed hosts.
