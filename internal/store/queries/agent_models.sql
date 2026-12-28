-- Allowlists of models and providers (00450, docs/design/agent-models.md).

-- name: AgentModels :many
SELECT models::text[] AS models, coalesce(updated_at, 'epoch')::timestamptz AS updated_at
FROM hagane_agent_models(sqlc.arg(org)::uuid);

-- name: SetAgentModels :one
SELECT hagane_set_agent_models(sqlc.arg(org)::uuid, sqlc.arg(models)::text[], sqlc.arg(at)::timestamptz)::text AS problem;

-- name: AgentModelNarrowings :many
SELECT agent_id::uuid AS agent_id, models::text[] AS models FROM hagane_agent_model_narrowings(sqlc.arg(agents)::uuid[]);

-- name: SetAgentModelNarrowing :one
SELECT hagane_set_agent_model_narrowing(sqlc.arg(agent)::uuid, sqlc.arg(models)::text[], sqlc.arg(at)::timestamptz)::text AS problem;

-- name: AgentTaskRunModels :many
SELECT task_id::uuid AS task_id, number::bigint AS number, agent::text AS agent, restricted::boolean AS restricted,
  models::text[] AS models
FROM hagane_agent_task_run_models(sqlc.arg(run)::bigint);
