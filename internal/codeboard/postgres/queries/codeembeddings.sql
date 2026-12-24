-- name: EnqueueCodeEmbedJobs :exec
-- Outbox write in the ingest transaction: one embed_code job per enabled
-- model for the graph version the ingest produced. The handler brings the
-- whole graph up to date, so a later version's job makes earlier pending
-- ones cheap no-ops. Keys are embed_code:<model>|<graph>:<state_version>.
INSERT INTO jobs (org_id, kind, dedupe_key, payload)
SELECT @org_id::uuid, 'embed_code',
       'embed_code:' || em.name || '|' || CAST(@graph_id::uuid AS text) || ':' || CAST(@state_version::bigint AS text),
       jsonb_build_object('graph_id', @graph_id::uuid, 'state_version', @state_version::bigint, 'model', em.name)
FROM embedding_models em
WHERE em.enabled
ON CONFLICT (dedupe_key) DO NOTHING;

-- name: BackfillCodeEmbedJobs :execrows
-- Enqueues a job for every graph's current version that has none yet for
-- the model (for example graphs ingested before the model was registered).
-- A version whose job already ran conflicts and is skipped; dead jobs are
-- left alone, as with memory backfill.
INSERT INTO jobs (org_id, kind, dedupe_key, payload)
SELECT g.org_id, 'embed_code',
       'embed_code:' || @model::text || '|' || g.id::text || ':' || g.state_version::text,
       jsonb_build_object('graph_id', g.id, 'state_version', g.state_version, 'model', @model::text)
FROM code_graphs g
WHERE EXISTS (SELECT 1 FROM embedding_models em WHERE em.name = @model::text AND em.enabled)
ON CONFLICT (dedupe_key) DO NOTHING;

-- name: GetCodeGraphForEmbedding :one
SELECT id, org_id, repo_id, state_version FROM code_graphs WHERE id = @id;

-- name: ListCodeNodesForEmbedding :many
-- One page (by id) of a graph's embeddable nodes with the hash of the text
-- their current embedding for the model was computed from, if any.
SELECT n.id, n.kind, n.name, n.qualified_name, n.file_path, n.signature, n.summary, e.text_hash
FROM code_nodes n
LEFT JOIN code_node_embeddings e ON e.node_id = n.id AND e.model = @model::text
WHERE n.graph_id = @graph_id AND n.kind NOT IN ('file', 'churn') AND n.file_path <> '.hagane/planning' AND n.id > @after_id
ORDER BY n.id
LIMIT @max_rows::integer;

-- name: UpsertCodeNodeEmbedding :execrows
-- Copies graph, org and scope from the node, so they cannot disagree; a node
-- deleted since it was read inserts nothing.
INSERT INTO code_node_embeddings (node_id, graph_id, org_id, repo_id, model, dimensions, text_hash, embedding)
SELECT n.id, n.graph_id, n.org_id, n.repo_id, @model::text, @dimensions::integer, @text_hash::bytea, @embedding::vector
FROM code_nodes n
WHERE n.id = @node_id
ON CONFLICT (node_id, model) DO UPDATE
SET text_hash = EXCLUDED.text_hash, embedding = EXCLUDED.embedding, updated_at = now();

-- name: InsertCodeEmbedContinuation :exec
-- A follow-up job when one run hit its per-job budget.
INSERT INTO jobs (org_id, kind, dedupe_key, payload)
VALUES (@org_id::uuid, 'embed_code', @dedupe_key::text, @payload::jsonb)
ON CONFLICT (dedupe_key) DO NOTHING;

-- name: CountCodeNodesWithoutEmbedding :one
-- Embeddable nodes of a graph that have no vector for the model yet; they
-- cannot appear in semantic search until the worker catches up.
SELECT count(*) FROM code_nodes n
WHERE n.graph_id = @graph_id AND n.kind <> 'file' AND n.file_path <> '.hagane/planning'
  AND NOT EXISTS (SELECT 1 FROM code_node_embeddings e WHERE e.node_id = n.id AND e.model = @model::text);
