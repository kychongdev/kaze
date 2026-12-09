-- +goose Up

-- A deploy hook of a Compose project: a secret URL that CI calls after it
-- pushed an image. A call pulls the images the project's Compose file names
-- and deploys the current version; it takes no other input.
CREATE TABLE compose_hooks (
    id          uuid PRIMARY KEY,
    -- Removing a project removes its hooks.
    project_id  uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    -- "GitHub Actions". Shown in the project's runs and the audit log.
    name        text        NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
    -- The SHA-256 of the secret. The secret itself is shown once, when the
    -- hook is made or given a new one, and never stored.
    secret_hash bytea       NOT NULL UNIQUE CHECK (octet_length(secret_hash) = 32),
    is_enabled  boolean     NOT NULL DEFAULT true,
    created_by  uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, name)
);

-- The alert channels a hook notifies when its run fails.
CREATE TABLE compose_hook_channels (
    hook_id    uuid NOT NULL REFERENCES compose_hooks (id) ON DELETE CASCADE,
    channel_id uuid NOT NULL REFERENCES alert_channels (id) ON DELETE CASCADE,
    PRIMARY KEY (hook_id, channel_id)
);
CREATE INDEX compose_hook_channels_channel_id_idx ON compose_hook_channels (channel_id);

-- One Compose action on a project, from the dashboard or from a hook, with
-- what it printed. A hook's run waits here while another action runs on
-- the project, so a call is not lost when Kaze restarts. Runs older than 90
-- days are removed.
CREATE TABLE compose_runs (
    id            uuid PRIMARY KEY,
    project_id    uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    -- The audit action without its "compose." prefix: 'hook_deploy' is a
    -- pull and then a deploy, started by a hook.
    action        text        NOT NULL CHECK (action IN ('deploy', 'rollback', 'pull', 'restart', 'down', 'hook_deploy')),
    -- Who started it: a hook, or a user from the dashboard. The hook's name
    -- is copied, so the run still reads after the hook is removed.
    hook_id       uuid        REFERENCES compose_hooks (id) ON DELETE SET NULL,
    hook_name     text,
    user_id       uuid        REFERENCES users (id) ON DELETE SET NULL,
    -- The version it deployed, for the actions that deploy one.
    version_id    uuid        REFERENCES project_versions (id) ON DELETE SET NULL,
    requested_at  timestamptz NOT NULL DEFAULT now(),
    -- NULL while it waits for another action on the project to end.
    started_at    timestamptz,
    ended_at      timestamptz,
    -- The exit code of the last Compose command it ran. NULL when it ended
    -- before one ran, or when Kaze stopped during the run; error says why.
    exit_code     integer,
    -- Why the run could not finish, in words: "The server is offline."
    error         text,
    -- What the Compose commands printed, gzip-compressed: at most 1 MiB
    -- before compression. When there was more, the start was dropped.
    output        bytea,
    is_truncated  boolean     NOT NULL DEFAULT false,
    CHECK ((action = 'hook_deploy') = (hook_name IS NOT NULL)),
    CHECK (action = 'hook_deploy' OR hook_id IS NULL),
    CHECK (action <> 'hook_deploy' OR user_id IS NULL),
    CHECK (started_at IS NOT NULL OR ended_at IS NULL),
    CHECK (ended_at IS NULL OR exit_code IS NOT NULL OR error IS NOT NULL)
);
-- At most one run of a project waits: ten calls during a run still give
-- one more run, not ten.
CREATE UNIQUE INDEX compose_runs_waiting_idx ON compose_runs (project_id) WHERE started_at IS NULL;
-- At most one runs at a time. A run that was running when Kaze stopped is
-- ended with an error when Kaze starts.
CREATE UNIQUE INDEX compose_runs_running_idx ON compose_runs (project_id)
    WHERE started_at IS NOT NULL AND ended_at IS NULL;
CREATE INDEX compose_runs_project_id_idx ON compose_runs (project_id, requested_at DESC, id DESC);
-- Finds the runs older than 90 days.
CREATE INDEX compose_runs_requested_at_idx ON compose_runs (requested_at);

-- +goose Down
DROP TABLE compose_runs;
DROP TABLE compose_hook_channels;
DROP TABLE compose_hooks;
