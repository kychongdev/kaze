-- +goose Up

-- An open preview: a random hostname that leads to one port of one
-- container. The row is deleted when the preview is closed.
CREATE TABLE previews (
    id             uuid PRIMARY KEY,
    -- Removing a server closes its previews.
    server_id      uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    -- The container when the preview was opened, for display only.
    container_id   text        NOT NULL,
    -- What the preview follows: a container that is recreated keeps its
    -- name and gets a new ID.
    container_name text        NOT NULL,
    port           integer     NOT NULL CHECK (port BETWEEN 1 AND 65535),
    -- The first label of the hostname: 16 random characters. Whoever knows
    -- it can open the preview, so it is as secret as a link can be.
    name           text        NOT NULL UNIQUE,
    created_by     uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    -- Opening the same port of the same container twice gives one preview.
    UNIQUE (server_id, container_name, port)
);

-- +goose Down
DROP TABLE previews;
