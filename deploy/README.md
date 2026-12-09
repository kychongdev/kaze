# Running Kaze

This folder runs Kaze on one Linux machine with Docker: PostgreSQL 19, Kaze
and Caddy, which gets the HTTPS certificate by itself.

You need:

- a machine with Docker and the Compose plugin, reachable from the internet
  on ports 80 and 443;
- a domain name that points at that machine, such as `kaze.example.com`.

All commands below are run in this folder (`deploy/`).

## 1. Settings

Copy the example, then let these commands write the domain, a database
password and the secret key into it. Put your own domain in the first one:

```bash
cp .env.example .env

sed -i '/^KAZE_DOMAIN=/d; /^POSTGRES_PASSWORD=/d; /^KAZE_SECRET_KEY=/d' .env
echo "KAZE_DOMAIN=kaze.example.com" >> .env
echo "POSTGRES_PASSWORD=$(openssl rand -hex 24)" >> .env
echo "KAZE_SECRET_KEY=$(openssl rand -base64 32)" >> .env
```

- `KAZE_DOMAIN`: your domain. Its DNS record must point at this machine.
- `POSTGRES_PASSWORD`: a long random password for the database.
- `KAZE_SECRET_KEY`: 32 random bytes in base64, which is what
  `openssl rand -base64 32` prints (44 characters).

Generate them once. Running the commands again on a Kaze that has already
started gives it a new database password and a new key, and it no longer
starts. Show the key with `grep '^KAZE_SECRET_KEY=' .env` and keep a copy
somewhere safe, away from this machine: without it the stored TOTP secrets
and registry passwords cannot be read.

## 2. Start

```bash
./update.sh
```

It builds the image from this checkout and starts PostgreSQL, Kaze and
Caddy. The build is named after the commit, which is the version agents are
upgraded to.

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

## Preview URLs

A preview URL opens a web app in a container to anyone who has the link,
without publishing a port and without a login. They are off until you turn
them on, in two places that must agree:

1. `KAZE_PREVIEW_DOMAIN` in `deploy/.env`. The comments in `.env.example`
   show the two forms: `<this machine's address>.sslip.io` for plain http
   with no DNS setup, or `https://preview.example.com` for a domain of your
   own with a wildcard DNS record.
2. The matching block at the end of `Caddyfile`, uncommented, with your
   address or domain in it.

Then `docker compose up -d` again.

Things to know:

- The link is the only protection. Whoever has it sees the app.
- The preview domain must not be the dashboard's host name, nor under it or
  above it. Kaze refuses to start otherwise. This keeps a previewed app away
  from the dashboard's cookies.
- With sslip.io the links are plain http, so do not preview anything that
  takes a password.
- The agent reaches a container at the address Docker gave it. That works
  for an agent installed on the server itself, which is the normal way.
- All preview traffic passes through this machine. It is for showing work,
  not for production traffic.

## Adding more servers

On each server: put the `kaze` binary at `/usr/local/bin/kaze` (from a
release, or copied out of the image: `/usr/local/lib/kaze/agents` in it holds
`kaze-linux-amd64` and `kaze-linux-arm64`), then make a token as in step 4
(without `--kaze-host`) and run the two printed commands. The server needs
Docker and must be able to reach `https://<your domain>`. It needs no open
port.

## Updating Kaze

```bash
./update.sh
```

It pulls the newest code, builds it and restarts Kaze; the database and its
data stay. Kaze applies new database migrations as it starts. Take a backup
first, as in "Backups" below. `./update.sh --no-pull` rebuilds the
code as it is checked out, for example after `git checkout v0.3.0`.

### From the DigitalOcean registry instead

Every push to the `release` branch runs `.github/workflows/image.yml`, which
builds the image for amd64 and pushes it to
`registry.digitalocean.com/<registry>/kaze` as `:latest` and as its version.
It needs, in the GitHub repository's settings, the secret
`DIGITALOCEAN_ACCESS_TOKEN` (an API token with registry write access) and
the variable `DO_REGISTRY` (the registry's name).

To run that image on this machine instead of building here:

```bash
docker login registry.digitalocean.com   # the API token as user name and password
echo 'KAZE_IMAGE=registry.digitalocean.com/<registry>/kaze:latest' >> .env
./update.sh
```

`./update.sh` then updates this checkout (for `compose.yaml` and the
Caddyfile), pulls the newest image and restarts Kaze. Pin a version tag
instead of `:latest` to stay on one build.

## Upgrading agents

After Kaze itself is updated, a server whose agent is of another version
says so on its page, with an "Upgrade agent" button (permission
`server.upgrade_agent`). The agent downloads the build for its platform from
Kaze, checks it against the checksum Kaze sent over the tunnel, replaces
`/usr/local/bin/kaze` and restarts. The server is offline for a few seconds.

Agents from before this feature have to be upgraded by hand once: copy the
new binary over the old one and run `systemctl restart kaze-agent`.

## If a server's credential may have leaked

Take the credential away in Kaze (`POST /servers/{id}/rotate-credential`).
The agent is disconnected at once and Kaze returns a new token. On the
server:

```bash
kaze agent enroll --force --server https://kaze.example.com --token <token>
kaze agent install
```

## Backups

Kaze has no built-in backup. Back up the database regularly, and keep
`KAZE_SECRET_KEY` with it:

```bash
docker compose exec postgres pg_dump -U kaze kaze | gzip > kaze-$(date +%F).sql.gz
```
