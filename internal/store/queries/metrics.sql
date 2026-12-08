-- Writing samples. Each query takes one array per column and writes every
-- row in one statement. The join drops rows of a server that was removed
-- while its samples waited to be written. A row that is already there (a
-- sample sent again after a lost connection) is skipped.

-- name: InsertHostSamples :exec
INSERT INTO metric_host (server_id, at, cpu_pct, load1, load5, load15, mem_used, mem_total, swap_used, swap_total)
SELECT s.server_id, s.at, s.cpu_pct, s.load1, s.load5, s.load15, s.mem_used, s.mem_total, s.swap_used, s.swap_total
FROM (
    SELECT unnest(@server_ids::uuid[]) AS server_id, unnest(@ats::timestamptz[]) AS at,
        unnest(@cpu_pcts::real[]) AS cpu_pct, unnest(@load1s::real[]) AS load1,
        unnest(@load5s::real[]) AS load5, unnest(@load15s::real[]) AS load15,
        unnest(@mem_useds::bigint[]) AS mem_used, unnest(@mem_totals::bigint[]) AS mem_total,
        unnest(@swap_useds::bigint[]) AS swap_used, unnest(@swap_totals::bigint[]) AS swap_total
) AS s
JOIN servers ON servers.id = s.server_id
ON CONFLICT DO NOTHING;

-- name: InsertDiskSamples :exec
INSERT INTO metric_disk (server_id, at, mount, used, total)
SELECT s.server_id, s.at, s.mount, s.used, s.total
FROM (
    SELECT unnest(@server_ids::uuid[]) AS server_id, unnest(@ats::timestamptz[]) AS at,
        unnest(@mounts::text[]) AS mount, unnest(@useds::bigint[]) AS used, unnest(@totals::bigint[]) AS total
) AS s
JOIN servers ON servers.id = s.server_id
ON CONFLICT DO NOTHING;

-- name: InsertNetSamples :exec
INSERT INTO metric_net (server_id, at, iface, rx_bps, tx_bps)
SELECT s.server_id, s.at, s.iface, s.rx_bps, s.tx_bps
FROM (
    SELECT unnest(@server_ids::uuid[]) AS server_id, unnest(@ats::timestamptz[]) AS at,
        unnest(@ifaces::text[]) AS iface, unnest(@rx_bpss::bigint[]) AS rx_bps, unnest(@tx_bpss::bigint[]) AS tx_bps
) AS s
JOIN servers ON servers.id = s.server_id
ON CONFLICT DO NOTHING;

-- Rollups. Each computes every period that starts in [from_at, to_at) again
-- and replaces what was there, so a period can be computed while samples
-- for it still arrive. from_at and to_at must be on period boundaries.
-- Periods are counted from midnight UTC.

-- name: RollupHostMinutes :exec
INSERT INTO metric_host_1m (
    server_id, at, cpu_pct_avg, cpu_pct_max, load1_avg, load1_max, load5_avg, load15_avg,
    mem_used_avg, mem_used_max, mem_total, swap_used_avg, swap_used_max, swap_total
)
SELECT r.server_id, date_bin('1 minute', r.at, TIMESTAMPTZ '2000-01-01 00:00:00+00'),
    avg(r.cpu_pct), max(r.cpu_pct), avg(r.load1), max(r.load1), avg(r.load5), avg(r.load15),
    avg(r.mem_used), max(r.mem_used), max(r.mem_total), avg(r.swap_used), max(r.swap_used), max(r.swap_total)
FROM metric_host AS r
WHERE r.at >= @from_at AND r.at < @to_at
GROUP BY 1, 2
ON CONFLICT (server_id, at) DO UPDATE SET
    cpu_pct_avg = excluded.cpu_pct_avg, cpu_pct_max = excluded.cpu_pct_max,
    load1_avg = excluded.load1_avg, load1_max = excluded.load1_max,
    load5_avg = excluded.load5_avg, load15_avg = excluded.load15_avg,
    mem_used_avg = excluded.mem_used_avg, mem_used_max = excluded.mem_used_max, mem_total = excluded.mem_total,
    swap_used_avg = excluded.swap_used_avg, swap_used_max = excluded.swap_used_max, swap_total = excluded.swap_total;

-- name: RollupDiskMinutes :exec
INSERT INTO metric_disk_1m (server_id, at, mount, used_avg, used_max, total)
SELECT r.server_id, date_bin('1 minute', r.at, TIMESTAMPTZ '2000-01-01 00:00:00+00'), r.mount,
    avg(r.used), max(r.used), max(r.total)
FROM metric_disk AS r
WHERE r.at >= @from_at AND r.at < @to_at
GROUP BY 1, 2, 3
ON CONFLICT (server_id, at, mount) DO UPDATE SET
    used_avg = excluded.used_avg, used_max = excluded.used_max, total = excluded.total;

-- name: RollupNetMinutes :exec
INSERT INTO metric_net_1m (server_id, at, iface, rx_bps_avg, rx_bps_max, tx_bps_avg, tx_bps_max)
SELECT r.server_id, date_bin('1 minute', r.at, TIMESTAMPTZ '2000-01-01 00:00:00+00'), r.iface,
    avg(r.rx_bps), max(r.rx_bps), avg(r.tx_bps), max(r.tx_bps)
