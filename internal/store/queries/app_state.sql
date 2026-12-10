-- name: ClaimAppState :execrows
-- Records that a one-time job is being done. It affects one row for the first
-- caller and none for everyone after, so the job runs once even when two
-- servers start at the same moment.
INSERT INTO app_state (key, value) VALUES (@key, @value)
ON CONFLICT (key) DO NOTHING;

-- name: GetAppState :one
SELECT value FROM app_state WHERE key = @key;

-- name: SetAppState :exec
INSERT INTO app_state (key, value) VALUES (@key, @value)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;

-- name: DeleteAppState :exec
DELETE FROM app_state WHERE key = @key;
