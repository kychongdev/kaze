-- name: CreateUser :one
INSERT INTO users (id, email, name, is_superadmin)
VALUES (@id, @email, @name, @is_superadmin)
RETURNING *;

-- name: GetUser :one
SELECT * FROM users WHERE id = @id;

-- name: GetUserForUpdate :one
-- Locks the row so a read-then-write on it cannot race with another request.
SELECT * FROM users WHERE id = @id FOR UPDATE;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE email = @email;

-- name: ListUsers :many
SELECT * FROM users ORDER BY created_at, id;

-- name: UpdateUser :one
UPDATE users
SET name          = COALESCE(sqlc.narg('name'), name),
    is_superadmin = COALESCE(sqlc.narg('is_superadmin'), is_superadmin),
    disabled_at   = CASE
                        WHEN sqlc.narg('disabled')::boolean IS NULL THEN disabled_at
                        WHEN sqlc.narg('disabled')::boolean THEN COALESCE(disabled_at, now())
                        ELSE NULL
                    END,
    updated_at    = now()
WHERE id = @id
RETURNING *;

-- name: DeleteUser :execrows
DELETE FROM users WHERE id = @id;

-- name: LockActiveSuperadmins :many
-- Locks every active superadmin row. Callers that are about to remove, demote
-- or disable a superadmin take this lock first, so two such changes cannot
-- both pass the "at least one superadmin is left" check.
SELECT id FROM users
WHERE is_superadmin AND disabled_at IS NULL
ORDER BY id
FOR UPDATE;

-- name: CompleteUserSetup :exec
UPDATE users
SET password_hash     = @password_hash,
    totp_secret_enc   = @totp_secret_enc,
    totp_confirmed_at = now(),
    totp_last_step    = @totp_last_step,
    session_epoch     = session_epoch + 1,
    updated_at        = now()
WHERE id = @id;

-- name: SetPasswordHash :one
-- Only when the sessions were not ended since the caller read the user: no
-- row comes back otherwise.
UPDATE users
SET password_hash = @password_hash,
    session_epoch = session_epoch + 1,
    updated_at    = now()
WHERE id = @id AND session_epoch = @session_epoch
RETURNING session_epoch;

-- name: AdvanceTOTPStep :execrows
-- Succeeds only when the step is newer than the last accepted one.
UPDATE users SET totp_last_step = @step
WHERE id = @id AND totp_last_step < @step;

-- name: BumpSessionEpoch :exec
UPDATE users SET session_epoch = session_epoch + 1, updated_at = now() WHERE id = @id;
