-- +goose Up

-- A Compose project Kaze manages on a server: Kaze holds its files and
-- deploys them through the server's agent. Projects that were started by
-- hand have no row until their file is imported.
--
-- Swarm stacks (phase 9) will be projects of another kind that belong to a
-- cluster instead of a server; that phase adds what they need.
CREATE TABLE projects (
    id                 uuid PRIMARY KEY,
    kind               text        NOT NULL DEFAULT 'compose' CHECK (kind IN ('compose')),
    -- Removing a server forgets its projects. Their containers are left
    -- running: Kaze cannot reach a server it no longer knows.
    server_id          uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    -- The Compose project name, which is also the directory on the server.
    name               text        NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    -- Set to the newest version whenever a version is deployed. NULL only
    -- for the moment between creating the project and its first version.
    current_version_id uuid,
    created_by         uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    UNIQUE (server_id, name)
);

-- One saved state of a project's files. Every deploy, rollback and import
-- adds a version, so the history reads in order; the newest 20 of each
-- project are kept.
CREATE TABLE project_versions (
    id            uuid PRIMARY KEY,
    project_id    uuid        NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    -- Counts up from 1 within a project and is never reused.
    version       integer     NOT NULL CHECK (version > 0),
    -- The Compose file and the .env file, encrypted with KAZE_SECRET_KEY.
    -- A project without a .env file has NULL.
    compose_enc   bytea       NOT NULL,
    env_enc       bytea,
    -- 'deploy' is a file someone saved, 'rollback' a copy of an earlier
    -- version, 'import' the file of a project that was started by hand.
    source        text        NOT NULL CHECK (source IN ('deploy', 'rollback', 'import')),
    -- The version a rollback copied.
    restored_from integer,
    created_by    uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    -- When `docker compose up` for this version ended, and its exit code.
    -- NULL for an import, and while the deploy runs or when it never
    -- started.
    deployed_at   timestamptz,
    exit_code     integer,
    UNIQUE (project_id, version)
);

ALTER TABLE projects
    ADD CONSTRAINT projects_current_version_id_fkey
    FOREIGN KEY (current_version_id) REFERENCES project_versions (id) ON DELETE SET NULL;

-- +goose Down
ALTER TABLE projects DROP CONSTRAINT projects_current_version_id_fkey;
DROP TABLE project_versions;
DROP TABLE projects;
