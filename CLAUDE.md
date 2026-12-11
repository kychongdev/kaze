# Kaze

Server management tool: one Go binary (`kaze server`, admin commands, and `kaze agent`
which runs on managed servers) with a React dashboard in `web/`. The agreed design is
in `docs/PLAN.md`; the next features are proposed in `docs/PLAN-2.md`, and smaller dashboard changes in `docs/ENHANCEMENTS.md`.

## Go development

Before any Go coding, review, debugging, troubleshooting, or setup task, load the `samber/cc-skills-golang@golang-how-to` skill first — it routes to whichever other Go skills the task needs.

## Layout

- `cmd/kaze/` — the commands, one file each. No logic here.
- `internal/app/` — the only place services are wired together (manual constructors).
- `internal/identity`, `internal/access`, `internal/audit`, `internal/fleet` (servers, agent
  credentials, registry logins), `internal/docker` (Docker operations), `internal/terminal`
  (host terminals and the record of who had a shell), `internal/preview` (preview URLs and
  their reverse proxy), `internal/alerts` (alert rules, channels and the checks),
  `internal/mail` (sending email over SMTP), `internal/upgrade` (agent binaries and upgrades),
  `internal/reboot` (rebooting servers through their agents), `internal/cleanup` (cleanup plans and their runs),
  `internal/uptime` (uptime checks and what they found), `internal/containerwatch` (following the
  containers of connected servers through Docker's events, for alerts), `internal/backup` (backup plans,
  destinations, runs and restores), `internal/bucket` (S3 storage and the backup file format),
  `internal/schedule` (daily and weekly times, for cleanup and backups), `internal/serverjob`
  (keeping a cleanup apart from the backups, restores and Compose actions of the same server)
  — features, flat, one package each.
- `internal/tunnel` (streams over one connection), `internal/hub` (connected agents, server side),
  `internal/agent` (the agent itself). A change to how a stream starts or what a stream type
  carries needs a new `tunnel.ProtocolVersion`: agents in the field speak the old one.
  Kaze keeps speaking versions down to `tunnel.MinProtocolVersion`, so new behaviour
  checks `hub.Protocol` first and keeps the old one for older agents. How a stream
  starts and the upgrade stream never change in a way an older agent cannot follow.
- `internal/api/` — HTTP layer. `api/openapi.yaml` is the source of truth: every
  operation must declare `x-kaze-access` and `x-kaze-audit`.
- `internal/store/` — sqlc queries (`queries/*.sql`) and migrations (`migration/*.sql`).
- `web/` — the dashboard. `src/pages` are the screens, `src/features` the larger parts of a
  screen, `src/components/ui` the shadcn components, `src/api/schema.d.ts` is generated.
  `web/DESIGN.md` says how it should look and feel; read it before UI work.

## Commands

- `make generate` after changing `api/openapi.yaml` or `internal/store/queries/*.sql`.
  Never edit `*.gen.go` or `*.sql.go` by hand.
- `make lint` and `make test-integration` before calling work done. `make test` is the fast
  unit run; `make test-integration` also starts PostgreSQL 19 in Docker.
- After changing `api/openapi.yaml` also run `npm run generate` in `web/`. `make web-check`
  before calling dashboard work done; `make build` builds the dashboard into the binary.
- Integration tests carry `//go:build integration` and use `internal/testdb`.
- Tests that need S3 storage use `internal/tests3` (an S3 mock in a container).
- Tests that need Docker use `internal/testdocker` (a daemon in a container). Never point a test at the
  developer's own Docker daemon: prune tests would delete their containers and images.
- `make dev-db` starts PostgreSQL 19 on port 54320; `make run` runs the server with `.env`.

## Rules

- Schema changes go in a new file under `internal/store/migration/` and need a human review.
- Never log emails, tokens, passwords, agent credentials or the database URL.
- Narrow an integer with `internal/clamp` (such as `clamp.Int32(int64(n))`), not a cast with `#nosec G115`.
  A `#nosec` is for what Kaze does on purpose, with its reason.
