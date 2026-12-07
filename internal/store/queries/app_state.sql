-- name: ClaimAppState :execrows
-- Records that a one-time job is being done. It affects one row for the first
-- caller and none for everyone after, so the job runs once even when two
-- servers start at the same moment.
INSERT INTO app_state (key, value) VALUES (@key, @value)
ON CONFLICT (key) DO NOTHING;
