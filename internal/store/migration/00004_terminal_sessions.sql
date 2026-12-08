-- +goose Up

-- Who had a shell, where and when. What was typed or shown is not recorded.
--
-- The row outlives the user and the server it is about: when one of them is
-- deleted its ID is cleared, and the email and the server name written down
-- at the start still say who and where.
CREATE TABLE terminal_sessions (
    id           uuid PRIMARY KEY,
    user_id      uuid        REFERENCES users (id) ON DELETE SET NULL,
    user_email   text        NOT NULL,
    server_id    uuid        REFERENCES servers (id) ON DELETE SET NULL,
    server_name  text        NOT NULL,
    -- 'host' is a shell on the server itself, 'exec' one inside a container.
    kind         text        NOT NULL CHECK (kind IN ('host', 'exec')),
    -- The container of an 'exec' session; empty for 'host'.
    container_id text        NOT NULL DEFAULT '',
    client_ip    inet,
    started_at   timestamptz NOT NULL DEFAULT now(),
    -- NULL while the session is open.
    ended_at     timestamptz
);
CREATE INDEX terminal_sessions_server_id_idx ON terminal_sessions (server_id, started_at DESC);
CREATE INDEX terminal_sessions_user_id_idx ON terminal_sessions (user_id, started_at DESC);
-- Finds the sessions that were open when Kaze stopped.
CREATE INDEX terminal_sessions_open_idx ON terminal_sessions (started_at) WHERE ended_at IS NULL;

-- +goose Down
DROP TABLE terminal_sessions;
