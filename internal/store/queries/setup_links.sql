-- name: CreateSetupLink :one
INSERT INTO setup_links (id, user_id, token_hash, created_by, expires_at)
VALUES (@id, @user_id, @token_hash, @created_by, @expires_at)
RETURNING *;

-- name: GetOpenSetupLinkForUpdate :one
-- Locks the link so it cannot be completed twice at the same time.
SELECT * FROM setup_links
WHERE token_hash = @token_hash AND used_at IS NULL AND expires_at > @now
FOR UPDATE;

-- name: SetSetupLinkTOTPSecret :exec
UPDATE setup_links SET totp_secret_enc = @totp_secret_enc WHERE id = @id;

-- name: MarkSetupLinkUsed :execrows
UPDATE setup_links SET used_at = @now WHERE id = @id AND used_at IS NULL;

-- name: CloseSetupLinksForUser :exec
UPDATE setup_links SET used_at = @now WHERE user_id = @user_id AND used_at IS NULL;
