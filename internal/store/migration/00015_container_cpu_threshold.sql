-- +goose Up

-- 100 percent of a container's CPU is one core, so a container that may
-- use several cores goes above 100. Its rule's threshold may go up to 64
-- cores; every other threshold stays at most 100.
ALTER TABLE alert_rules
    DROP CONSTRAINT alert_rules_threshold_pct_check,
    ADD CONSTRAINT alert_rules_threshold_pct_check
        CHECK (threshold_pct > 0
               AND (threshold_pct <= 100 OR (kind = 'container_cpu' AND threshold_pct <= 6400)));

-- +goose Down
DELETE FROM alert_rules WHERE threshold_pct > 100;
ALTER TABLE alert_rules
    DROP CONSTRAINT alert_rules_threshold_pct_check,
    ADD CONSTRAINT alert_rules_threshold_pct_check CHECK (threshold_pct > 0 AND threshold_pct <= 100);
