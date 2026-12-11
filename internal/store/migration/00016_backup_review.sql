-- +goose Up

-- What a run asked the agent for: [{"volume": "db", "key": "..."}], and
-- the destination it wrote to. When a run ends without the agent's answer,
-- Kaze looks for these keys in the storage and records the backups that
-- are there: an object exists only once its upload completed. A run that
-- has not asked yet has [].
ALTER TABLE backup_runs
    ADD COLUMN planned        jsonb NOT NULL DEFAULT '[]',
    ADD COLUMN destination_id uuid  REFERENCES backup_destinations (id) ON DELETE SET NULL,
    -- Old backups that could not be deleted, in words, apart from the
    -- volumes that failed.
    ADD COLUMN retention_failures jsonb NOT NULL DEFAULT '[]';

-- Retention works per plan, server, destination and volume.
DROP INDEX backups_plan_volume_idx;
CREATE INDEX backups_plan_volume_idx ON backups (plan_id, server_id, destination_id, volume, created_at DESC)
    WHERE plan_id IS NOT NULL;

-- One restore at a time into a volume. Nothing runs while Kaze migrates,
-- so a restore without an end was cut short.
UPDATE backup_restores
SET ended_at = now(),
    error    = 'Kaze stopped during the restore. The volume may hold part of the backup.'
WHERE ended_at IS NULL;
CREATE UNIQUE INDEX backup_restores_running_idx ON backup_restores (server_id, volume) WHERE ended_at IS NULL;

-- +goose Down
DROP INDEX backup_restores_running_idx;
DROP INDEX backups_plan_volume_idx;
CREATE INDEX backups_plan_volume_idx ON backups (plan_id, volume, created_at DESC) WHERE plan_id IS NOT NULL;
ALTER TABLE backup_runs
    DROP COLUMN retention_failures,
    DROP COLUMN destination_id,
    DROP COLUMN planned;
