# Kaze: dashboard enhancements

Status: agreed, 2026-12-10. Items 1 and 2 are built (2026-12-10); items 3 to 7 were added the same day and item 8 on 2026-12-11; they are not built. The earlier list of
enhancements was all built and is in git history (before this file was
rewritten). These are smaller changes than the phases in [PLAN-2.md](PLAN-2.md);
each item can be built and shipped on its own. Each says what is there today,
what to change, and a recommendation. The rules of [PLAN.md](PLAN.md) hold:
every new operation declares its access and audit, schema changes go in a new
migration and need a human review, a change to what a tunnel stream carries
needs a new `tunnel.ProtocolVersion`, and UI work follows `web/DESIGN.md`.

## Order

Of what is not built, item 7 comes first: without it a private image cannot
be pulled from the dashboard at all. Then 3 to 6 in their order.

1. Item 1 (timestamps on by default): one line, visible at once.
2. Item 2 (the shadcn time picker for the log range).
3. Item 3 (the container list grouped by Compose project): dashboard only.
4. Item 4 (a Volumes page per server): before item 5, and before phase 14 of
   PLAN-2.md shows backups, which belong on this page.
5. Item 5 (a Networks page per server).
6. Item 6 (a server's activity): on its own, any time.
7. Item 7 (a Registries page): first of all. Its AWS part can follow the rest
   of it.
8. Item 8 (storage providers in the destination form): dashboard only, any
   time.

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

## 3. The container list grouped by Compose project

Today: the container table on a server's page (`web/src/pages/server.tsx`)
is one flat list in the order the API gives. It does not show which Compose
project a container belongs to, so the containers of three projects and the
ones started by hand are mixed. The list already knows the project: every
container in the API's answer has `project` (empty when it has none), so no
API change is needed.

Change: keep the one table and group its rows.

- Containers without a project come first, with no heading. They are the ones
  acted on from this list.
- Then each project, by name, under a heading row: the project's name as a
  link to its page (for those with `compose.view`; plain text otherwise) and a
  count in words, "4 running" or "3 running, 1 stopped". The count is text,
  not only a colour.
- A heading row folds and unfolds its project. It is a real button with
  `aria-expanded`, reached and used by keyboard. Which projects are folded is
  kept in the URL, so a reload and a shared link open the same way. Everything is unfolded at first.
- The filter and "Hide stopped" work as today, on the containers. A project
  with no container left is not shown, heading included. A filter that
  matches a project's name shows all of that project. While a filter is
  typed, folded projects that have a match are shown unfolded.
- The count on a heading is of the whole project, not of what the filter left.
- A server with no Compose project looks exactly as it does today: no
  headings.
- On a phone the heading row keeps the name and the count, like other rows
  keep the name and the state (`web/DESIGN.md`).

Not in this item: actions on a heading row (restart or stop a whole project).
Those are on the project's page, where the run and its output are shown.

Recommendation: do it as described. One table keeps "is anything down on
this server?" to one look; two lists would make it two. A "Project" column
alone would leave a project's rows scattered, and is the first column to go
on a narrow screen.

Done when: a server with two projects and two plain containers shows the
plain ones first and each project under its heading, a folded project stays
folded after a reload, and `make web-check` passes.

## 4. A Volumes page per server

Today: the API lists, shows, creates, removes and prunes volumes
(`/servers/{id}/docker/volumes`, permissions `volume.view`, `volume.create`,
`volume.remove`, `system.prune`), and the dashboard uses none of it. There is
no Volumes page. A container's Details tab names its mounts as plain text
(`web/src/pages/container.tsx`), so "which volumes are on this server, and is
this one used by anything?" cannot be answered from the dashboard.

Change: a page per server, like Images.

- **Where.** `/servers/$serverId/volumes`, opened by a "Volumes" button on
  the server's page next to Compose and Images, shown to those with
  `volume.view` for the server's group. Volumes belong to one server's
  Docker; there is no list across servers.
- **The table.** Name, the containers that use it (names, each a link to the
  container), driver, created, size. A volume no container uses says
  "Unused" in words. A filter by name and "Only unused", kept in the URL.
- **The API needs two more facts.** `Volume` has neither today:
  - `containers`: the names of the containers that mount it, running or
    stopped, as `Image` already has `containers`. Always sent.
  - `size`: bytes, only when asked with `?size=true`. Docker measures sizes
    with a slow call (`/system/df`) that walks every volume's files, so the
    page loads without sizes and fetches them after, showing "Measuring…" in
    the column meanwhile. A driver that gives no size shows "Not known".
  After changing `api/openapi.yaml`: `make generate`, and `npm run generate`
  in `web/`.
- **Remove**, for those with `volume.remove`: a confirmation that names the
  volume and says its data is gone for good. A volume that containers use
  cannot be removed; the dialog names them instead of offering "force".
- **Create**, for those with `volume.create`: a name, and the driver for
  those who need one.
- **Remove unused volumes**, for those with `system.prune`: it lists what
  would go, by name and size, before anything is removed, as the cleanup
  preview does.
- **From the container.** On the Details tab a mount that is a named volume
  links to this page with that volume shown. A host folder stays plain text.
- **Kaze's own volumes** (the reference deployment's database volume, where
  Kaze manages its own host) are marked and cannot be removed here, as Kaze's
  own containers are protected (PLAN.md, section 9).

