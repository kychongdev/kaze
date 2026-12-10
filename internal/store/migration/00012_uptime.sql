-- +goose Up

-- Uptime checks: an address Kaze calls on an interval (HTTP), or a host and
-- port that must accept a connection (TCP). A check belongs to a group, for
-- access; it is not tied to a server. Like a server, it keeps its group
-- from being deleted.
CREATE TABLE uptime_checks (
    id               uuid PRIMARY KEY,
    group_id         uuid        NOT NULL REFERENCES server_groups (id) ON DELETE RESTRICT,
    name             text        NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
    kind             text        NOT NULL CHECK (kind IN ('http', 'tcp')),
    -- For http.
    url              text        CHECK (length(url) <= 2048),
    method           text        CHECK (method IN ('GET', 'HEAD')),
    -- The status codes that count as up, from status_min to status_max.
    status_min       integer     CHECK (status_min BETWEEN 100 AND 599),
    status_max       integer     CHECK (status_max BETWEEN 100 AND 599),
    -- A text the answer must contain; GET only.
    must_contain     text        CHECK (length(must_contain) BETWEEN 1 AND 256),
    -- For tcp.
    host             text        CHECK (length(host) BETWEEN 1 AND 253),
    port             integer     CHECK (port BETWEEN 1 AND 65535),
    timeout_seconds  integer     NOT NULL CHECK (timeout_seconds BETWEEN 1 AND 60),
    interval_seconds integer     NOT NULL CHECK (interval_seconds BETWEEN 30 AND 3600),
    -- How many failures in a row make the check down.
    failures_to_down integer     NOT NULL CHECK (failures_to_down BETWEEN 1 AND 10),
    is_enabled       boolean     NOT NULL DEFAULT true,
    -- What the checks found last, kept here so that a restart of Kaze and
    -- the alert rules know it. state is NULL until the check has run since
    -- it was made, changed or turned on.
    state            text        CHECK (state IN ('up', 'down')),
    state_since      timestamptz,
    -- The last failure, in words.
    last_error       text,
    -- When the certificate of an https address runs out, as last seen.
    cert_expires_at  timestamptz,
    created_by       uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    CHECK ((kind = 'http') = (url IS NOT NULL AND method IS NOT NULL AND status_min IS NOT NULL AND status_max IS NOT NULL)),
    CHECK ((kind = 'tcp') = (host IS NOT NULL AND port IS NOT NULL)),
    CHECK (status_min <= status_max),
    CHECK (must_contain IS NULL OR method = 'GET'),
    CHECK ((state IS NULL) = (state_since IS NULL))
);
CREATE INDEX uptime_checks_group_id_idx ON uptime_checks (group_id);

-- One row per call. Kept 30 days.
CREATE TABLE uptime_results (
    check_id    uuid        NOT NULL REFERENCES uptime_checks (id) ON DELETE CASCADE,
    at          timestamptz NOT NULL,
    is_up       boolean     NOT NULL,
    -- NULL when nothing answered.
    response_ms integer,
    status_code integer,
    -- Why the call failed, in words.
    error       text,
    PRIMARY KEY (check_id, at)
);
-- Retention deletes by time across all checks.
CREATE INDEX uptime_results_at_idx ON uptime_results (at);

-- The calls of each hour, summed. `at` is the start of the hour, in UTC.
-- A row is computed again while its hour is not over. Kept a year.
CREATE TABLE uptime_results_1h (
    check_id        uuid        NOT NULL REFERENCES uptime_checks (id) ON DELETE CASCADE,
    at              timestamptz NOT NULL,
    calls           integer     NOT NULL,
    ups             integer     NOT NULL,
    response_ms_avg integer,
    response_ms_max integer,
    PRIMARY KEY (check_id, at)
);
CREATE INDEX uptime_results_1h_at_idx ON uptime_results_1h (at);

-- A time a check was down: from the failure that made it down to the
-- first success. Kept a year after it ended.
CREATE TABLE uptime_outages (
    id         uuid PRIMARY KEY,
    check_id   uuid        NOT NULL REFERENCES uptime_checks (id) ON DELETE CASCADE,
    started_at timestamptz NOT NULL,
    ended_at   timestamptz,
    -- The failure that made the check down.
    error      text        NOT NULL
);
CREATE INDEX uptime_outages_check_id_idx ON uptime_outages (check_id, started_at DESC);
-- A check is down at most once at a time.
CREATE UNIQUE INDEX uptime_outages_open_idx ON uptime_outages (check_id) WHERE ended_at IS NULL;

