-- name: CreateServer :one
INSERT INTO servers (id, group_id, name, hostname, os, arch, kernel, agent_version, docker_version, is_kaze_host)
VALUES (@id, @group_id, @name, @hostname, @os, @arch, @kernel, @agent_version, @docker_version, @is_kaze_host)
RETURNING *;

-- name: GetServer :one
SELECT * FROM servers WHERE id = @id;

-- name: GetServerByName :one
SELECT * FROM servers WHERE name = @name;

-- name: ListServers :many
SELECT * FROM servers ORDER BY name;

-- name: UpdateServer :one
UPDATE servers
SET name       = COALESCE(sqlc.narg('name'), name),
    updated_at = now()
WHERE id = @id
RETURNING *;

-- name: UpdateServerFacts :exec
UPDATE servers
SET hostname       = @hostname,
    os             = @os,
    arch           = @arch,
    kernel         = @kernel,
    docker_version = @docker_version,
    last_seen_at   = now(),
    updated_at     = now()
WHERE id = @id;

-- name: DeleteServer :execrows
DELETE FROM servers WHERE id = @id;