Not in this item: looking at the files inside a volume. PLAN.md leaves
copying files in and out of containers out of scope, and this is the same
door. Backups and "Restore" come to this page with phase 14.

Recommendation: do it as described, before item 5. Volumes hold the data.

Done when: a server's Volumes page lists its volumes with the containers
that use each, an unused one can be removed after a confirmation and one in
use cannot, and `make lint`, `make test-integration` and `make web-check`
pass.

## 5. A Networks page per server

Today: the API lists, shows, creates, removes and prunes networks and
connects and disconnects containers (`/servers/{id}/docker/networks`,
permissions `network.view`, `network.create`, `network.remove`,
`system.prune`), and the dashboard uses none of it. A container's Details tab
names its networks and addresses as plain text.

Change: a page per server, like item 4.

- **Where.** `/servers/$serverId/networks`, opened by a "Networks" button on
  the server's page, shown to those with `network.view`.
- **The table.** Name, driver, address range (`subnets`), "Internal" in words
  when it has no way out, and the number of containers on it. The list's
  answer gets `containers` (their names) for that; today only the single
  network's answer has them.
- **A network's row opens** to the containers on it, each with its address on
  this network and a link to the container. This is the question the page is
  for: "can these two reach each other?" Two containers can, by name, when
  they share a network that is not Docker's default `bridge`; the page says
  so in one line.
- **Docker's own networks** (`bridge`, `host`, `none`) are shown, marked as
  Docker's, and cannot be removed.
- **Remove**, for those with `network.remove`: only a network with no
  containers; otherwise the dialog names them.
- **Create**, for those with `network.create`: a name, "Internal", and
  optionally an address range.
- **Connect and disconnect**, for those with `network.create`, from the
  opened row: choose a container of this server to attach, or detach one. A
  container of a Compose project is not offered: its networks are set in the
  project's files, and the next deploy would undo the change. The row says so.
- **Remove unused networks**, for those with `system.prune`, with the list of
  what would go first.
- **From the container.** On the Details tab each network links to this page
  with that network opened.

Recommendation: do it as described, after item 4.

Done when: a server's Networks page lists its networks, opening one shows its
containers and their addresses, a container can be attached to and detached
from a network there, and `make lint`, `make test-integration` and
`make web-check` pass.

## 6. A server's activity

Today: every action is written to the audit log with its server
(`audit_log.server_id`), and the Audit page lists them. But the list can be
filtered only by user, action and time: `GET /audit` has no server filter.
The server's page has no link to it, and an entry's details show the server
as a raw ID. "What did we do on this server?" means reading the whole log.

Change: an "Activity" view of one server, which is the Audit page with two
new filters. No second list is built.

