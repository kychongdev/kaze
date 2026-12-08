-- name: CreatePreview :one
INSERT INTO previews (id, server_id, container_id, container_name, port, name, created_by)
VALUES (@id, @server_id, @container_id, @container_name, @port, @name, @created_by)
RETURNING *;

-- name: GetPreview :one
SELECT * FROM previews WHERE id = @id;

-- name: GetPreviewByName :one
SELECT * FROM previews WHERE name = @name;

-- name: GetPreviewOfContainerPort :one
SELECT * FROM previews
WHERE server_id = @server_id AND container_name = @container_name AND port = @port;

-- name: ListPreviews :many
-- Every preview with the server it is on, for the list of open previews.
SELECT sqlc.embed(previews), servers.name AS server_name, servers.group_id
FROM previews
JOIN servers ON servers.id = previews.server_id
ORDER BY previews.created_at DESC;

-- name: DeletePreview :execrows
DELETE FROM previews WHERE id = @id;
