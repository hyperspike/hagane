-- Protected environments and deployments (00125).

-- name: ActionsJobEnvironment :exec
SELECT hagane_actions_job_environment(sqlc.arg(job)::bigint, sqlc.arg(environment)::text, sqlc.arg(url)::text,
  sqlc.arg(now)::timestamptz);

-- name: DeploymentsSettle :one
SELECT hagane_deployments_settle(sqlc.narg(run)::bigint, sqlc.arg(now)::timestamptz)::integer AS failed;

-- name: Environments :many
SELECT id::uuid AS id, name::text AS name, prevent_self_review::boolean AS prevent_self_review,
  ref_patterns::text[] AS ref_patterns, reviewers::jsonb AS reviewers, wait_timer::integer AS wait_timer,
  protection_rules::jsonb AS protection_rules, created_at::timestamptz AS created_at, updated_at::timestamptz AS updated_at
FROM hagane_environments(sqlc.arg(repo)::uuid, sqlc.arg(environment)::text);

-- name: PutEnvironment :one
SELECT problem::text AS problem, made::boolean AS made
FROM hagane_put_environment(sqlc.arg(repo)::uuid, sqlc.arg(environment)::text, sqlc.arg(prevent_self_review)::boolean,
  sqlc.arg(ref_patterns)::text[], sqlc.arg(users)::text[], sqlc.arg(teams)::text[], sqlc.arg(wait_timer)::integer,
  sqlc.arg(bots)::text[], sqlc.arg(timeouts)::integer[], sqlc.arg(now)::timestamptz);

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
SELECT id::bigint AS id, environment::text AS environment, coalesce(run_number, 0)::bigint AS run_number,
  coalesce(job_id, 0)::bigint AS job_id, coalesce(job_name, '')::text AS job_name, ref::text AS ref, sha::text AS sha, url::text AS url, creator::text AS creator,
  state::text AS state, reason::text AS reason, reviews::jsonb AS reviews, checks::jsonb AS checks, task::text AS task,
  description::text AS description, payload::jsonb AS payload, transient::boolean AS transient, production::boolean AS production,
  coalesce(wait_until, 'epoch')::timestamptz AS wait_until, created_at::timestamptz AS created_at, updated_at::timestamptz AS updated_at
FROM hagane_deployments(sqlc.arg(repo)::uuid, sqlc.arg(environment)::text, sqlc.arg(deployment)::bigint,
  sqlc.arg(before)::bigint, sqlc.arg(lim)::integer);

-- name: ReviewDeployment :one
SELECT hagane_review_deployment(sqlc.arg(repo)::uuid, sqlc.arg(deployment)::bigint, sqlc.arg(approve)::boolean,
  sqlc.arg(comment)::text, sqlc.arg(now)::timestamptz)::text AS problem;

-- Outside tools' deployments and statuses, protection rules (00284).

-- name: DeploymentRulesExpire :one
SELECT hagane_deployment_rules_expire(sqlc.arg(now)::timestamptz)::integer AS expired;

-- name: AnswerDeploymentRule :one
SELECT hagane_answer_deployment_rule(sqlc.arg(repo)::uuid, sqlc.arg(deployment)::bigint, sqlc.arg(approve)::boolean,
  sqlc.arg(comment)::text, sqlc.arg(now)::timestamptz)::text AS problem;

-- name: CreateDeployment :one
SELECT coalesce(id, 0)::bigint AS id, problem::text AS problem
FROM hagane_create_deployment(sqlc.arg(repo)::uuid, sqlc.arg(environment)::text, sqlc.arg(ref)::text, sqlc.arg(sha)::text,
  sqlc.arg(task)::text, sqlc.arg(description)::text, sqlc.arg(payload)::jsonb, sqlc.arg(transient)::boolean,
  sqlc.arg(production)::boolean, sqlc.arg(now)::timestamptz);

-- name: CreateDeploymentStatus :one
SELECT coalesce(id, 0)::bigint AS id, problem::text AS problem
FROM hagane_create_deployment_status(sqlc.arg(repo)::uuid, sqlc.arg(deployment)::bigint, sqlc.arg(state)::text,
  sqlc.arg(description)::text, sqlc.arg(log_url)::text, sqlc.arg(environment_url)::text, sqlc.arg(auto_inactive)::boolean,
  sqlc.arg(now)::timestamptz);

-- name: DeploymentStatuses :many
SELECT id::bigint AS id, state::text AS state, description::text AS description, log_url::text AS log_url,
  environment_url::text AS environment_url, creator::text AS creator, created_at::timestamptz AS created_at
FROM hagane_deployment_statuses(sqlc.arg(repo)::uuid, sqlc.arg(deployment)::bigint, sqlc.arg(before)::bigint, sqlc.arg(lim)::integer);
