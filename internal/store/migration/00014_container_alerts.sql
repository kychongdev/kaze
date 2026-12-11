-- +goose Up

-- Five rule kinds watch containers: container_down, container_restarting
-- and container_unhealthy from Docker's events, container_memory and
-- container_cpu from readings. A container rule covers one container of a
-- server (by name), the containers of a Compose project on a server, the
-- containers of a server, of a group, or of every server.
ALTER TABLE alert_rules
    DROP CONSTRAINT alert_rules_kind_check,
    DROP CONSTRAINT alert_rules_threshold_pct_kind_check,
    DROP CONSTRAINT alert_rules_server_kind_check,
    ADD COLUMN container_name text CHECK (length(container_name) BETWEEN 1 AND 255),
    ADD COLUMN project text CHECK (length(project) BETWEEN 1 AND 255),
    -- For container_restarting: how many restarts within duration_seconds.
    ADD COLUMN threshold_count integer CHECK (threshold_count BETWEEN 2 AND 100),
    ADD CONSTRAINT alert_rules_kind_check
        CHECK (kind IN ('offline', 'cpu', 'memory', 'disk', 'check_down', 'cert_expiring',
                        'container_down', 'container_restarting', 'container_unhealthy',
                        'container_memory', 'container_cpu')),
    ADD CONSTRAINT alert_rules_threshold_pct_kind_check
        CHECK ((kind IN ('cpu', 'memory', 'disk', 'container_memory', 'container_cpu')) = (threshold_pct IS NOT NULL)),
    ADD CONSTRAINT alert_rules_threshold_count_kind_check
        CHECK ((kind = 'container_restarting') = (threshold_count IS NOT NULL)),
    ADD CONSTRAINT alert_rules_server_kind_check
        CHECK (server_id IS NULL OR kind NOT IN ('check_down', 'cert_expiring')),
    -- A container or a project is named on one server, and only by a
    -- container rule; a rule names one or the other.
    ADD CONSTRAINT alert_rules_container_check
        CHECK ((container_name IS NULL AND project IS NULL)
               OR (server_id IS NOT NULL
                   AND (container_name IS NULL OR project IS NULL)
                   AND kind LIKE 'container\_%'));

-- An event about a container is also about its server: it names the
-- container too. A rule fires at most once at a time for a server, and
-- once at a time for each container of it.
ALTER TABLE alert_events
    ADD COLUMN container_name text;
DROP INDEX alert_events_open_idx;
CREATE UNIQUE INDEX alert_events_open_idx ON alert_events (rule_id, server_id)
    WHERE resolved_at IS NULL AND container_name IS NULL;
CREATE UNIQUE INDEX alert_events_open_container_idx ON alert_events (rule_id, server_id, container_name)
    WHERE resolved_at IS NULL AND container_name IS NOT NULL;

-- The containers, and the Compose projects, that container rules leave
-- alone. Every container is watched unless it is here. Kept by name, so
-- the setting outlives a redeploy, which gives the container a new ID.
CREATE TABLE alert_exclusions (
    id             uuid PRIMARY KEY,
    server_id      uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    container_name text        CHECK (length(container_name) BETWEEN 1 AND 255),
    project        text        CHECK (length(project) BETWEEN 1 AND 255),
    created_by     uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    CHECK ((container_name IS NULL) <> (project IS NULL)),
    UNIQUE NULLS NOT DISTINCT (server_id, container_name, project)
);

-- +goose Down
DROP TABLE alert_exclusions;
DELETE FROM alert_events WHERE container_name IS NOT NULL;
DROP INDEX alert_events_open_container_idx;
DROP INDEX alert_events_open_idx;
CREATE UNIQUE INDEX alert_events_open_idx ON alert_events (rule_id, server_id) WHERE resolved_at IS NULL;
ALTER TABLE alert_events DROP COLUMN container_name;
DELETE FROM alert_rules WHERE kind LIKE 'container\_%';
ALTER TABLE alert_rules
    DROP CONSTRAINT alert_rules_container_check,
    DROP CONSTRAINT alert_rules_server_kind_check,
    DROP CONSTRAINT alert_rules_threshold_count_kind_check,
    DROP CONSTRAINT alert_rules_threshold_pct_kind_check,
    DROP CONSTRAINT alert_rules_kind_check,
    DROP COLUMN threshold_count,
    DROP COLUMN project,
    DROP COLUMN container_name,
    ADD CONSTRAINT alert_rules_kind_check
        CHECK (kind IN ('offline', 'cpu', 'memory', 'disk', 'check_down', 'cert_expiring')),
    ADD CONSTRAINT alert_rules_threshold_pct_kind_check
        CHECK ((kind IN ('cpu', 'memory', 'disk')) = (threshold_pct IS NOT NULL)),
    ADD CONSTRAINT alert_rules_server_kind_check
        CHECK (server_id IS NULL OR kind IN ('offline', 'cpu', 'memory', 'disk'));
