-- +goose Up
CREATE EXTENSION IF NOT EXISTS citext;

CREATE TABLE users (
    id                uuid PRIMARY KEY,
    email             citext      NOT NULL UNIQUE,
    name              text        NOT NULL,
    password_hash     text,
    is_superadmin     boolean     NOT NULL DEFAULT false,
    totp_secret_enc   bytea,
    totp_confirmed_at timestamptz,
    -- Last accepted TOTP time step, so a code cannot be used twice.
    totp_last_step    bigint      NOT NULL DEFAULT 0,
    -- Bumped to invalidate every session the user holds.
    session_epoch     integer     NOT NULL DEFAULT 0,
    disabled_at       timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE setup_links (
    id              uuid PRIMARY KEY,
    user_id         uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash      bytea       NOT NULL UNIQUE,
    -- TOTP secret offered to the user while the link is open; copied to users on completion.
    totp_secret_enc bytea,
    created_by      uuid        REFERENCES users (id) ON DELETE SET NULL,
    expires_at      timestamptz NOT NULL,
    used_at         timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX setup_links_user_id_idx ON setup_links (user_id);

-- Schema required by alexedwards/scs pgxstore.
CREATE TABLE sessions (
    token  text PRIMARY KEY,
    data   bytea       NOT NULL,
    expiry timestamptz NOT NULL
);
CREATE INDEX sessions_expiry_idx ON sessions (expiry);

CREATE TABLE server_groups (
    id          uuid PRIMARY KEY,
    name        text        NOT NULL UNIQUE,
    description text        NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE roles (
    id          uuid PRIMARY KEY,
    name        text        NOT NULL UNIQUE,
    description text        NOT NULL DEFAULT '',
    is_starter  boolean     NOT NULL DEFAULT false,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE role_permissions (
    role_id    uuid NOT NULL REFERENCES roles (id) ON DELETE CASCADE,
    permission text NOT NULL,
    PRIMARY KEY (role_id, permission)
);

-- A NULL group_id means the grant applies to all groups.
CREATE TABLE role_assignments (
    id         uuid PRIMARY KEY,
    user_id    uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role_id    uuid        NOT NULL REFERENCES roles (id) ON DELETE CASCADE,
    group_id   uuid        REFERENCES server_groups (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE NULLS NOT DISTINCT (user_id, role_id, group_id)
);

CREATE TABLE user_permissions (
    id         uuid PRIMARY KEY,
    user_id    uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    permission text        NOT NULL,
    group_id   uuid        REFERENCES server_groups (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE NULLS NOT DISTINCT (user_id, permission, group_id)
);

-- Append only. No foreign keys, so entries outlive the users and groups they mention.
-- Monthly partitions are created and dropped by the server (internal/audit).
CREATE TABLE audit_log (
    id         bigint GENERATED ALWAYS AS IDENTITY,
    at         timestamptz NOT NULL DEFAULT now(),
    user_id    uuid,
    user_email text        NOT NULL DEFAULT '',
    ip         inet,
    action     text        NOT NULL,
    group_id   uuid,
    server_id  uuid,
    target     text        NOT NULL DEFAULT '',
    detail     jsonb       NOT NULL DEFAULT '{}',
    result     text        NOT NULL CHECK (result IN ('ok', 'denied', 'error')),
    PRIMARY KEY (id, at)
) PARTITION BY RANGE (at);
CREATE INDEX audit_log_at_idx ON audit_log (at DESC);
CREATE INDEX audit_log_user_id_idx ON audit_log (user_id, at DESC);
CREATE INDEX audit_log_group_id_idx ON audit_log (group_id, at DESC);

CREATE TABLE app_state (
    key   text PRIMARY KEY,
    value text NOT NULL
);

-- +goose Down
DROP TABLE app_state;
DROP TABLE audit_log;
DROP TABLE user_permissions;
DROP TABLE role_assignments;
DROP TABLE role_permissions;
DROP TABLE roles;
DROP TABLE server_groups;
DROP TABLE sessions;
DROP TABLE setup_links;
DROP TABLE users;
