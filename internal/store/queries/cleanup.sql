-- name: CreateCleanupPlan :one
INSERT INTO cleanup_plans (
    id, name, server_id, group_id, frequency, weekday, minute_of_day,
    container_days, image_days, all_images, build_cache_days, networks,
    is_enabled, next_run_at, created_by
) VALUES (
    @id, @name, @server_id, @group_id, @frequency, @weekday, @minute_of_day,
    @container_days, @image_days, @all_images, @build_cache_days, @networks,
    @is_enabled, @next_run_at, @created_by
)
RETURNING *;

-- name: GetCleanupPlan :one
SELECT * FROM cleanup_plans WHERE id = @id;

-- name: ListCleanupPlans :many
SELECT * FROM cleanup_plans ORDER BY name, id;

-- name: UpdateCleanupPlan :one
UPDATE cleanup_plans
SET name             = @name,
    server_id        = @server_id,
    group_id         = @group_id,
    frequency        = @frequency,
    weekday          = @weekday,
    minute_of_day    = @minute_of_day,
    container_days   = @container_days,
    image_days       = @image_days,
    all_images       = @all_images,
    build_cache_days = @build_cache_days,
    networks         = @networks,
    is_enabled       = @is_enabled,
    next_run_at      = @next_run_at,
    updated_at       = now()
WHERE id = @id AND updated_at = @read_updated_at
RETURNING *;

-- name: DeleteCleanupPlan :execrows
DELETE FROM cleanup_plans WHERE id = @id;

-- name: ListDueCleanupPlans :many
SELECT * FROM cleanup_plans
WHERE is_enabled AND next_run_at <= @now
ORDER BY next_run_at, id;

-- name: SetCleanupPlanNextRun :exec
UPDATE cleanup_plans SET next_run_at = @next_run_at WHERE id = @id;

-- name: ListCleanupPlanChannels :many
SELECT plan_id, channel_id FROM cleanup_plan_channels;

-- name: ListChannelsOfCleanupPlan :many
SELECT channel_id FROM cleanup_plan_channels WHERE plan_id = @plan_id;

-- name: ClearCleanupPlanChannels :exec
DELETE FROM cleanup_plan_channels WHERE plan_id = @plan_id;

-- name: AddCleanupPlanChannels :exec
INSERT INTO cleanup_plan_channels (plan_id, channel_id)
SELECT @plan_id, unnest(@channel_ids::uuid[]);

-- name: QueueCleanupRun :one
-- Adds a waiting run, unless the plan already waits for the server.
INSERT INTO cleanup_runs (id, plan_id, plan_name, server_id, server_name, group_id, trigger, user_id)
VALUES (@id, @plan_id, @plan_name, @server_id, @server_name, @group_id, @trigger, @user_id)
ON CONFLICT (plan_id, server_id) WHERE started_at IS NULL DO NOTHING
RETURNING *;

-- name: ListWaitingCleanupRuns :many
SELECT * FROM cleanup_runs WHERE started_at IS NULL ORDER BY requested_at, id;

-- name: StartCleanupRun :one
-- Takes a waiting run. Nothing comes back when it was taken or dropped.
UPDATE cleanup_runs SET started_at = now()
WHERE id = @id AND started_at IS NULL
RETURNING *;

-- name: FinishCleanupRun :exec
UPDATE cleanup_runs
SET ended_at        = now(),
    removed         = @removed,
    space_reclaimed = @space_reclaimed,
    failures        = @failures,
    error           = @error
WHERE id = @id;

-- name: DeleteWaitingCleanupRun :exec
DELETE FROM cleanup_runs WHERE id = @id AND started_at IS NULL;

-- name: DeleteWaitingCleanupRunsOfPlan :exec
DELETE FROM cleanup_runs WHERE plan_id = @plan_id AND started_at IS NULL;

-- name: EndInterruptedCleanupRuns :execrows
UPDATE cleanup_runs
SET ended_at = now(),
    error    = @error
WHERE started_at IS NOT NULL AND ended_at IS NULL;

-- name: ListCleanupRuns :many
-- Newest first. Runs of servers or groups that were deleted are shown to
-- everyone who may see every group.
SELECT * FROM cleanup_runs
WHERE (@all_groups::boolean OR group_id = ANY (@group_ids::uuid[]))
  AND (sqlc.narg('plan_id')::uuid IS NULL OR plan_id = sqlc.narg('plan_id')::uuid)
  AND (sqlc.narg('before_requested_at')::timestamptz IS NULL
       OR (requested_at, id) < (sqlc.narg('before_requested_at')::timestamptz, sqlc.narg('before_id')::uuid))
ORDER BY requested_at DESC, id DESC
LIMIT @max_rows;

-- name: GetCleanupRun :one
SELECT * FROM cleanup_runs WHERE id = @id;

-- name: DeleteOldCleanupRuns :execrows
DELETE FROM cleanup_runs WHERE requested_at < @before AND started_at IS NOT NULL;

-- name: CancelWaitingCleanupRun :execrows
DELETE FROM cleanup_runs WHERE id = @id AND started_at IS NULL;
