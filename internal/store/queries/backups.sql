-- name: CreateBackupDestination :one
INSERT INTO backup_destinations (
    id, group_id, name, endpoint, secure, region, bucket, prefix,
    access_key, secret_key, identity, recipient, created_by
) VALUES (
    @id, @group_id, @name, @endpoint, @secure, @region, @bucket, @prefix,
    @access_key, @secret_key, @identity, @recipient, @created_by
)
RETURNING *;

-- name: GetBackupDestination :one
SELECT * FROM backup_destinations WHERE id = @id;

-- name: ListBackupDestinations :many
SELECT * FROM backup_destinations
WHERE (@all_groups::boolean OR group_id = ANY (@group_ids::uuid[]))
ORDER BY name, id;

-- name: UpdateBackupDestination :one
-- The identity never changes: the backups already made need it.
UPDATE backup_destinations
SET name       = @name,
    endpoint   = @endpoint,
    secure     = @secure,
    region     = @region,
    bucket     = @bucket,
    prefix     = @prefix,
    access_key = @access_key,
    secret_key = @secret_key,
    updated_at = now()
WHERE id = @id
RETURNING *;

-- name: DeleteBackupDestination :execrows
DELETE FROM backup_destinations WHERE id = @id;

-- name: CountPlansOfDestination :one
SELECT count(*) FROM backup_plans WHERE destination_id = @destination_id;

-- name: CreateBackupPlan :one
INSERT INTO backup_plans (
    id, name, server_id, destination_id, project, volumes, mode,
    command_container, command, frequency, weekday, minute_of_day,
    keep_daily, keep_weekly, keep_monthly, is_enabled, next_run_at, created_by
) VALUES (
    @id, @name, @server_id, @destination_id, @project, @volumes, @mode,
    @command_container, @command, @frequency, @weekday, @minute_of_day,
    @keep_daily, @keep_weekly, @keep_monthly, @is_enabled, @next_run_at, @created_by
)
RETURNING *;

-- name: GetBackupPlan :one
SELECT sqlc.embed(p), s.group_id, s.name AS server_name
FROM backup_plans p
JOIN servers s ON s.id = p.server_id
WHERE p.id = @id;

-- name: ListBackupPlans :many
SELECT sqlc.embed(p), s.group_id, s.name AS server_name
FROM backup_plans p
JOIN servers s ON s.id = p.server_id
WHERE (@all_groups::boolean OR s.group_id = ANY (@group_ids::uuid[]))
ORDER BY p.name, p.id;

-- name: UpdateBackupPlan :one
UPDATE backup_plans
SET name              = @name,
    server_id         = @server_id,
    destination_id    = @destination_id,
    project           = @project,
    volumes           = @volumes,
    mode              = @mode,
    command_container = @command_container,
    command           = @command,
    frequency         = @frequency,
    weekday           = @weekday,
    minute_of_day     = @minute_of_day,
    keep_daily        = @keep_daily,
    keep_weekly       = @keep_weekly,
    keep_monthly      = @keep_monthly,
    is_enabled        = @is_enabled,
    next_run_at       = @next_run_at,
    updated_at        = now()
WHERE id = @id
RETURNING *;

-- name: DeleteBackupPlan :execrows
DELETE FROM backup_plans WHERE id = @id;

-- name: ListDueBackupPlans :many
SELECT * FROM backup_plans
WHERE is_enabled AND next_run_at <= @now
ORDER BY next_run_at, id;

-- name: SetBackupPlanNextRun :exec
UPDATE backup_plans SET next_run_at = @next_run_at WHERE id = @id;

-- name: ListBackupPlanChannels :many
SELECT plan_id, channel_id FROM backup_plan_channels;

-- name: ListChannelsOfBackupPlan :many
SELECT channel_id FROM backup_plan_channels WHERE plan_id = @plan_id;

-- name: ClearBackupPlanChannels :exec
DELETE FROM backup_plan_channels WHERE plan_id = @plan_id;

-- name: AddBackupPlanChannels :exec
INSERT INTO backup_plan_channels (plan_id, channel_id)
SELECT @plan_id, unnest(@channel_ids::uuid[]);

-- name: QueueBackupRun :one
-- Adds a waiting run, unless the plan already waits.
INSERT INTO backup_runs (id, plan_id, plan_name, server_id, server_name, group_id, trigger, user_id)
VALUES (@id, @plan_id, @plan_name, @server_id, @server_name, @group_id, @trigger, @user_id)
ON CONFLICT (plan_id) WHERE started_at IS NULL DO NOTHING
RETURNING *;

-- name: ListWaitingBackupRuns :many
SELECT * FROM backup_runs WHERE started_at IS NULL ORDER BY requested_at, id;

