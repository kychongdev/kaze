-- name: CreateRole :one
INSERT INTO roles (id, name, description, is_starter)
VALUES (@id, @name, @description, @is_starter)
RETURNING *;

-- name: GetRole :one
SELECT * FROM roles WHERE id = @id;

-- name: ListRoles :many
SELECT * FROM roles ORDER BY name;

-- name: UpdateRole :one
UPDATE roles
SET name        = COALESCE(sqlc.narg('name'), name),
    description = COALESCE(sqlc.narg('description'), description),
    updated_at  = now()
WHERE id = @id
RETURNING *;

-- name: DeleteRole :execrows
DELETE FROM roles WHERE id = @id;

-- name: CountRolesByIDs :one
SELECT count(*) FROM roles WHERE id = ANY (@ids::uuid[]);

-- name: ListRolePermissions :many
SELECT permission FROM role_permissions WHERE role_id = @role_id ORDER BY permission;

-- name: ListAllRolePermissions :many
SELECT role_id, permission FROM role_permissions ORDER BY role_id, permission;

-- name: DeleteRolePermissions :exec
DELETE FROM role_permissions WHERE role_id = @role_id;

-- name: AddRolePermissions :exec
INSERT INTO role_permissions (role_id, permission)
SELECT @role_id, unnest(@permissions::text[])
ON CONFLICT DO NOTHING;