-- Two rule kinds watch checks instead of servers: check_down, and
-- cert_expiring with a number of days. A check rule covers one check, the
-- checks of a group, or every check.
ALTER TABLE alert_rules
    DROP CONSTRAINT alert_rules_kind_check,
    DROP CONSTRAINT alert_rules_check,
    ADD COLUMN check_id uuid REFERENCES uptime_checks (id) ON DELETE CASCADE,
    ADD COLUMN threshold_days integer CHECK (threshold_days BETWEEN 1 AND 365),
    ADD CONSTRAINT alert_rules_kind_check
        CHECK (kind IN ('offline', 'cpu', 'memory', 'disk', 'check_down', 'cert_expiring')),
    ADD CONSTRAINT alert_rules_threshold_pct_kind_check
        CHECK ((kind IN ('cpu', 'memory', 'disk')) = (threshold_pct IS NOT NULL)),
    ADD CONSTRAINT alert_rules_threshold_days_kind_check
        CHECK ((kind = 'cert_expiring') = (threshold_days IS NOT NULL)),
    ADD CONSTRAINT alert_rules_server_kind_check
        CHECK (server_id IS NULL OR kind IN ('offline', 'cpu', 'memory', 'disk')),
    ADD CONSTRAINT alert_rules_check_kind_check
        CHECK (check_id IS NULL OR (kind IN ('check_down', 'cert_expiring') AND group_id IS NULL));
CREATE INDEX alert_rules_check_id_idx ON alert_rules (check_id) WHERE check_id IS NOT NULL;

-- An event is about a server or about a check. Like the server, the check's
-- name is copied, so the history still reads after it is deleted.
ALTER TABLE alert_events
    ALTER COLUMN server_name DROP NOT NULL,
    ADD COLUMN check_id uuid REFERENCES uptime_checks (id) ON DELETE SET NULL,
    ADD COLUMN check_name text,
    ADD CONSTRAINT alert_events_subject_check CHECK ((server_name IS NULL) <> (check_name IS NULL));
-- A rule fires at most once at a time for a check.
CREATE UNIQUE INDEX alert_events_open_check_idx ON alert_events (rule_id, check_id)
    WHERE resolved_at IS NULL AND check_id IS NOT NULL;

-- Whoever may see alerts may see checks, and whoever may manage alerts may
-- manage checks, in the same groups.
INSERT INTO role_permissions (role_id, permission)
SELECT role_id, 'check.view' FROM role_permissions WHERE permission = 'alert.view'
ON CONFLICT DO NOTHING;
INSERT INTO role_permissions (role_id, permission)
SELECT role_id, 'check.manage' FROM role_permissions WHERE permission = 'alert.manage'
ON CONFLICT DO NOTHING;

-- +goose Down
DELETE FROM role_permissions WHERE permission IN ('check.view', 'check.manage');
DELETE FROM alert_events WHERE check_name IS NOT NULL;
DROP INDEX alert_events_open_check_idx;
ALTER TABLE alert_events
    DROP CONSTRAINT alert_events_subject_check,
    DROP COLUMN check_name,
    DROP COLUMN check_id,
    ALTER COLUMN server_name SET NOT NULL;
DELETE FROM alert_rules WHERE kind IN ('check_down', 'cert_expiring');
ALTER TABLE alert_rules
    DROP CONSTRAINT alert_rules_check_kind_check,
    DROP CONSTRAINT alert_rules_server_kind_check,
    DROP CONSTRAINT alert_rules_threshold_days_kind_check,
    DROP CONSTRAINT alert_rules_threshold_pct_kind_check,
    DROP CONSTRAINT alert_rules_kind_check,
    DROP COLUMN threshold_days,
    DROP COLUMN check_id,
    ADD CONSTRAINT alert_rules_kind_check CHECK (kind IN ('offline', 'cpu', 'memory', 'disk')),
    ADD CONSTRAINT alert_rules_check CHECK ((kind = 'offline') = (threshold_pct IS NULL));
DROP TABLE uptime_outages;
DROP TABLE uptime_results_1h;
DROP TABLE uptime_results;
DROP TABLE uptime_checks;
