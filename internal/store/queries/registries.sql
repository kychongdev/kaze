-- name: CreateRegistry :one
INSERT INTO registries (id, group_id, name, host, username, password_enc)
VALUES (@id, @group_id, @name, @host, @username, @password_enc)
RETURNING *;

-- name: GetRegistry :one
SELECT * FROM registries WHERE id = @id;

-- name: GetRegistryByHost :one
SELECT * FROM registries WHERE group_id = @group_id AND host = @host;

-- name: ListRegistriesByGroup :many
SELECT * FROM registries WHERE group_id = @group_id ORDER BY name, host;

-- name: UpdateRegistry :one
UPDATE registries
SET name         = COALESCE(sqlc.narg('name'), name),
    username     = COALESCE(sqlc.narg('username'), username),
    password_enc = COALESCE(sqlc.narg('password_enc'), password_enc),
    updated_at   = now()
WHERE id = @id
RETURNING *;

-- name: DeleteRegistry :execrows
DELETE FROM registries WHERE id = @id;
