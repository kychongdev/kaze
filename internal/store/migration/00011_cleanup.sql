-- +goose Up

-- A cleanup plan: what to remove from the servers it covers, and when.
-- Volumes are never removed by a plan.
CREATE TABLE cleanup_plans (
    id                 uuid PRIMARY KEY,
    name               text        NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
    -- Which servers the plan covers: one server, the servers of one group,
    -- or every server when both are NULL.
    server_id          uuid        REFERENCES servers (id) ON DELETE CASCADE,
    group_id           uuid        REFERENCES server_groups (id) ON DELETE CASCADE,
    -- 'daily', or 'weekly' on weekday (0 is Sunday), at minute_of_day in
    -- Kaze's time zone.
    frequency          text        NOT NULL CHECK (frequency IN ('daily', 'weekly')),
    weekday            smallint    CHECK (weekday BETWEEN 0 AND 6),
    minute_of_day      smallint    NOT NULL CHECK (minute_of_day BETWEEN 0 AND 1439),
    -- What to remove. A NULL number of days leaves that kind alone.
    -- Stopped containers that stopped more than this many days ago.
    container_days     integer     CHECK (container_days BETWEEN 0 AND 3650),
    -- Images no container uses, made more than this many days ago: every
    -- such image when all_images, only those without a tag otherwise.
    image_days         integer     CHECK (image_days BETWEEN 0 AND 3650),
    all_images         boolean     NOT NULL DEFAULT false,
    -- Build cache not used for this many days.
    build_cache_days   integer     CHECK (build_cache_days BETWEEN 0 AND 3650),
    -- Networks no container uses.
    networks           boolean     NOT NULL DEFAULT false,
    is_enabled         boolean     NOT NULL DEFAULT true,
    -- When the schedule next asks for a run.
    next_run_at        timestamptz NOT NULL,
    created_by         uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    CHECK (server_id IS NULL OR group_id IS NULL),
    CHECK ((frequency = 'weekly') = (weekday IS NOT NULL)),
    CHECK (container_days IS NOT NULL OR image_days IS NOT NULL OR build_cache_days IS NOT NULL OR networks)
);
CREATE INDEX cleanup_plans_server_id_idx ON cleanup_plans (server_id) WHERE server_id IS NOT NULL;
CREATE INDEX cleanup_plans_group_id_idx ON cleanup_plans (group_id) WHERE group_id IS NOT NULL;

-- The alert channels a plan notifies when one of its runs fails.
CREATE TABLE cleanup_plan_channels (
    plan_id    uuid NOT NULL REFERENCES cleanup_plans (id) ON DELETE CASCADE,
    channel_id uuid NOT NULL REFERENCES alert_channels (id) ON DELETE CASCADE,
    PRIMARY KEY (plan_id, channel_id)
);
CREATE INDEX cleanup_plan_channels_channel_id_idx ON cleanup_plan_channels (channel_id);

-- One run of a plan on one server. A run waits (started_at NULL) until its
-- server is online. The plan's and the server's names and group are
-- copied, so the history still reads after either is deleted. Runs older
-- than 90 days are removed.
CREATE TABLE cleanup_runs (
    id              uuid PRIMARY KEY,
    -- Deleting a plan deletes its waiting runs and keeps the others.
    plan_id         uuid        REFERENCES cleanup_plans (id) ON DELETE SET NULL,
    plan_name       text        NOT NULL,
    server_id       uuid        REFERENCES servers (id) ON DELETE SET NULL,
    server_name     text        NOT NULL,
    group_id        uuid        REFERENCES server_groups (id) ON DELETE SET NULL,
    -- 'schedule', or 'manual' for "Clean up now" by user_id.
    trigger         text        NOT NULL CHECK (trigger IN ('schedule', 'manual')),
    user_id         uuid        REFERENCES users (id) ON DELETE SET NULL,
    requested_at    timestamptz NOT NULL DEFAULT now(),
    started_at      timestamptz,
    ended_at        timestamptz,
    -- What was removed: {"containers": [...], "images": [...],
    -- "networks": [...], "build_cache": n}, names only.
    removed         jsonb       NOT NULL DEFAULT '{}',
    space_reclaimed bigint      NOT NULL DEFAULT 0,
    -- What could not be removed, in words, one entry each.
    failures        jsonb       NOT NULL DEFAULT '[]',
    -- Why the run as a whole failed, in words: "The server is offline."
    error           text,
    CHECK (started_at IS NOT NULL OR ended_at IS NULL)
);
-- A plan waits at most once per server: a server that is offline for a
-- week is cleaned up once when it is back.
CREATE UNIQUE INDEX cleanup_runs_waiting_idx ON cleanup_runs (plan_id, server_id) WHERE started_at IS NULL;
CREATE INDEX cleanup_runs_requested_at_idx ON cleanup_runs (requested_at DESC, id DESC);

-- +goose Down
DROP TABLE cleanup_runs;
DROP TABLE cleanup_plan_channels;
DROP TABLE cleanup_plans;
