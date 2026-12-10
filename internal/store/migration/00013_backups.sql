-- +goose Up

-- Where backups go: an S3-compatible bucket. A destination belongs to a
-- group and keeps that group from being deleted. The secret key and the
-- age identity that opens the backups are sealed with Kaze's encryption
-- key; the recipient is the identity's public half.
CREATE TABLE backup_destinations (
    id          uuid PRIMARY KEY,
    group_id    uuid        NOT NULL REFERENCES server_groups (id) ON DELETE RESTRICT,
    name        text        NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
    -- Host and optional port, such as s3.eu-central-1.amazonaws.com.
    endpoint    text        NOT NULL CHECK (length(endpoint) BETWEEN 1 AND 253),
    -- HTTPS unless false.
    secure      boolean     NOT NULL DEFAULT true,
    region      text        NOT NULL DEFAULT '' CHECK (length(region) <= 64),
    bucket      text        NOT NULL CHECK (length(bucket) BETWEEN 1 AND 255),
    -- Every key starts with it; '' for none.
    prefix      text        NOT NULL DEFAULT '' CHECK (length(prefix) <= 256),
    access_key  text        NOT NULL CHECK (length(access_key) BETWEEN 1 AND 256),
    secret_key  bytea       NOT NULL,
    identity    bytea       NOT NULL,
    recipient   text        NOT NULL,
    created_by  uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (group_id, name)
);

-- A backup plan: which volumes of one server to copy, where, when, and how
-- many copies to keep. The volumes are named, or are those of a Compose
-- project, found when the plan runs. Its group is its server's.
CREATE TABLE backup_plans (
    id                uuid PRIMARY KEY,
    name              text        NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
    server_id         uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    -- A destination with plans cannot be deleted.
    destination_id    uuid        NOT NULL REFERENCES backup_destinations (id) ON DELETE RESTRICT,
    project           text        CHECK (length(project) BETWEEN 1 AND 255),
    volumes           text[]      NOT NULL DEFAULT '{}',
    -- 'running' copies while the containers run, 'stop' stops the
    -- containers that use the volumes meanwhile, 'command' runs
    -- command with sh -c in command_container first.
    mode              text        NOT NULL CHECK (mode IN ('running', 'stop', 'command')),
    command_container text        CHECK (length(command_container) BETWEEN 1 AND 255),
    command           text        CHECK (length(command) BETWEEN 1 AND 4096),
    -- 'daily', or 'weekly' on weekday (0 is Sunday), at minute_of_day in
    -- Kaze's time zone.
    frequency         text        NOT NULL CHECK (frequency IN ('daily', 'weekly')),
    weekday           smallint    CHECK (weekday BETWEEN 0 AND 6),
    minute_of_day     smallint    NOT NULL CHECK (minute_of_day BETWEEN 0 AND 1439),
    -- How many backups to keep: the newest of each of the last keep_daily
    -- days, keep_weekly weeks and keep_monthly months.
    keep_daily        smallint    NOT NULL CHECK (keep_daily BETWEEN 0 AND 100),
    keep_weekly       smallint    NOT NULL CHECK (keep_weekly BETWEEN 0 AND 100),
    keep_monthly      smallint    NOT NULL CHECK (keep_monthly BETWEEN 0 AND 100),
    is_enabled        boolean     NOT NULL DEFAULT true,
    -- When the schedule next asks for a run.
    next_run_at       timestamptz NOT NULL,
    created_by        uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    CHECK ((project IS NULL) = (cardinality(volumes) > 0)),
    CHECK (cardinality(volumes) <= 64),
    CHECK ((mode = 'command') = (command IS NOT NULL AND command_container IS NOT NULL)),
    CHECK ((frequency = 'weekly') = (weekday IS NOT NULL)),
    CHECK (keep_daily + keep_weekly + keep_monthly > 0)
);
CREATE INDEX backup_plans_server_id_idx ON backup_plans (server_id);
CREATE INDEX backup_plans_destination_id_idx ON backup_plans (destination_id);

-- The alert channels a plan notifies when one of its runs fails.
CREATE TABLE backup_plan_channels (
    plan_id    uuid NOT NULL REFERENCES backup_plans (id) ON DELETE CASCADE,
    channel_id uuid NOT NULL REFERENCES alert_channels (id) ON DELETE CASCADE,
    PRIMARY KEY (plan_id, channel_id)
);
CREATE INDEX backup_plan_channels_channel_id_idx ON backup_plan_channels (channel_id);