- **A server filter.** `GET /audit` takes `server_id`. The access rule does
  not change: a person sees entries of the groups where they hold
  `audit.view`.
- **A "changes only" filter.** `GET /audit` takes `changes=true`, which
  leaves out the entries that changed nothing on the server:
  - opening, reconnecting to and ending a host terminal (`terminal.*`);
  - opening a shell in a container (`container.exec`);
  - previewing a cleanup plan (`cleanup_plan.preview`);
  - reading a server's SSH host key (`server.ssh_host_key`);
  - logging in and out (`auth.login`, `auth.login_totp`, `auth.logout`).

  Plain viewing (lists, logs, metrics) is not in the audit log at all, so
  there is nothing to leave out for it. Everything else stays: containers
  started, stopped, edited and removed, images pulled and removed, Compose
  deploys and hook runs, cleanup and backup runs, restores, reboots, agent
  installs and upgrades, previews opened and closed.
- **Where the list of "not a change" lives.** In one place in
  `internal/audit`, by action name. A test reads every `x-kaze-audit` action
  of `api/openapi.yaml` and fails when one is in neither list, so a new
  operation must be classed when it is added.
- **The Audit page** gets a "Server" filter, by name, and a "Changes only"
  checkbox. Both live in the URL. An entry's details show the server's name
  as a link, not its ID. A server that was removed shows the name the entry
  kept, or "Removed server".
- **The server's page** gets an "Activity" button next to Compose and Images,
  for those with `audit.view` in the server's group. It opens the Audit page
  with that server chosen and "Changes only" ticked. Unticking shows the
  terminals and shells too: they are left out of the view, never out of the
  log.
- **A container's page** gets the same link, with the container as well
  (`GET /audit` takes `target`, the name an entry was made on).

A shell can change anything on a server, and the log cannot know what was
typed in it (PLAN.md: the terminal audit records who, where and when, not
what). So the Activity view says, in one line above the list, when terminals
or shells were opened in the time shown: "3 terminal sessions are not listed.
Show them." That keeps the view short without hiding that someone had a
shell.

After changing `api/openapi.yaml`: `make generate`, and `npm run generate` in
`web/`. No schema change is expected; if the server filter needs an index on
`audit_log (server_id, id)`, that is a new migration and needs a human
review.

Recommendation: do it as described.

Done when: "Activity" on a server's page lists that server's changes only,
newest first, a terminal opened on it is not listed but is counted in the
line above, unticking "Changes only" shows it, and `make lint`,
`make test-integration` and `make web-check` pass.

## 7. A Registries page

Status: the page, "Test" and the providers' help are built (2026-12-11). The
AWS part is not.

- Kaze words a refused pull itself: "ghcr.io refused the pull. The image does
  not exist, or it is private and this group has no registry login for
  ghcr.io", or, with a login, that the registry refused it. Registries answer
  a missing image and a missing login alike, so the words name both. The
  Images page links them to the Registries page.
- "Test" answers 200 with `works` and the registry's words, and 409 when no
  server of the group is online. The audit records `works` and the server.
- A login for the same host names the one the group has: `This group has a
  login for ghcr.io already: "GitHub"`.
- The form does not take an Amazon ECR host yet, and says why.

Today: Kaze stores a login for a private registry per group and host, and
uses it for pulls, new containers, Compose deploys and deploy hooks
(`internal/fleet/registry.go`). The API is complete: `GET, POST
/groups/{id}/registries`, `PATCH, DELETE /registries/{rid}`, with
`registry.view` and `registry.manage`. The dashboard has no screen for any of
it. The Images page says "The group's registry login is used when it has
one" (`web/src/pages/images.tsx`), and nobody can add one without calling
the API by hand.

Change: a page to see, add, change and remove registry logins.

- **Where.** "Registries" in the sidebar, for those who hold `registry.view`
  in at least one group. Not inside Groups: that page is for superadmins,
  and `registry.manage` is a permission a group's own admin can hold.
- **The table.** Group, name, registry (host), username, last changed. Never
  a password. Only the groups where the person holds `registry.view`.
