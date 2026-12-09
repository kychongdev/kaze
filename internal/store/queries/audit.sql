-- name: InsertAudit :exec
INSERT INTO audit_log (user_id, user_email, ip, action, group_id, server_id, target, detail, result)
VALUES (@user_id, @user_email, @ip, @action, @group_id, @server_id, @target, @detail, @result);

-- name: ListAudit :many
-- Newest first. Entries without a group (logins, user and role management) are
-- returned only when include_global is set. Entries with a group are returned
-- when all_groups is set or the group is listed.
SELECT * FROM audit_log
WHERE ((group_id IS NULL AND @include_global::boolean)
       OR (group_id IS NOT NULL AND (@all_groups::boolean OR group_id = ANY (@group_ids::uuid[]))))
  AND (sqlc.narg('user_id')::uuid IS NULL OR user_id = sqlc.narg('user_id')::uuid)
  AND (sqlc.narg('action')::text IS NULL OR action = sqlc.narg('action')::text)
  AND (sqlc.narg('action_prefix')::text IS NULL OR starts_with(action, sqlc.narg('action_prefix')::text))
  AND (sqlc.narg('from_at')::timestamptz IS NULL OR at >= sqlc.narg('from_at')::timestamptz)
  AND (sqlc.narg('to_at')::timestamptz IS NULL OR at < sqlc.narg('to_at')::timestamptz)
  AND (sqlc.narg('before_id')::bigint IS NULL OR id < sqlc.narg('before_id')::bigint)
ORDER BY id DESC
LIMIT @max_rows;
