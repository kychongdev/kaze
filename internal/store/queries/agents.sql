-- name: CreateEnrollmentToken :one
INSERT INTO enrollment_tokens (id, token_hash, group_id, server_name, server_id, is_kaze_host, created_by, expires_at)
VALUES (@id, @token_hash, @group_id, @server_name, @server_id, @is_kaze_host, @created_by, @expires_at)
RETURNING *;

-- name: GetOpenEnrollmentTokenForUpdate :one
-- Locks the token so it cannot be used twice at the same time.
SELECT * FROM enrollment_tokens
WHERE token_hash = @token_hash AND used_at IS NULL AND expires_at > @now
FOR UPDATE;

-- name: MarkEnrollmentTokenUsed :exec
UPDATE enrollment_tokens SET used_at = @now WHERE id = @id;

-- name: CloseEnrollmentTokensForServer :exec
-- An older token for the same server must not outlive a newer one.
UPDATE enrollment_tokens SET used_at = @now WHERE server_id = @server_id AND used_at IS NULL;

-- name: DeleteOldEnrollmentTokens :exec
DELETE FROM enrollment_tokens WHERE expires_at < @before;

-- name: UpsertAgentCredential :exec
-- A server that enrolls again gets a new credential in place of the old one.
INSERT INTO agent_credentials (server_id, token_hash)
VALUES (@server_id, @token_hash)
ON CONFLICT (server_id) DO UPDATE
SET token_hash = EXCLUDED.token_hash,
    rotated_at = now(),
    revoked_at = NULL;

-- name: GetServerByAgentCredential :one
SELECT servers.* FROM servers
JOIN agent_credentials ON agent_credentials.server_id = servers.id
WHERE agent_credentials.token_hash = @token_hash AND agent_credentials.revoked_at IS NULL;

-- name: RevokeAgentCredential :exec
UPDATE agent_credentials SET revoked_at = @now WHERE server_id = @server_id AND revoked_at IS NULL;

-- name: RecordAgentConnected :exec
UPDATE servers
SET agent_version = @agent_version,
    last_seen_at  = now(),
    updated_at    = now()
WHERE id = @id;

-- name: TouchServer :exec
UPDATE servers SET last_seen_at = now() WHERE id = @id;
