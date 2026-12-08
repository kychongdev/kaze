-- +goose Up

-- A server Kaze manages. Whether it is online is kept in memory;
-- last_seen_at is only for display.
CREATE TABLE servers (
    id             uuid PRIMARY KEY,
    -- A group cannot be deleted while it still has servers.
    group_id       uuid        NOT NULL REFERENCES server_groups (id) ON DELETE RESTRICT,
    name           text        NOT NULL UNIQUE,
    hostname       text        NOT NULL DEFAULT '',
    os             text        NOT NULL DEFAULT '',
    arch           text        NOT NULL DEFAULT '',
    kernel         text        NOT NULL DEFAULT '',
    agent_version  text        NOT NULL DEFAULT '',
    docker_version text        NOT NULL DEFAULT '',
    is_kaze_host   boolean     NOT NULL DEFAULT false,
    last_seen_at   timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX servers_group_id_idx ON servers (group_id);

-- A login for a private image registry, shared by the servers of one group.
CREATE TABLE registries (
    id           uuid PRIMARY KEY,
    group_id     uuid        NOT NULL REFERENCES server_groups (id) ON DELETE CASCADE,
    name         text        NOT NULL,
    -- The registry's host name as it appears in image names, such as ghcr.io.
    host         text        NOT NULL,
    username     text        NOT NULL,
    -- Sealed with KAZE_SECRET_KEY (AES-256-GCM).
    password_enc bytea       NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (group_id, host)
);

-- +goose Down
DROP TABLE registries;
DROP TABLE servers;
