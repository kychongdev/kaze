-- name: CreateGroup :one
INSERT INTO server_groups (id, name, description)
VALUES (@id, @name, @description)
RETURNING *;

-- name: GetGroup :one
SELECT * FROM server_groups WHERE id = @id;

-- name: ListGroups :many
SELECT * FROM server_groups ORDER BY name;

-- name: UpdateGroup :one
UPDATE server_groups
SET name        = COALESCE(sqlc.narg('name'), name),
    description = COALESCE(sqlc.narg('description'), description),
    updated_at  = now()
WHERE id = @id
RETURNING *;

-- name: DeleteGroup :execrows
DELETE FROM server_groups WHERE id = @id;

-- name: CountGroupsByIDs :one
SELECT count(*) FROM server_groups WHERE id = ANY (@ids::uuid[]);
