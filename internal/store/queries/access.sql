-- name: ListRoleAssignmentsForUser :many
SELECT role_id, group_id FROM role_assignments WHERE user_id = @user_id ORDER BY created_at, id;

-- name: ListUserPermissions :many
SELECT permission, group_id FROM user_permissions WHERE user_id = @user_id ORDER BY permission, id;

-- name: DeleteRoleAssignmentsForUser :exec
DELETE FROM role_assignments WHERE user_id = @user_id;

-- name: DeleteUserPermissionsForUser :exec
DELETE FROM user_permissions WHERE user_id = @user_id;

-- name: InsertRoleAssignment :exec
INSERT INTO role_assignments (id, user_id, role_id, group_id)
VALUES (@id, @user_id, @role_id, @group_id)
ON CONFLICT DO NOTHING;

-- name: InsertUserPermission :exec
INSERT INTO user_permissions (id, user_id, permission, group_id)
VALUES (@id, @user_id, @permission, @group_id)
ON CONFLICT DO NOTHING;

-- name: HasPermission :one
-- True when the user holds the permission for the given group, through a role or
-- directly. A grant with a NULL group applies to every group.
SELECT EXISTS (
    SELECT 1
    FROM role_assignments ra
    JOIN role_permissions rp ON rp.role_id = ra.role_id
    WHERE ra.user_id = @user_id
      AND rp.permission = @permission
      AND (ra.group_id IS NULL OR ra.group_id = sqlc.narg('group_id')::uuid)
    UNION ALL
    SELECT 1
    FROM user_permissions up
    WHERE up.user_id = @user_id
      AND up.permission = @permission
      AND (up.group_id IS NULL OR up.group_id = sqlc.narg('group_id')::uuid)
) AS allowed;

-- name: ListEffectivePermissions :many
-- Every (group, permission) pair the user holds. A NULL group means all groups.
SELECT ra.group_id, rp.permission
FROM role_assignments ra
JOIN role_permissions rp ON rp.role_id = ra.role_id
WHERE ra.user_id = @user_id
UNION
SELECT up.group_id, up.permission
FROM user_permissions up
WHERE up.user_id = @user_id;
