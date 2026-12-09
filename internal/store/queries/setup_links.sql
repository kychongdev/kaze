-- name: CreateSetupLink :one
INSERT INTO setup_links (id, user_id, token_hash, created_by, expires_at)
VALUES (@id, @user_id, @token_hash, @created_by, @expires_at)
RETURNING *;

-- name: GetOpenSetupLinkUserID :one
-- Whose open link this is, without a lock. Callers lock the user next and
-- the link after it: every path that changes setup links takes the user's
-- row first, so they wait for each other instead of deadlocking.
SELECT user_id FROM setup_links
WHERE token_hash = @token_hash AND used_at IS NULL AND expires_at > @now;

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
