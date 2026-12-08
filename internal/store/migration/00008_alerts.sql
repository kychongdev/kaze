-- +goose Up

-- Where notifications go: a webhook (generic, Slack, Discord), a Telegram
-- chat or email addresses.
CREATE TABLE alert_channels (
    id          uuid PRIMARY KEY,
    name        text        NOT NULL UNIQUE CHECK (length(name) BETWEEN 1 AND 64),
    kind        text        NOT NULL CHECK (kind IN ('webhook', 'slack', 'discord', 'telegram', 'email')),
    -- The settings, as JSON encrypted with KAZE_SECRET_KEY: a webhook
    -- address is as good as a password.
    config_enc  bytea       NOT NULL,
    -- What the channel sends to, without its secret, for the dashboard:
    -- a host name, a chat or the email addresses.
    target      text        NOT NULL,
    created_by  uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

-- When to notify: a server is offline, or its CPU, memory or fullest disk
-- is above a threshold, for at least a while.
CREATE TABLE alert_rules (
    id               uuid PRIMARY KEY,
    name             text        NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
    kind             text        NOT NULL CHECK (kind IN ('offline', 'cpu', 'memory', 'disk')),
    -- Percent. NULL for 'offline', which has none.
    threshold_pct    real        CHECK (threshold_pct > 0 AND threshold_pct <= 100),
    -- How long the condition must last before the rule fires.
    duration_seconds integer     NOT NULL CHECK (duration_seconds BETWEEN 0 AND 86400),
    -- Which servers the rule watches: one server, the servers of one
    -- group, or every server when both are NULL.
    server_id        uuid        REFERENCES servers (id) ON DELETE CASCADE,
    group_id         uuid        REFERENCES server_groups (id) ON DELETE CASCADE,
    is_enabled       boolean     NOT NULL DEFAULT true,
    created_by       uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    CHECK ((kind = 'offline') = (threshold_pct IS NULL)),
    CHECK (server_id IS NULL OR group_id IS NULL)
);
CREATE INDEX alert_rules_server_id_idx ON alert_rules (server_id) WHERE server_id IS NOT NULL;
CREATE INDEX alert_rules_group_id_idx ON alert_rules (group_id) WHERE group_id IS NOT NULL;

-- The channels a rule notifies.
CREATE TABLE alert_rule_channels (
    rule_id    uuid NOT NULL REFERENCES alert_rules (id) ON DELETE CASCADE,
    channel_id uuid NOT NULL REFERENCES alert_channels (id) ON DELETE CASCADE,
    PRIMARY KEY (rule_id, channel_id)
);
CREATE INDEX alert_rule_channels_channel_id_idx ON alert_rule_channels (channel_id);

-- One time a rule fired for a server, open until it recovered. The rule's
-- and the server's names and group are copied, so the history still reads
-- after either is deleted.
CREATE TABLE alert_events (
    id               uuid PRIMARY KEY,
    rule_id          uuid        REFERENCES alert_rules (id) ON DELETE SET NULL,
    rule_name        text        NOT NULL,
    kind             text        NOT NULL,
    server_id        uuid        REFERENCES servers (id) ON DELETE SET NULL,
    server_name      text        NOT NULL,
    -- The server's group when the rule fired, to show the event only to
    -- the people who may see that group.
    group_id         uuid        REFERENCES server_groups (id) ON DELETE SET NULL,
    -- What was measured when it fired, in words: "CPU at 97%".
    message          text        NOT NULL,
    started_at       timestamptz NOT NULL,
    resolved_at      timestamptz,
    -- Why it ended: 'recovered', or 'rule_changed' when the rule was
    -- turned off, changed or deleted, or the server left its scope.
    resolution       text        CHECK (resolution IN ('recovered', 'rule_changed')),
    -- The last channel that could not be reached for this event, and why.
    delivery_error   text,
    CHECK ((resolved_at IS NULL) = (resolution IS NULL))
);
-- A rule fires at most once at a time for a server.
CREATE UNIQUE INDEX alert_events_open_idx ON alert_events (rule_id, server_id) WHERE resolved_at IS NULL;
CREATE INDEX alert_events_started_at_idx ON alert_events (started_at DESC, id DESC);

-- +goose Down
DROP TABLE alert_events;
DROP TABLE alert_rule_channels;
DROP TABLE alert_rules;
DROP TABLE alert_channels;
