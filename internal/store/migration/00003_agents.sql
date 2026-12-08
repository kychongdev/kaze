-- +goose Up

-- A one-time token that lets a new agent join Kaze as a server. Only a
-- hash of the token is stored.
CREATE TABLE enrollment_tokens (
    id           uuid PRIMARY KEY,
    token_hash   bytea       NOT NULL UNIQUE,
    group_id     uuid        NOT NULL REFERENCES server_groups (id) ON DELETE CASCADE,
    -- The name the new server gets.
    server_name  text        NOT NULL,
    -- Set when the token gives an existing server a new credential, after
    -- its old one was revoked. NULL for a token that adds a new server.
    server_id    uuid        REFERENCES servers (id) ON DELETE CASCADE,
    is_kaze_host boolean     NOT NULL DEFAULT false,
    created_by   uuid        REFERENCES users (id) ON DELETE SET NULL,
    expires_at   timestamptz NOT NULL,
    used_at      timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX enrollment_tokens_expires_at_idx ON enrollment_tokens (expires_at);

-- What an agent proves its identity with on every connection. Only a hash
-- is stored. A server has at most one; a revoked one is kept so the row
-- shows when access was taken away.
CREATE TABLE agent_credentials (
    server_id  uuid PRIMARY KEY REFERENCES servers (id) ON DELETE CASCADE,
    token_hash bytea       NOT NULL UNIQUE,
    rotated_at timestamptz,
    revoked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE agent_credentials;
DROP TABLE enrollment_tokens;
