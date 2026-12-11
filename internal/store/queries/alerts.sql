-- name: CreateAlertChannel :one
INSERT INTO alert_channels (id, name, kind, config_enc, target, created_by)
VALUES (@id, @name, @kind, @config_enc, @target, @created_by)
RETURNING *;

-- name: GetAlertChannel :one
SELECT * FROM alert_channels WHERE id = @id;

-- name: ListAlertChannels :many
SELECT * FROM alert_channels ORDER BY name;

-- name: ListAlertChannelsByIDs :many
SELECT * FROM alert_channels WHERE id = ANY (@ids::uuid[]) ORDER BY name;

-- name: UpdateAlertChannel :one
UPDATE alert_channels
SET name       = @name,
    config_enc = @config_enc,
    target     = @target,
    updated_at = now()
WHERE id = @id
RETURNING *;

-- name: DeleteAlertChannel :execrows
DELETE FROM alert_channels WHERE id = @id;

-- name: CountAlertChannels :one
SELECT count(*) FROM alert_channels WHERE id = ANY (@ids::uuid[]);

-- name: CreateAlertRule :one
INSERT INTO alert_rules (id, name, kind, threshold_pct, threshold_days, threshold_count, duration_seconds,
                         server_id, check_id, group_id, container_name, project, is_enabled, created_by)
VALUES (@id, @name, @kind, @threshold_pct, @threshold_days, @threshold_count, @duration_seconds,
        @server_id, @check_id, @group_id, @container_name, @project, @is_enabled, @created_by)
RETURNING *;

-- name: GetAlertRule :one
SELECT * FROM alert_rules WHERE id = @id;

-- name: LockAlertRule :one
SELECT * FROM alert_rules WHERE id = @id FOR UPDATE;

-- name: ListAlertRules :many
SELECT * FROM alert_rules ORDER BY name, id;

-- name: UpdateAlertRule :one
UPDATE alert_rules
SET name             = @name,
    threshold_pct    = @threshold_pct,
    threshold_days   = @threshold_days,
    threshold_count  = @threshold_count,
    duration_seconds = @duration_seconds,
    server_id        = @server_id,
    check_id         = @check_id,
    group_id         = @group_id,
    container_name   = @container_name,
    project          = @project,
    is_enabled       = @is_enabled,
    updated_at       = now()
WHERE id = @id
RETURNING *;

-- name: DeleteAlertRule :execrows
DELETE FROM alert_rules WHERE id = @id;

-- name: ListAlertRuleChannels :many
SELECT rule_id, channel_id FROM alert_rule_channels;

-- name: ListChannelsOfRule :many
SELECT channel_id FROM alert_rule_channels WHERE rule_id = @rule_id;

-- name: ClearAlertRuleChannels :exec
DELETE FROM alert_rule_channels WHERE rule_id = @rule_id;

-- name: AddAlertRuleChannels :exec
INSERT INTO alert_rule_channels (rule_id, channel_id)
SELECT @rule_id, unnest(@channel_ids::uuid[]);

-- name: OpenAlertEvent :one
INSERT INTO alert_events (id, rule_id, rule_name, kind, server_id, server_name, group_id, message, started_at)
VALUES (@id, @rule_id, @rule_name, @kind, @server_id, @server_name, @group_id, @message, @started_at)
ON CONFLICT (rule_id, server_id) WHERE resolved_at IS NULL AND container_name IS NULL DO NOTHING
RETURNING *;

-- name: OpenContainerAlertEvent :one
INSERT INTO alert_events (id, rule_id, rule_name, kind, server_id, server_name, container_name, group_id, message, started_at)
VALUES (@id, @rule_id, @rule_name, @kind, @server_id, @server_name, @container_name, @group_id, @message, @started_at)
ON CONFLICT (rule_id, server_id, container_name) WHERE resolved_at IS NULL AND container_name IS NOT NULL DO NOTHING
RETURNING *;

-- name: OpenCheckAlertEvent :one
INSERT INTO alert_events (id, rule_id, rule_name, kind, check_id, check_name, group_id, message, started_at)
VALUES (@id, @rule_id, @rule_name, @kind, @check_id, @check_name, @group_id, @message, @started_at)
ON CONFLICT (rule_id, check_id) WHERE resolved_at IS NULL AND check_id IS NOT NULL DO NOTHING
RETURNING *;

-- name: ResolveAlertEvent :one
UPDATE alert_events
SET resolved_at = @resolved_at,
    resolution  = @resolution
WHERE id = @id AND resolved_at IS NULL
RETURNING *;

-- name: ResolveOpenAlertEventsOfRule :execrows
UPDATE alert_events
SET resolved_at = now(),
    resolution  = 'rule_changed'
WHERE rule_id = @rule_id AND resolved_at IS NULL;

-- name: SetAlertEventDeliveryError :exec
UPDATE alert_events SET delivery_error = @delivery_error WHERE id = @id;

-- name: GetAlertEvent :one
SELECT * FROM alert_events WHERE id = @id;

-- name: ListOpenAlertEvents :many
SELECT * FROM alert_events WHERE resolved_at IS NULL;

-- name: ListAlertEvents :many
-- Newest first. Events of servers that were deleted, and of groups that
-- were deleted, are shown to everyone who may see every group.
SELECT * FROM alert_events
WHERE (@all_groups::boolean OR group_id = ANY (@group_ids::uuid[]))
  AND (NOT @only_open::boolean OR resolved_at IS NULL)
  AND (sqlc.narg('before_started_at')::timestamptz IS NULL
       OR (started_at, id) < (sqlc.narg('before_started_at')::timestamptz, sqlc.narg('before_id')::uuid))
ORDER BY started_at DESC, id DESC
LIMIT @max_rows;

-- name: DeleteOldAlertEvents :execrows
DELETE FROM alert_events WHERE resolved_at < @before;

-- name: SetAlertFiringNotified :exec
UPDATE alert_events SET firing_notified_at = now()
WHERE id = @id AND firing_notified_at IS NULL;

-- name: SetAlertRecoveryNotified :exec
UPDATE alert_events SET recovery_notified_at = now()
WHERE id = @id AND recovery_notified_at IS NULL;

-- name: ListUnnotifiedAlertEvents :many
-- Events whose notifications Kaze had not finished when it stopped. An
-- event ended because its rule changed never sends a recovery, and its
-- firing is no longer news.
SELECT * FROM alert_events
WHERE (firing_notified_at IS NULL AND resolved_at IS NULL)
   OR (resolution = 'recovered' AND recovery_notified_at IS NULL)
ORDER BY started_at, id;

-- name: ListAlertExclusions :many
SELECT * FROM alert_exclusions ORDER BY server_id, container_name, project;

-- name: ListAlertExclusionsOfServer :many
SELECT * FROM alert_exclusions WHERE server_id = @server_id ORDER BY container_name, project;

-- name: CreateAlertExclusion :one
INSERT INTO alert_exclusions (id, server_id, container_name, project, created_by)
VALUES (@id, @server_id, @container_name, @project, @created_by)
ON CONFLICT (server_id, container_name, project) DO NOTHING
RETURNING *;

-- name: DeleteAlertExclusion :one
DELETE FROM alert_exclusions
WHERE server_id = @server_id
  AND container_name IS NOT DISTINCT FROM sqlc.narg('container_name')
  AND project IS NOT DISTINCT FROM sqlc.narg('project')
RETURNING *;