-- One run of a plan. A run waits (started_at NULL) until its server is
-- online. Names and group are copied, so the history still reads after
-- the plan or server is deleted. Runs older than 90 days are removed.
CREATE TABLE backup_runs (
    id           uuid PRIMARY KEY,
    plan_id      uuid        REFERENCES backup_plans (id) ON DELETE SET NULL,
    plan_name    text        NOT NULL,
    server_id    uuid        REFERENCES servers (id) ON DELETE SET NULL,
    server_name  text        NOT NULL,
    group_id     uuid        REFERENCES server_groups (id) ON DELETE SET NULL,
    -- 'schedule', or 'manual' for "Back up now" by user_id.
    trigger      text        NOT NULL CHECK (trigger IN ('schedule', 'manual')),
    user_id      uuid        REFERENCES users (id) ON DELETE SET NULL,
    requested_at timestamptz NOT NULL DEFAULT now(),
    started_at   timestamptz,
    ended_at     timestamptz,
    -- Bytes stored, over all volumes.
    size         bigint      NOT NULL DEFAULT 0,
    -- The volumes that failed, in words: ["db: the volume is gone"].
    failures     jsonb       NOT NULL DEFAULT '[]',
    -- Why the run as a whole failed, in words.
    error        text,
    CHECK (started_at IS NOT NULL OR ended_at IS NULL)
);
-- A plan waits at most once.
CREATE UNIQUE INDEX backup_runs_waiting_idx ON backup_runs (plan_id) WHERE started_at IS NULL;
CREATE INDEX backup_runs_requested_at_idx ON backup_runs (requested_at DESC, id DESC);

-- One backup of one volume, as it is in the storage. A row goes when the
-- plan's retention deletes the backup. Deleting a destination deletes its
-- rows and leaves the backups in the storage.
CREATE TABLE backups (
    id             uuid PRIMARY KEY,
    destination_id uuid        NOT NULL REFERENCES backup_destinations (id) ON DELETE CASCADE,
    plan_id        uuid        REFERENCES backup_plans (id) ON DELETE SET NULL,
    run_id         uuid        REFERENCES backup_runs (id) ON DELETE SET NULL,
    server_id      uuid        REFERENCES servers (id) ON DELETE SET NULL,
    server_name    text        NOT NULL,
    group_id       uuid        REFERENCES server_groups (id) ON DELETE SET NULL,
    volume         text        NOT NULL,
    object_key     text        NOT NULL,
    size           bigint      NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (destination_id, object_key)
);
CREATE INDEX backups_plan_volume_idx ON backups (plan_id, volume, created_at DESC) WHERE plan_id IS NOT NULL;
CREATE INDEX backups_created_at_idx ON backups (created_at DESC, id DESC);

-- A backup copied into a volume. Kept 90 days.
CREATE TABLE backup_restores (
    id           uuid PRIMARY KEY,
    backup_id    uuid        REFERENCES backups (id) ON DELETE SET NULL,
    -- The volume and server the backup was made from.
    from_volume  text        NOT NULL,
    from_server  text        NOT NULL,
    server_id    uuid        REFERENCES servers (id) ON DELETE SET NULL,
    server_name  text        NOT NULL,
    group_id     uuid        REFERENCES server_groups (id) ON DELETE SET NULL,
    volume       text        NOT NULL,
    -- true when what the volume held was replaced.
    overwrite    boolean     NOT NULL,
    user_id      uuid        REFERENCES users (id) ON DELETE SET NULL,
    started_at   timestamptz NOT NULL DEFAULT now(),
    ended_at     timestamptz,
    size         bigint      NOT NULL DEFAULT 0,
    error        text
);
CREATE INDEX backup_restores_started_at_idx ON backup_restores (started_at DESC, id DESC);

-- Whoever may see volumes may see backups. Making plans and destinations,
-- and restoring, go to roles that may remove servers: admins.
INSERT INTO role_permissions (role_id, permission)
SELECT role_id, 'backup.view' FROM role_permissions WHERE permission = 'volume.view'
ON CONFLICT DO NOTHING;
INSERT INTO role_permissions (role_id, permission)
SELECT role_id, 'backup.manage' FROM role_permissions WHERE permission = 'server.remove'
ON CONFLICT DO NOTHING;
INSERT INTO role_permissions (role_id, permission)
SELECT role_id, 'backup.restore' FROM role_permissions WHERE permission = 'server.remove'
ON CONFLICT DO NOTHING;

-- +goose Down
DELETE FROM role_permissions WHERE permission IN ('backup.view', 'backup.manage', 'backup.restore');
DROP TABLE backup_restores;
DROP TABLE backups;
DROP TABLE backup_runs;
DROP TABLE backup_plan_channels;
DROP TABLE backup_plans;
DROP TABLE backup_destinations;
