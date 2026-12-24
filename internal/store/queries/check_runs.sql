-- name: CreateCheckRun :one
INSERT INTO check_runs (repo_id, head_sha, name, status, conclusion, title, summary, text, details_url, external_id,
  started_at, completed_at, creator_id, on_behalf_of, created_at, updated_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(head_sha), sqlc.arg(name), sqlc.arg(status), sqlc.arg(conclusion), sqlc.arg(title),
  sqlc.arg(summary), sqlc.arg(text), sqlc.arg(details_url), sqlc.arg(external_id), sqlc.narg(started_at), sqlc.narg(completed_at),
  sqlc.narg(creator_id), sqlc.narg(on_behalf_of), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateCheckRun :one
UPDATE check_runs SET status = sqlc.arg(status), conclusion = sqlc.arg(conclusion), title = sqlc.arg(title),
  summary = sqlc.arg(summary), text = sqlc.arg(text), details_url = sqlc.arg(details_url), external_id = sqlc.arg(external_id),
  started_at = sqlc.narg(started_at), completed_at = sqlc.narg(completed_at), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id)
RETURNING *;

-- name: GetCheckRun :one
SELECT * FROM check_runs WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id);

-- name: LatestCheckRuns :many
-- A commit's check runs: the latest of each name.
SELECT DISTINCT ON (name) * FROM check_runs
WHERE repo_id = sqlc.arg(repo_id) AND head_sha = sqlc.arg(head_sha)
ORDER BY name, seq DESC;

-- name: CheckRunJob :one
-- A check run's Actions job: its run's number, for the run's page.
SELECT r.number AS run_number, j.id AS job_id FROM workflow_jobs j JOIN workflow_runs r ON r.id = j.run_id WHERE j.id = sqlc.arg(job_id);

-- name: AddCheckAnnotation :exec
INSERT INTO check_run_annotations (check_run_id, repo_id, path, start_line, end_line, start_column, end_column, level, title,
  message, raw_details)
VALUES (sqlc.arg(check_run_id), sqlc.arg(repo_id), sqlc.arg(path), sqlc.arg(start_line), sqlc.arg(end_line),
  sqlc.arg(start_column), sqlc.arg(end_column), sqlc.arg(level), sqlc.arg(title), sqlc.arg(message), sqlc.arg(raw_details));

-- name: CountCheckAnnotations :many
-- A run's annotations by level.
SELECT check_run_id, level, count(*)::int AS n FROM check_run_annotations
WHERE check_run_id = ANY(sqlc.arg(ids)::uuid[]) GROUP BY check_run_id, level;

-- name: ListCheckAnnotations :many
SELECT * FROM check_run_annotations
WHERE check_run_id = sqlc.arg(check_run_id) AND id > sqlc.arg(after)
ORDER BY id LIMIT sqlc.arg(lim);

-- name: CreateRunStatus :one
-- A check run's commit status: CreateCommitStatus, naming the run.
INSERT INTO commit_statuses (repo_id, sha, context, state, description, target_url, creator_id, on_behalf_of, created_at, check_run_id)
VALUES (sqlc.arg(repo_id), sqlc.arg(sha), sqlc.arg(context), sqlc.arg(state), sqlc.arg(description), sqlc.arg(target_url),
  sqlc.narg(creator_id), sqlc.narg(on_behalf_of), sqlc.arg(at), sqlc.arg(check_run_id))
RETURNING *;

-- name: RunnerAnnotate :one
SELECT hagane_runner_annotate(sqlc.arg(runner)::bigint, sqlc.arg(task)::bigint, sqlc.arg(lines)::bigint[], sqlc.arg(levels)::text[],
  sqlc.arg(paths)::text[], sqlc.arg(start_lines)::int[], sqlc.arg(end_lines)::int[], sqlc.arg(start_cols)::int[],
  sqlc.arg(end_cols)::int[], sqlc.arg(titles)::text[], sqlc.arg(messages)::text[])::int AS added;

-- name: CommitCheckAnnotations :many
-- The line annotations of a commit's latest run of each name.
WITH latest AS (
  SELECT DISTINCT ON (c.name) c.id, c.name FROM check_runs c
  WHERE c.repo_id = sqlc.arg(repo_id) AND c.head_sha = sqlc.arg(head_sha)
  ORDER BY c.name, c.seq DESC
)
SELECT a.id, a.check_run_id, l.name AS run_name, a.path, a.start_line, a.end_line, a.start_column, a.end_column, a.level, a.title,
  a.message, a.raw_details
FROM check_run_annotations a JOIN latest l ON l.id = a.check_run_id
WHERE a.path <> '' AND a.start_line > 0
ORDER BY a.path, a.start_line, a.id
LIMIT sqlc.arg(lim);
