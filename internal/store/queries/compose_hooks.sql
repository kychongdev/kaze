-- name: CreateComposeHook :one
INSERT INTO compose_hooks (id, project_id, name, secret_hash, is_enabled, created_by)
VALUES (@id, @project_id, @name, @secret_hash, @is_enabled, @created_by)
RETURNING *;

-- name: ListComposeHooks :many
-- The hooks of a project, by name.
SELECT * FROM compose_hooks WHERE project_id = @project_id ORDER BY name;

-- name: GetComposeHook :one
SELECT * FROM compose_hooks WHERE id = @id AND project_id = @project_id;

-- name: GetComposeHookBySecret :one
-- The hook a call is for, with what the call needs of its project and
-- server.
SELECT
    sqlc.embed(compose_hooks),
    projects.name AS project_name,
    projects.server_id,
    servers.group_id
FROM compose_hooks
JOIN projects ON projects.id = compose_hooks.project_id
JOIN servers ON servers.id = projects.server_id
WHERE compose_hooks.secret_hash = @secret_hash;

-- name: UpdateComposeHook :one
UPDATE compose_hooks
SET name = @name, is_enabled = @is_enabled, updated_at = now()
WHERE id = @id AND project_id = @project_id
RETURNING *;

-- name: SetComposeHookSecret :one
UPDATE compose_hooks
SET secret_hash = @secret_hash, updated_at = now()
WHERE id = @id AND project_id = @project_id
RETURNING *;

-- name: DeleteComposeHook :execrows
DELETE FROM compose_hooks WHERE id = @id AND project_id = @project_id;

-- name: ListComposeHookChannels :many
-- The channels of every hook of a project, by name.
SELECT compose_hook_channels.hook_id, alert_channels.id, alert_channels.name
FROM compose_hook_channels
JOIN compose_hooks ON compose_hooks.id = compose_hook_channels.hook_id
JOIN alert_channels ON alert_channels.id = compose_hook_channels.channel_id
WHERE compose_hooks.project_id = @project_id
ORDER BY alert_channels.name;

-- name: ListChannelIDsOfComposeHook :many
SELECT channel_id FROM compose_hook_channels WHERE hook_id = @hook_id;

-- name: CountAlertChannelsByIDs :one
SELECT count(*) FROM alert_channels WHERE id = ANY(@ids::uuid[]);

-- name: ClearComposeHookChannels :exec
DELETE FROM compose_hook_channels WHERE hook_id = @hook_id;

-- name: AddComposeHookChannels :exec
INSERT INTO compose_hook_channels (hook_id, channel_id)
SELECT @hook_id, channel_id FROM unnest(@channel_ids::uuid[]) AS channel_id
ON CONFLICT DO NOTHING;

-- name: QueueComposeRun :one
-- A run of a hook that waits for its turn. When a run of the project waits
-- already, nothing is added and that run is returned: ten calls during a
-- run give one more run, not ten. A run added at the same moment by
-- another call may not be seen; then no row comes back, and the caller
-- asks again.
WITH added AS (
    INSERT INTO compose_runs (id, project_id, action, hook_id, hook_name)
    VALUES (@id, @project_id, 'hook_deploy', @hook_id, @hook_name)
    ON CONFLICT (project_id) WHERE started_at IS NULL DO NOTHING
    RETURNING compose_runs.id
)
SELECT added.id FROM added
UNION ALL
SELECT compose_runs.id FROM compose_runs
WHERE compose_runs.project_id = @project_id AND compose_runs.started_at IS NULL
LIMIT 1;

-- name: StartWaitingComposeRun :one
-- Starts the run of a project that waits, if there is one.
UPDATE compose_runs SET started_at = now()
WHERE project_id = @project_id AND started_at IS NULL
RETURNING *;

-- name: CreateComposeRun :one
-- A run from the dashboard, which starts at once.
INSERT INTO compose_runs (id, project_id, action, user_id, version_id, started_at)
VALUES (@id, @project_id, @action, @user_id, @version_id, now())
RETURNING *;

-- name: SetComposeRunVersion :exec
UPDATE compose_runs SET version_id = @version_id WHERE id = @id;

-- name: FinishComposeRun :exec
UPDATE compose_runs
SET ended_at = now(), exit_code = @exit_code, error = @error, output = @output, is_truncated = @is_truncated
WHERE id = @id;

-- name: EndInterruptedComposeRuns :execrows
-- Ends the runs that were running when Kaze stopped.
UPDATE compose_runs SET ended_at = now(), error = @error
WHERE started_at IS NOT NULL AND ended_at IS NULL;

-- name: EndLeftoverComposeRuns :execrows
-- Ends the runs of one project that still count as running. Only for a
-- caller that holds the project, and so knows that none of them is.
UPDATE compose_runs SET ended_at = now(), error = @error
WHERE project_id = @project_id AND started_at IS NOT NULL AND ended_at IS NULL;

-- name: ListProjectsWithWaitingRuns :many
SELECT project_id FROM compose_runs WHERE started_at IS NULL;

-- name: GetProjectForRun :one
-- What a run of a hook needs of its project and server.
SELECT sqlc.embed(projects), servers.group_id, servers.name AS server_name
FROM projects
JOIN servers ON servers.id = projects.server_id
WHERE projects.id = @id;

-- name: ListComposeRuns :many
-- The newest runs of a project, without their output.
SELECT
    compose_runs.id,
    compose_runs.action,
    compose_runs.hook_id,
    compose_runs.hook_name,
    compose_runs.user_id,
    users.email AS user_email,
    project_versions.version AS version,
    compose_runs.requested_at,
    compose_runs.started_at,
    compose_runs.ended_at,
    compose_runs.exit_code,
    compose_runs.error,
    compose_runs.is_truncated
FROM compose_runs
LEFT JOIN users ON users.id = compose_runs.user_id
LEFT JOIN project_versions ON project_versions.id = compose_runs.version_id
WHERE compose_runs.project_id = @project_id
ORDER BY compose_runs.requested_at DESC, compose_runs.id DESC
LIMIT @max_runs;

-- name: GetComposeRun :one
-- One run of a project, with its output.
SELECT
    compose_runs.id,
    compose_runs.action,
    compose_runs.hook_id,
    compose_runs.hook_name,
    compose_runs.user_id,
    users.email AS user_email,
    project_versions.version AS version,
    compose_runs.requested_at,
    compose_runs.started_at,
    compose_runs.ended_at,
    compose_runs.exit_code,
    compose_runs.error,
    compose_runs.is_truncated,
    compose_runs.output
FROM compose_runs
LEFT JOIN users ON users.id = compose_runs.user_id
LEFT JOIN project_versions ON project_versions.id = compose_runs.version_id
WHERE compose_runs.id = @id AND compose_runs.project_id = @project_id;

-- name: PruneComposeRuns :execrows
-- Deletes the runs that ended before @before.
DELETE FROM compose_runs WHERE ended_at IS NOT NULL AND requested_at < @before;