-- name: StartBackupRun :one
-- Takes a waiting run. Nothing comes back when it was taken or dropped.
UPDATE backup_runs SET started_at = now()
WHERE id = @id AND started_at IS NULL
RETURNING *;

-- name: FinishBackupRun :exec
UPDATE backup_runs
SET ended_at = now(),
    size     = @size,
    failures = @failures,
    error    = @error
WHERE id = @id;

-- name: DeleteWaitingBackupRun :exec
DELETE FROM backup_runs WHERE id = @id AND started_at IS NULL;

-- name: DeleteWaitingBackupRunsOfPlan :exec
DELETE FROM backup_runs WHERE plan_id = @plan_id AND started_at IS NULL;

-- name: EndInterruptedBackupRuns :execrows
UPDATE backup_runs
SET ended_at = now(),
    error    = @error
WHERE started_at IS NOT NULL AND ended_at IS NULL;

-- name: ListBackupRuns :many
-- Newest first. Runs of servers or groups that were deleted are shown to
-- everyone who may see every group.
SELECT * FROM backup_runs
WHERE (@all_groups::boolean OR group_id = ANY (@group_ids::uuid[]))
  AND (sqlc.narg('plan_id')::uuid IS NULL OR plan_id = sqlc.narg('plan_id')::uuid)
  AND (sqlc.narg('before_requested_at')::timestamptz IS NULL
       OR (requested_at, id) < (sqlc.narg('before_requested_at')::timestamptz, sqlc.narg('before_id')::uuid))
ORDER BY requested_at DESC, id DESC
LIMIT @max_rows;

-- name: GetBackupRun :one
SELECT * FROM backup_runs WHERE id = @id;

-- name: DeleteOldBackupRuns :execrows
DELETE FROM backup_runs WHERE requested_at < @before AND started_at IS NOT NULL;

-- name: AddBackup :one
INSERT INTO backups (
    id, destination_id, plan_id, run_id, server_id, server_name, group_id,
    volume, object_key, size
) VALUES (
    @id, @destination_id, @plan_id, @run_id, @server_id, @server_name, @group_id,
    @volume, @object_key, @size
)
RETURNING *;

-- name: GetBackup :one
SELECT * FROM backups WHERE id = @id;

-- name: ListBackups :many
-- Newest first.
SELECT * FROM backups
WHERE (@all_groups::boolean OR group_id = ANY (@group_ids::uuid[]))
  AND (sqlc.narg('plan_id')::uuid IS NULL OR plan_id = sqlc.narg('plan_id')::uuid)
  AND (sqlc.narg('server_id')::uuid IS NULL OR server_id = sqlc.narg('server_id')::uuid)
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::uuid))
ORDER BY created_at DESC, id DESC
LIMIT @max_rows;

-- name: ListBackupsOfPlanVolume :many
-- Every backup of one volume of a plan, newest first, for retention.
SELECT * FROM backups
WHERE plan_id = @plan_id AND volume = @volume
ORDER BY created_at DESC, id DESC;

-- name: ListVolumesOfPlanBackups :many
SELECT DISTINCT volume FROM backups WHERE plan_id = @plan_id ORDER BY volume;

-- name: DeleteBackup :exec
DELETE FROM backups WHERE id = @id;

-- name: StartBackupRestore :one
INSERT INTO backup_restores (
    id, backup_id, from_volume, from_server, server_id, server_name, group_id,
    volume, overwrite, user_id
) VALUES (
    @id, @backup_id, @from_volume, @from_server, @server_id, @server_name, @group_id,
    @volume, @overwrite, @user_id
)
RETURNING *;

-- name: FinishBackupRestore :one
UPDATE backup_restores
SET ended_at = now(),
    size     = @size,
    error    = @error
WHERE id = @id
RETURNING *;

-- name: EndInterruptedBackupRestores :execrows
UPDATE backup_restores
SET ended_at = now(),
    error    = @error
WHERE ended_at IS NULL;

-- name: GetBackupRestore :one
SELECT * FROM backup_restores WHERE id = @id;

-- name: ListBackupRestores :many
-- Newest first.
SELECT * FROM backup_restores
WHERE (@all_groups::boolean OR group_id = ANY (@group_ids::uuid[]))
ORDER BY started_at DESC, id DESC
LIMIT @max_rows;

-- name: CountRunningRestoresOfVolume :one
SELECT count(*) FROM backup_restores
WHERE server_id = @server_id AND volume = @volume AND ended_at IS NULL;

-- name: DeleteOldBackupRestores :execrows
DELETE FROM backup_restores WHERE started_at < @before AND ended_at IS NOT NULL;
