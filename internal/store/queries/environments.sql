-- Protected environments and deployments (00125).

-- name: ActionsJobEnvironment :exec
SELECT hagane_actions_job_environment(sqlc.arg(job)::bigint, sqlc.arg(environment)::text, sqlc.arg(url)::text,
  sqlc.arg(now)::timestamptz);

-- name: DeploymentsSettle :one
SELECT hagane_deployments_settle(sqlc.narg(run)::bigint, sqlc.arg(now)::timestamptz)::integer AS failed;

-- name: Environments :many
SELECT id::uuid AS id, name::text AS name, prevent_self_review::boolean AS prevent_self_review,
  ref_patterns::text[] AS ref_patterns, reviewers::jsonb AS reviewers, created_at::timestamptz AS created_at,
  updated_at::timestamptz AS updated_at
FROM hagane_environments(sqlc.arg(repo)::uuid, sqlc.arg(environment)::text);

-- name: PutEnvironment :one
SELECT problem::text AS problem, made::boolean AS made
FROM hagane_put_environment(sqlc.arg(repo)::uuid, sqlc.arg(environment)::text, sqlc.arg(prevent_self_review)::boolean,
  sqlc.arg(ref_patterns)::text[], sqlc.arg(users)::text[], sqlc.arg(teams)::text[], sqlc.arg(now)::timestamptz);

-- name: DeleteEnvironment :one
SELECT hagane_delete_environment(sqlc.arg(repo)::uuid, sqlc.arg(environment)::text, sqlc.arg(now)::timestamptz)::text AS problem;

-- name: EnvironmentInputs :many
SELECT name::text AS name, value::text AS value, created_at::timestamptz AS created_at, updated_at::timestamptz AS updated_at
FROM hagane_environment_inputs(sqlc.arg(repo)::uuid, sqlc.arg(environment)::text, sqlc.arg(kind)::text);

-- name: EnvironmentID :one
SELECT coalesce(hagane_environment_id(sqlc.arg(repo)::uuid, sqlc.arg(environment)::text),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: PutEnvironmentInput :one
SELECT hagane_put_environment_input(sqlc.arg(repo)::uuid, sqlc.arg(environment)::text, sqlc.arg(kind)::text,
  sqlc.arg(name)::text, sqlc.narg(value)::text, sqlc.arg(now)::timestamptz)::text AS result;

-- name: Deployments :many
SELECT id::bigint AS id, environment::text AS environment, run_number::bigint AS run_number, job_id::bigint AS job_id,
  job_name::text AS job_name, ref::text AS ref, sha::text AS sha, url::text AS url, creator::text AS creator,
  state::text AS state, reason::text AS reason, reviews::jsonb AS reviews, created_at::timestamptz AS created_at,
  updated_at::timestamptz AS updated_at
FROM hagane_deployments(sqlc.arg(repo)::uuid, sqlc.arg(environment)::text, sqlc.arg(deployment)::bigint,
  sqlc.arg(before)::bigint, sqlc.arg(lim)::integer);

-- name: ReviewDeployment :one
SELECT hagane_review_deployment(sqlc.arg(repo)::uuid, sqlc.arg(deployment)::bigint, sqlc.arg(approve)::boolean,
  sqlc.arg(comment)::text, sqlc.arg(now)::timestamptz)::text AS problem;
