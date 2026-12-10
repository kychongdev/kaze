-- name: CreateProject :one
INSERT INTO projects (id, server_id, name, created_by)
VALUES (@id, @server_id, @name, @created_by)
RETURNING *;

-- name: GetProjectByName :one
SELECT * FROM projects WHERE server_id = @server_id AND name = @name;

-- name: LockProject :one
-- Holds the project for the rest of the transaction, so two new versions
-- never get the same number.
SELECT * FROM projects WHERE id = @id FOR UPDATE;

-- name: ListProjects :many
-- The projects of a server with their current version, ordered by name.
SELECT
    sqlc.embed(projects),
    project_versions.version AS current_version,
    project_versions.source AS current_source,
    project_versions.created_at AS current_created_at,
    project_versions.deployed_at AS current_deployed_at,
    project_versions.exit_code AS current_exit_code
FROM projects
LEFT JOIN project_versions ON project_versions.id = projects.current_version_id
WHERE projects.server_id = @server_id
ORDER BY projects.name;

-- name: SetProjectCurrentVersion :exec
UPDATE projects SET current_version_id = @version_id WHERE id = @id;

-- name: DeleteProject :execrows
DELETE FROM projects WHERE id = @id;

-- name: CreateProjectVersion :one
-- Adds the next version of a project. Lock the project first.
INSERT INTO project_versions (id, project_id, version, compose_enc, env_enc, source, restored_from, created_by)
SELECT @id, @project_id, COALESCE(MAX(version), 0) + 1, @compose_enc, @env_enc, @source, @restored_from, @created_by
FROM project_versions
WHERE project_id = @project_id
RETURNING *;

-- name: GetProjectVersion :one
SELECT * FROM project_versions WHERE project_id = @project_id AND version = @version;

-- name: GetProjectVersionByID :one
SELECT * FROM project_versions WHERE id = @id;

-- name: ListProjectVersions :many
-- The versions of a project, newest first, without their files.
SELECT
    project_versions.id,
    project_versions.version,
    project_versions.source,
    project_versions.restored_from,
    project_versions.created_by,
    users.email AS created_by_email,
    project_versions.created_at,
    project_versions.deployed_at,
    project_versions.exit_code
FROM project_versions
LEFT JOIN users ON users.id = project_versions.created_by
WHERE project_versions.project_id = @project_id
ORDER BY project_versions.version DESC;

-- name: FinishProjectVersionDeploy :exec
UPDATE project_versions SET deployed_at = @deployed_at, exit_code = @exit_code WHERE id = @id;

-- name: PruneProjectVersions :execrows
-- Deletes all but the newest @keep versions of a project, never its
-- current one.
DELETE FROM project_versions
WHERE project_versions.project_id = @project_id
  AND project_versions.id IS DISTINCT FROM (SELECT current_version_id FROM projects WHERE projects.id = @project_id)
  AND project_versions.version <= (
      SELECT MAX(newest.version) - @keep::integer FROM project_versions AS newest WHERE newest.project_id = @project_id
  );

-- name: DeleteProjectWithoutCurrentVersion :execrows
-- Removes a project whose first deploy never reached the server, so it
-- does not stay behind as a project with nothing in it.
DELETE FROM projects WHERE id = @id AND current_version_id IS NULL;

-- name: ListCurrentProjectVersionsOfServer :many
-- The version each project of a server runs now.
SELECT v.* FROM projects p
JOIN project_versions v ON v.id = p.current_version_id
WHERE p.server_id = @server_id;
