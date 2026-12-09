-- +goose Up

-- When Kaze finished telling the rule's channels that the event fired, and
-- that it recovered: sent, or given up after the retries. A notification
-- still waiting in memory when Kaze stops is NULL here, and is sent when
-- Kaze starts again.
ALTER TABLE alert_events
    ADD COLUMN firing_notified_at   timestamptz,
    ADD COLUMN recovery_notified_at timestamptz;

-- Events from before this migration were handled when they happened.
UPDATE alert_events SET firing_notified_at = started_at;
UPDATE alert_events SET recovery_notified_at = resolved_at WHERE resolution = 'recovered';

-- +goose Down
ALTER TABLE alert_events
    DROP COLUMN recovery_notified_at,
    DROP COLUMN firing_notified_at;
