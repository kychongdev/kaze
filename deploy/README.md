# Running Kaze

This folder runs Kaze on one Linux machine with Docker: PostgreSQL 19, Kaze
and Caddy, which gets the HTTPS certificate by itself.

You need:

- a machine with Docker and the Compose plugin, reachable from the internet
  on ports 80 and 443;
- a domain name that points at that machine, such as `kaze.example.com`.

All commands below are run in this folder (`deploy/`).

## 1. Settings

```bash
cp .env.example .env
```

Edit `.env`:

- `KAZE_DOMAIN`: your domain.
- `POSTGRES_PASSWORD`: a long random password. `openssl rand -hex 24` makes one.
- `KAZE_SECRET_KEY`: 32 random bytes in base64. `openssl rand -base64 32` makes one.

Keep a copy of `KAZE_SECRET_KEY` somewhere safe. Without it the stored TOTP
secrets and registry passwords cannot be read.

## 2. Start

```bash
docker compose up -d --build
```

Kaze creates its database tables on the first start. `docker compose logs
-f kaze` shows what it does.

## 3. The first user

```bash
docker compose exec kaze kaze user create --email you@example.com --name "Your Name" --superadmin
```

Open the printed link, choose a password and scan the code with an
authenticator app. The link works once.

## 4. Add this machine as the first server

Every server is managed through an agent, and so is the machine Kaze runs
on. The agent is the same `kaze` binary, so take it out of the image:

```bash
docker compose cp kaze:/usr/local/bin/kaze /usr/local/bin/kaze
```

Make an enrollment token. `--kaze-host` marks this as the machine Kaze
itself runs on:

```bash
docker compose exec kaze kaze token create --group kaze --create-group --server-name kaze-host --kaze-host
```

The command prints two lines to run on the server, as root:

```bash
kaze agent enroll --server https://kaze.example.com --token <token>
kaze agent install
```

`kaze agent install` writes a systemd service and starts it. The server now
shows as online. `journalctl -u kaze-agent -f` shows the agent's log.

## Adding more servers

On each server: put the `kaze` binary at `/usr/local/bin/kaze` (from a
release, or copied from the Kaze machine), then make a token as in step 4
(without `--kaze-host`) and run the two printed commands. The server needs
Docker and must be able to reach `https://<your domain>`. It needs no open
port.

## If a server's credential may have leaked

Take the credential away in Kaze (`POST /servers/{id}/rotate-credential`).
The agent is disconnected at once and Kaze returns a new token. On the
server:

```bash
kaze agent enroll --force --server https://kaze.example.com --token <token>
kaze agent install
```

## Updating Kaze

```bash
git pull
docker compose up -d --build
```

## Backups

Kaze has no built-in backup. Back up the database regularly, and keep
`KAZE_SECRET_KEY` with it:

```bash
docker compose exec postgres pg_dump -U kaze kaze | gzip > kaze-$(date +%F).sql.gz
```
