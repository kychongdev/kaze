-- name: CreateTerminalSession :exec
INSERT INTO terminal_sessions (id, user_id, user_email, server_id, server_name, kind, container_id, client_ip, started_at)
VALUES (@id, @user_id, @user_email, @server_id, @server_name, @kind, @container_id, @client_ip, @started_at);

-- name: EndTerminalSession :exec
UPDATE terminal_sessions SET ended_at = @now WHERE id = @id AND ended_at IS NULL;

-- name: GetTerminalSession :one
SELECT * FROM terminal_sessions WHERE id = @id;

-- name: ListTerminalSessionsOfServer :many
SELECT * FROM terminal_sessions
WHERE server_id = @server_id
ORDER BY started_at DESC
LIMIT @max_rows;

-- name: ListOpenTerminalSessionsOfServer :many
SELECT * FROM terminal_sessions
WHERE server_id = @server_id AND ended_at IS NULL
ORDER BY started_at;

-- name: CountOpenTerminalSessionsOfUser :one
SELECT count(*) FROM terminal_sessions
WHERE server_id = @server_id AND user_id = @user_id AND ended_at IS NULL;

-- name: CountOpenTerminalSessionsByServer :many
SELECT server_id::uuid AS server_id, count(*) AS open_sessions FROM terminal_sessions
WHERE ended_at IS NULL AND server_id IS NOT NULL
GROUP BY server_id;

-- name: ListServersWithOpenTerminalSessions :many
SELECT DISTINCT server_id::uuid AS server_id FROM terminal_sessions
WHERE ended_at IS NULL AND server_id IS NOT NULL;

-- name: EndOpenTerminalSessionsOfServer :execrows
UPDATE terminal_sessions SET ended_at = @now WHERE server_id = @server_id AND ended_at IS NULL;

-- name: EndOrphanTerminalSessions :execrows
-- A session of a server that was removed cannot be reached any more.
UPDATE terminal_sessions SET ended_at = @now WHERE server_id IS NULL AND ended_at IS NULL;
