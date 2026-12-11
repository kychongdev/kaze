-- name: CreateUptimeCheck :one
INSERT INTO uptime_checks (
    id, group_id, name, kind, url, method, status_min, status_max, must_contain,
    host, port, timeout_seconds, interval_seconds, failures_to_down, is_enabled, created_by
) VALUES (
    @id, @group_id, @name, @kind, @url, @method, @status_min, @status_max, @must_contain,
    @host, @port, @timeout_seconds, @interval_seconds, @failures_to_down, @is_enabled, @created_by
)
RETURNING *;

-- name: GetUptimeCheck :one
SELECT * FROM uptime_checks WHERE id = @id;

-- name: ListUptimeChecks :many
SELECT * FROM uptime_checks ORDER BY name, id;

-- name: ListEnabledUptimeChecks :many
SELECT * FROM uptime_checks WHERE is_enabled ORDER BY id;

-- name: RenameUptimeCheck :one
-- Changes only the name and group: what the checks found still holds.
-- Nothing comes back when the check changed since it was read.
UPDATE uptime_checks
SET group_id   = @group_id,
    name       = @name,
    updated_at = now()
WHERE id = @id AND updated_at = @read_updated_at
RETURNING *;

-- name: UpdateUptimeCheck :one
-- What the checks found is forgotten: it was about the old settings.
-- Nothing comes back when the check changed since it was read.
UPDATE uptime_checks
SET group_id         = @group_id,
    name             = @name,
    url              = @url,
    method           = @method,
    status_min       = @status_min,
    status_max       = @status_max,
    must_contain     = @must_contain,
    host             = @host,
    port             = @port,
    timeout_seconds  = @timeout_seconds,
    interval_seconds = @interval_seconds,
    failures_to_down = @failures_to_down,
    is_enabled       = @is_enabled,
    state            = NULL,
    state_since      = NULL,
    last_error       = NULL,
    cert_expires_at  = NULL,
    updated_at       = now()
WHERE id = @id AND updated_at = @read_updated_at
RETURNING *;

-- name: DeleteUptimeCheck :execrows
DELETE FROM uptime_checks WHERE id = @id;

-- name: SetUptimeCheckFound :execrows
-- Records what a call found. A check that was changed since the call
-- started keeps its new, empty state.
UPDATE uptime_checks
SET state           = @state,
    state_since     = CASE WHEN state IS DISTINCT FROM @state THEN @at ELSE state_since END,
    last_error      = coalesce(sqlc.narg('last_error'), last_error),
    cert_expires_at = coalesce(sqlc.narg('cert_expires_at'), cert_expires_at)
WHERE id = @id AND updated_at = @updated_at;

-- name: InsertUptimeResult :exec
INSERT INTO uptime_results (check_id, at, is_up, response_ms, status_code, error)
VALUES (@check_id, @at, @is_up, @response_ms, @status_code, @error)
ON CONFLICT DO NOTHING;

-- name: OpenUptimeOutage :exec
INSERT INTO uptime_outages (id, check_id, started_at, error)
VALUES (@id, @check_id, @started_at, @error)
ON CONFLICT (check_id) WHERE ended_at IS NULL DO NOTHING;

-- name: EndUptimeOutage :exec
UPDATE uptime_outages SET ended_at = @ended_at
WHERE check_id = @check_id AND ended_at IS NULL;

-- name: ListUptimeOutages :many
SELECT * FROM uptime_outages
WHERE check_id = @check_id
ORDER BY started_at DESC
LIMIT @max_rows;

-- name: ListUptimeFailures :many
SELECT * FROM uptime_results
WHERE check_id = @check_id AND NOT is_up
ORDER BY at DESC
LIMIT @max_rows;

-- name: ListUptimeResults :many
SELECT * FROM uptime_results
WHERE check_id = @check_id AND at >= @since
ORDER BY at;

-- name: ListUptimeHours :many
SELECT * FROM uptime_results_1h
WHERE check_id = @check_id AND at >= @since
ORDER BY at;

-- name: ListUptimeRecentStats :many
-- The calls since a time, per check: the hours that are not summed whole
-- yet. With check_id, of that check only.
SELECT check_id,
       count(*)::integer                         AS calls,
       count(*) FILTER (WHERE is_up)::integer    AS ups,
       count(response_ms)::integer               AS answered,
       coalesce(sum(response_ms), 0)::bigint     AS response_ms_sum
FROM uptime_results
WHERE at >= @since
  AND (sqlc.narg('check_id')::uuid IS NULL OR check_id = sqlc.narg('check_id')::uuid)
GROUP BY check_id;

-- name: ListUptimeHourStats :many
-- The hourly sums from since until before, per check. The response time is
-- each hour's average weighed by its calls. With check_id, of that check
-- only.
SELECT check_id,
       sum(calls)::integer                                                    AS calls,
       sum(ups)::integer                                                      AS ups,
       coalesce(sum(calls) FILTER (WHERE response_ms_avg IS NOT NULL), 0)::integer AS answered,
       coalesce(sum(response_ms_avg::bigint * calls), 0)::bigint              AS response_ms_sum
FROM uptime_results_1h
WHERE at >= @since AND at < @before
  AND (sqlc.narg('check_id')::uuid IS NULL OR check_id = sqlc.narg('check_id')::uuid)
GROUP BY check_id;

-- name: ListLatestUptimeResults :many
-- The newest calls of each check, at most ten each, newest first, read by
-- the primary key. Of a check without a state, only the calls since it
-- was last changed: the older ones were about other settings. With
-- check_id, of that check only.
SELECT latest.check_id, latest.at, latest.is_up, latest.response_ms, latest.status_code, latest.error
FROM uptime_checks c
CROSS JOIN LATERAL (
    SELECT r.check_id, r.at, r.is_up, r.response_ms, r.status_code, r.error
    FROM uptime_results r
    WHERE r.check_id = c.id AND (c.state IS NOT NULL OR r.at >= c.updated_at)
    ORDER BY r.at DESC
    LIMIT 10
) latest
WHERE sqlc.narg('check_id')::uuid IS NULL OR c.id = sqlc.narg('check_id')::uuid
ORDER BY latest.check_id, latest.at DESC;

-- name: RollUpUptimeResults :exec
INSERT INTO uptime_results_1h (check_id, at, calls, ups, response_ms_avg, response_ms_max)
SELECT r.check_id,
       date_trunc('hour', r.at, 'UTC'),
       count(*),
       count(*) FILTER (WHERE r.is_up),
       avg(r.response_ms)::integer,
       max(r.response_ms)
FROM uptime_results r
WHERE r.at >= @since
GROUP BY r.check_id, date_trunc('hour', r.at, 'UTC')
ON CONFLICT (check_id, at) DO UPDATE
SET calls           = excluded.calls,
    ups             = excluded.ups,
    response_ms_avg = excluded.response_ms_avg,
    response_ms_max = excluded.response_ms_max;

-- name: DeleteOldUptimeResults :execrows
DELETE FROM uptime_results WHERE at < @before;

-- name: DeleteOldUptimeHours :execrows
DELETE FROM uptime_results_1h WHERE at < @before;

-- name: DeleteOldUptimeOutages :execrows
DELETE FROM uptime_outages WHERE ended_at < @before;

-- name: ListUptimeChecksForAlerts :many
-- What the alert rules judge: the checks that run, and what they found.
SELECT id, group_id, name, state, last_error, cert_expires_at, kind, url
FROM uptime_checks
WHERE is_enabled;
