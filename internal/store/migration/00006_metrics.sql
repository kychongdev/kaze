-- +goose Up

-- Host metrics. An agent samples its server every 5 seconds; each sample is
-- one row in metric_host, one row per mounted disk in metric_disk and one
-- row per network interface in metric_net.
--
-- Three resolutions are kept: the raw samples, and the average and maximum
-- of each minute (_1m) and each hour (_1h). Kaze computes the last two from
-- the first. Byte counts are bigint; percentages and loads are real, which
-- is precise enough for a graph and half the size of a double.
--
-- The raw and 1-minute tables are partitioned by day on `at`. Kaze creates
-- the partitions itself (internal/metrics) and drops whole days once they
-- are past their retention, so no row is ever deleted one by one there.
-- The hourly tables are small (one row per server and hour) and are not
-- partitioned; old rows are deleted.
--
-- Removing a server removes its metrics.

CREATE TABLE metric_host (
    server_id  uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at         timestamptz NOT NULL,
    cpu_pct    real        NOT NULL,
    load1      real        NOT NULL,
    load5      real        NOT NULL,
    load15     real        NOT NULL,
    mem_used   bigint      NOT NULL,
    mem_total  bigint      NOT NULL,
    swap_used  bigint      NOT NULL,
    swap_total bigint      NOT NULL,
    -- A sample sent twice (after a lost connection) is stored once.
    PRIMARY KEY (server_id, at)
) PARTITION BY RANGE (at);

CREATE TABLE metric_disk (
    server_id uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at        timestamptz NOT NULL,
    mount     text        NOT NULL,
    used      bigint      NOT NULL,
    total     bigint      NOT NULL,
    PRIMARY KEY (server_id, at, mount)
) PARTITION BY RANGE (at);

CREATE TABLE metric_net (
    server_id uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at        timestamptz NOT NULL,
    iface     text        NOT NULL,
    -- Bytes per second since the sample before.
    rx_bps    bigint      NOT NULL,
    tx_bps    bigint      NOT NULL,
    PRIMARY KEY (server_id, at, iface)
) PARTITION BY RANGE (at);

-- The rollups. `at` is the start of the minute or hour. A rollup row is
-- computed again while samples for its period can still arrive, so it is
-- written with ON CONFLICT ... DO UPDATE.

CREATE TABLE metric_host_1m (
    server_id    uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at           timestamptz NOT NULL,
    cpu_pct_avg  real        NOT NULL,
    cpu_pct_max  real        NOT NULL,
    load1_avg    real        NOT NULL,
    load1_max    real        NOT NULL,
    load5_avg    real        NOT NULL,
    load15_avg   real        NOT NULL,
    mem_used_avg bigint      NOT NULL,
    mem_used_max bigint      NOT NULL,
    mem_total    bigint      NOT NULL,
    swap_used_avg bigint    NOT NULL,
    swap_used_max bigint     NOT NULL,
    swap_total   bigint      NOT NULL,
    PRIMARY KEY (server_id, at)
) PARTITION BY RANGE (at);

CREATE TABLE metric_disk_1m (
    server_id uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at        timestamptz NOT NULL,
    mount     text        NOT NULL,
    used_avg  bigint      NOT NULL,
    used_max  bigint      NOT NULL,
    total     bigint      NOT NULL,
    PRIMARY KEY (server_id, at, mount)
) PARTITION BY RANGE (at);

CREATE TABLE metric_net_1m (
    server_id  uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at         timestamptz NOT NULL,
    iface      text        NOT NULL,
    rx_bps_avg bigint      NOT NULL,
    rx_bps_max bigint      NOT NULL,
    tx_bps_avg bigint      NOT NULL,
    tx_bps_max bigint      NOT NULL,
    PRIMARY KEY (server_id, at, iface)
) PARTITION BY RANGE (at);

CREATE TABLE metric_host_1h (
    server_id    uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at           timestamptz NOT NULL,
    cpu_pct_avg  real        NOT NULL,
    cpu_pct_max  real        NOT NULL,
    load1_avg    real        NOT NULL,
    load1_max    real        NOT NULL,
    load5_avg    real        NOT NULL,
    load15_avg   real        NOT NULL,
    mem_used_avg bigint      NOT NULL,
    mem_used_max bigint      NOT NULL,
    mem_total    bigint      NOT NULL,
    swap_used_avg bigint    NOT NULL,
    swap_used_max bigint     NOT NULL,
    swap_total   bigint      NOT NULL,
    PRIMARY KEY (server_id, at)
);
-- Retention deletes by time across all servers.
CREATE INDEX metric_host_1h_at_idx ON metric_host_1h (at);

CREATE TABLE metric_disk_1h (
    server_id uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at        timestamptz NOT NULL,
    mount     text        NOT NULL,
    used_avg  bigint      NOT NULL,
    used_max  bigint      NOT NULL,
    total     bigint      NOT NULL,
    PRIMARY KEY (server_id, at, mount)
);
CREATE INDEX metric_disk_1h_at_idx ON metric_disk_1h (at);

CREATE TABLE metric_net_1h (
    server_id  uuid        NOT NULL REFERENCES servers (id) ON DELETE CASCADE,
    at         timestamptz NOT NULL,
    iface      text        NOT NULL,
    rx_bps_avg bigint      NOT NULL,
    rx_bps_max bigint      NOT NULL,
    tx_bps_avg bigint      NOT NULL,
    tx_bps_max bigint      NOT NULL,
    PRIMARY KEY (server_id, at, iface)
);
CREATE INDEX metric_net_1h_at_idx ON metric_net_1h (at);

-- +goose Down
DROP TABLE metric_net_1h;
DROP TABLE metric_disk_1h;
DROP TABLE metric_host_1h;
DROP TABLE metric_net_1m;
DROP TABLE metric_disk_1m;
DROP TABLE metric_host_1m;
DROP TABLE metric_net;
DROP TABLE metric_disk;
DROP TABLE metric_host;