- **Add**, for those with `registry.manage` in the chosen group: group,
  provider, name, host, username, password. Choosing a provider fills the
  host where it is fixed, and puts the right words on the two fields (see
  the table below). "Other" leaves all of it open.
- **Edit**: name, username, password. The password field is empty and says
  "Leave empty to keep the one that is stored." The host cannot be changed,
  as the API says: remove the login and add another.
- **Remove**, with a confirmation that says pulls from that registry will
  fail for the group's servers from then on.
- **The password field** is handled like the SSH key field of phase 11, so a
  password manager does not offer to save it as the person's own login. Its value is dropped from the
  page's memory once it is sent.
- **One login per group and host** stays the rule. A second one for the same
  host is refused with words that say which login already has it.
- **On the Images page**, the hint links "registry login" to this page. A
  pull that the registry refuses for lack of a login says so in plain words
  ("ghcr.io refused the login" or "ghcr.io wants a login and this group has
  none") with the same link, in place of Docker's raw text.

### Test a login

A "Test" button on a login, for those with `registry.manage`. New operation
`POST /registries/{rid}/test`, audited as `registry.test`.

- Kaze asks the Docker daemon of one online server of the group to try the
  login (`POST /auth` of the Docker API, through the `docker` stream). So the
  test runs from where the pulls run, and Kaze itself never calls a typed
  address. No new agent and no new protocol version.
- The answer is in words: "The login works", or what the registry said. It
  never repeats the password.
- With no online server in the group, the button says why it cannot test.

After changing `api/openapi.yaml`: `make generate`, and `npm run generate` in
`web/`.

### Which registries work

What Kaze can keep today is one fixed username and one fixed password (at
most 4096 characters) per host. Every registry that takes such a pair works
now, with no change to the back end:

| Provider | Host | Username | Password |
|---|---|---|---|
| Docker Hub | `docker.io` (filled in) | The Docker ID | An access token, read only |
| GitHub | `ghcr.io` | The GitHub user name | A personal access token (classic) with `read:packages` |
| GitLab | `registry.gitlab.com`, or the host of one's own GitLab | A deploy token's name, or the user name | The deploy token, or a personal access token with `read_registry` |
| DigitalOcean | `registry.digitalocean.com` | An API token | The same API token again |
| Google (Artifact Registry) | `<region>-docker.pkg.dev` | `_json_key` | The whole JSON key file of a service account that may read |
| Azure | `<name>.azurecr.io` | A service principal's ID, or a token's name | Its secret, or the token's password |
| Quay | `quay.io` | A robot account, `org+name` | The robot's token |
| One's own (Harbor, Gitea, Forgejo, Nexus, `registry`) | Its host, with the port when it has one | The user or robot account | Its password or token |

The form's help text for a provider says the same, in one line, and asks for
a token that can only read.

Not working, and said so in the form:

- **Logins that run out.** Google's `oauth2accesstoken` (an hour) and
  Azure's `az acr login --expose-token` (three hours) are passwords that stop
  working. The kinds in the table do not run out by themselves.
- **Two accounts on one host in one group.** One login per group and host.
- **A registry over plain HTTP or with a certificate the server does not
  trust.** That is a setting of the server's Docker (`insecure-registries`),
  not of the login.

### AWS

AWS (ECR, `<account>.dkr.ecr.<region>.amazonaws.com`) is the one main
provider that does not fit. Its username is `AWS` and its password is made by
`aws ecr get-login-password` and lasts 12 hours. Stored as it is, the login
works for half a day and then every pull fails.

Change, as a second step after the page:

- For an ECR host, the two fields are "Access key ID" and "Secret access
  key", of an IAM user that may only read images
  (`AmazonEC2ContainerRegistryReadOnly`). They are stored like any username
  and password. No schema change: the host tells Kaze it is ECR, and the
  region is read from the host.
- When a login for an ECR host is needed, Kaze asks AWS for a password
  (`ecr:GetAuthorizationToken`) with those keys and hands that to Docker. It
  keeps the answer in memory until an hour before it runs out, and never in
  the database or a log.
- A login for an ECR host with the username `AWS` is refused when it is
  saved, with words that say why and what to type instead.
- "Test" works for it the same way.
- `public.ecr.aws` needs no login to pull, and is not handled.

Open question: how Kaze signs the call to AWS. Recommendation: the `ecr`
module of AWS's own Go SDK, not a signer written here.

Recommendation: build the page, the test and the table's help first; that
covers every main provider except AWS. Then the AWS part.

Done when: a login for `ghcr.io` is added on the Registries page, "Test" says
it works, a private image of that registry is pulled from the Images page, a
wrong password gives a plain message with a link to the page, and `make
lint`, `make test-integration` and `make web-check` pass. For the AWS part: a
private ECR image is still pulled a day after its login was saved.

## 8. Storage providers in the destination form

Today: a backup destination (phase 14 of PLAN-2.md) asks for an endpoint, a
bucket, a region, a folder and two keys. That works with any S3-compatible
storage, but the form does not say so. The endpoint's example is AWS's, the
region is "Optional", and a user of Cloudflare R2 or Backblaze B2 has to find
out alone what to type. A wrong region or endpoint only shows as "The storage
expects another region" after Save.

Change: the form starts with "Provider". Choosing one changes the help and
the examples of the fields, and fills in what can be known. It is a help for
typing: nothing new is stored, and the API and the schema stay as they are.
A destination that is edited shows the provider its endpoint matches, or
"Other".

| Provider | Endpoint | Region | To know |
| --- | --- | --- | --- |
| AWS S3 | `s3.<region>.amazonaws.com`, built from the region | needed, such as `eu-central-1` | keys of an IAM user that may read, write and delete in this bucket only |
| Cloudflare R2 | `<account id>.r2.cloudflarestorage.com` | `auto`, filled in | the form asks for the account ID; an API token of R2 gives the two keys |
| Backblaze B2 | `s3.<region>.backblazeb2.com`, built from the region | needed, such as `us-west-004` | an application key; the key ID is the access key |
| DigitalOcean Spaces | `<region>.digitaloceanspaces.com`, built from the region | needed, such as `fra1` | a Spaces access key |
| Wasabi | `s3.<region>.wasabisys.com`, built from the region | needed, such as `eu-central-1` | |
| Hetzner Object Storage | `<location>.your-objectstorage.com`, built from the location | the location, such as `fsn1` | |
| Scaleway Object Storage | `s3.<region>.scw.cloud`, built from the region | needed, such as `fr-par` | |
| Google Cloud Storage | `storage.googleapis.com`, filled in | `auto`, filled in | HMAC keys of a service account, not its JSON key |
| MinIO or another | typed, with a port if it needs one | optional | "Use HTTPS" can be off for a server in the same network |

Not supported: Azure Blob Storage, which does not speak S3. The form says so
under "Other", so nobody tries.

The endpoints and regions in the table are written from memory. Whoever
builds this checks each against the provider's own documentation first, and
tries at least AWS S3, Cloudflare R2 and one more for real: the tests use an
S3 mock, which proves nothing about a provider.

Rules:

- A field the provider fills in is still shown and can be changed, so an
  unusual setup (a private endpoint, a jurisdiction endpoint of R2) is not
  locked out.
- Each provider has one line of help with a link to where its keys are made.
  The link opens in a new tab.
- The list is a file in `web/src/lib`, one entry per provider, so adding one
  is a few lines.
- Under the provider, one line for every choice: "Turn on versioning or
  object lock on the bucket if the storage has it: a server that is broken
  into could otherwise delete its backups."

Open question: whether Kaze should also refuse a region or endpoint that
cannot be right for the provider, before it tries the storage. Recommendation:
no. The check on Save already writes and deletes a small file, and its
message names what the storage said.

Recommendation: build it with the fixes to the destination form from the
backups review, since both touch the same dialog.

Done when: choosing Cloudflare R2, typing an account ID, a bucket and the two
keys saves a destination without typing an endpoint or a region; an existing
AWS destination opens with "AWS S3" chosen; "Other" works as the form does
today; and `make web-check` passes.