FROM metric_net AS r
WHERE r.at >= @from_at AND r.at < @to_at
GROUP BY 1, 2, 3
ON CONFLICT (server_id, at, iface) DO UPDATE SET
    rx_bps_avg = excluded.rx_bps_avg, rx_bps_max = excluded.rx_bps_max,
    tx_bps_avg = excluded.tx_bps_avg, tx_bps_max = excluded.tx_bps_max;

-- The hourly rollups are made from the minutes: the average of the
-- minutes' averages and the largest of their maximums.

-- name: RollupHostHours :exec
INSERT INTO metric_host_1h (
    server_id, at, cpu_pct_avg, cpu_pct_max, load1_avg, load1_max, load5_avg, load15_avg,
    mem_used_avg, mem_used_max, mem_total, swap_used_avg, swap_used_max, swap_total
)
SELECT r.server_id, date_bin('1 hour', r.at, TIMESTAMPTZ '2000-01-01 00:00:00+00'),
    avg(r.cpu_pct_avg), max(r.cpu_pct_max), avg(r.load1_avg), max(r.load1_max), avg(r.load5_avg), avg(r.load15_avg),
    avg(r.mem_used_avg), max(r.mem_used_max), max(r.mem_total), avg(r.swap_used_avg), max(r.swap_used_max), max(r.swap_total)
FROM metric_host_1m AS r
WHERE r.at >= @from_at AND r.at < @to_at
GROUP BY 1, 2
ON CONFLICT (server_id, at) DO UPDATE SET
    cpu_pct_avg = excluded.cpu_pct_avg, cpu_pct_max = excluded.cpu_pct_max,
    load1_avg = excluded.load1_avg, load1_max = excluded.load1_max,
    load5_avg = excluded.load5_avg, load15_avg = excluded.load15_avg,
    mem_used_avg = excluded.mem_used_avg, mem_used_max = excluded.mem_used_max, mem_total = excluded.mem_total,
    swap_used_avg = excluded.swap_used_avg, swap_used_max = excluded.swap_used_max, swap_total = excluded.swap_total;

-- name: RollupDiskHours :exec
INSERT INTO metric_disk_1h (server_id, at, mount, used_avg, used_max, total)
SELECT r.server_id, date_bin('1 hour', r.at, TIMESTAMPTZ '2000-01-01 00:00:00+00'), r.mount,
    avg(r.used_avg), max(r.used_max), max(r.total)
FROM metric_disk_1m AS r
WHERE r.at >= @from_at AND r.at < @to_at
GROUP BY 1, 2, 3
ON CONFLICT (server_id, at, mount) DO UPDATE SET
    used_avg = excluded.used_avg, used_max = excluded.used_max, total = excluded.total;

-- name: RollupNetHours :exec
INSERT INTO metric_net_1h (server_id, at, iface, rx_bps_avg, rx_bps_max, tx_bps_avg, tx_bps_max)
SELECT r.server_id, date_bin('1 hour', r.at, TIMESTAMPTZ '2000-01-01 00:00:00+00'), r.iface,
    avg(r.rx_bps_avg), max(r.rx_bps_max), avg(r.tx_bps_avg), max(r.tx_bps_max)
FROM metric_net_1m AS r
WHERE r.at >= @from_at AND r.at < @to_at
GROUP BY 1, 2, 3
ON CONFLICT (server_id, at, iface) DO UPDATE SET
    rx_bps_avg = excluded.rx_bps_avg, rx_bps_max = excluded.rx_bps_max,
    tx_bps_avg = excluded.tx_bps_avg, tx_bps_max = excluded.tx_bps_max;

-- The hourly tables are not partitioned; their old rows are deleted.

-- name: DeleteHostHoursBefore :execrows
DELETE FROM metric_host_1h WHERE at < @before;

-- name: DeleteDiskHoursBefore :execrows
DELETE FROM metric_disk_1h WHERE at < @before;

-- name: DeleteNetHoursBefore :execrows
DELETE FROM metric_net_1h WHERE at < @before;

-- Reading history: one server, [from_at, to_at), oldest first.

-- name: ListHostSamples :many
SELECT * FROM metric_host
WHERE server_id = @server_id AND at >= @from_at AND at < @to_at
ORDER BY at;

-- name: ListHostMinutes :many
SELECT * FROM metric_host_1m
WHERE server_id = @server_id AND at >= @from_at AND at < @to_at
ORDER BY at;

-- name: ListHostHours :many
SELECT * FROM metric_host_1h
WHERE server_id = @server_id AND at >= @from_at AND at < @to_at
ORDER BY at;

-- name: ListDiskSamples :many
SELECT * FROM metric_disk
WHERE server_id = @server_id AND at >= @from_at AND at < @to_at
ORDER BY mount, at;

-- name: ListDiskMinutes :many
SELECT * FROM metric_disk_1m
WHERE server_id = @server_id AND at >= @from_at AND at < @to_at
ORDER BY mount, at;

-- name: ListDiskHours :many
SELECT * FROM metric_disk_1h
WHERE server_id = @server_id AND at >= @from_at AND at < @to_at
ORDER BY mount, at;

-- name: ListNetSamples :many
SELECT * FROM metric_net
WHERE server_id = @server_id AND at >= @from_at AND at < @to_at
ORDER BY iface, at;

-- name: ListNetMinutes :many
SELECT * FROM metric_net_1m
WHERE server_id = @server_id AND at >= @from_at AND at < @to_at
ORDER BY iface, at;

-- name: ListNetHours :many
SELECT * FROM metric_net_1h
WHERE server_id = @server_id AND at >= @from_at AND at < @to_at
ORDER BY iface, at;
