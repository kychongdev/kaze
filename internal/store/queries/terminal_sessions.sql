-- name: CreateTerminalSession :exec
INSERT INTO terminal_sessions (id, user_id, user_email, server_id, server_name, kind, container_id, client_ip, started_at)
VALUES (@id, @user_id, @user_email, @server_id, @server_name, @kind, @container_id, @client_ip, @started_at);

-- name: EndTerminalSession :exec
UPDATE terminal_sessions SET ended_at = @now WHERE id = @id AND ended_at IS NULL;

-- name: EndOpenTerminalSessions :execrows
-- Every terminal runs through this process, so after a restart none of the
-- sessions that still look open can be.
UPDATE terminal_sessions SET ended_at = @now WHERE ended_at IS NULL;

-- name: GetTerminalSession :one
SELECT * FROM terminal_sessions WHERE id = @id;

-- name: ListTerminalSessionsOfServer :many
SELECT * FROM terminal_sessions
WHERE server_id = @server_id
ORDER BY started_at DESC
LIMIT @max_rows;
