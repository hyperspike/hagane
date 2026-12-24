-- Code graph ingest. Every statement runs as the app role under RLS; see
-- migrations/00010_code_graph.sql and docs/decisions/code-graph-schema.md.

-- A tenant repo's id is its Hagane repo id (migration 00061); the name is
-- for display, as Hagane named the repo at its first ingest.
-- name: EnsureCodeRepo :exec
INSERT INTO code_repos (id, org_id, name, created_by)
VALUES (@id, @org_id, @name, @created_by)
ON CONFLICT (id) DO NOTHING;

-- name: GetCodeRepo :one
SELECT * FROM code_repos WHERE id = @id;

-- name: EnsureCodeGraph :exec
INSERT INTO code_graphs (org_id, repo_id, ref, created_by)
VALUES (@org_id, @repo_id, @ref, @created_by)
ON CONFLICT (repo_id, ref) DO NOTHING;

-- name: LockCodeGraph :one
SELECT * FROM code_graphs WHERE repo_id = @repo_id AND ref = @ref FOR UPDATE;

-- semantically_similar_to edges are the graph worker's (migration 00020):
-- they depend on embeddings, not on a file's extraction, and go with their
-- nodes when those are deleted.
-- name: DeleteCodeEdgesByOrigin :execrows
DELETE FROM code_edges
WHERE graph_id = @graph_id AND origin_path = ANY(@paths::text[]) AND kind <> 'semantically_similar_to';

-- name: DeleteCodeEdgesOfGraph :execrows
DELETE FROM code_edges WHERE graph_id = @graph_id AND kind <> 'semantically_similar_to';

-- Parallel arrays, one element per row; the Go caller passes equal lengths
-- (PostgreSQL zips select-list unnest calls row by row).
-- Unchanged nodes are left alone so pgGraph's sync log only sees real
-- changes; ids stay stable across commits.
-- name: UpsertCodeNodes :execrows
INSERT INTO code_nodes (org_id, repo_id, graph_id, key, kind, name, qualified_name, file_path,
                        language, start_line, end_line, signature, summary, attrs, reference)
SELECT @org_id, @repo_id, @graph_id, u.key, u.kind, u.name, NULLIF(u.qualified_name, ''), u.file_path,
       NULLIF(u.language, ''), NULLIF(u.start_line, 0), NULLIF(u.end_line, 0),
       NULLIF(u.signature, ''), NULLIF(u.summary, ''), u.attrs::jsonb, (@org_id::uuid IS NOT DISTINCT FROM cb_reference_org())
FROM (SELECT unnest(@keys::text[]) AS key, unnest(@kinds::text[]) AS kind, unnest(@names::text[]) AS name,
             unnest(@qualified_names::text[]) AS qualified_name, unnest(@file_paths::text[]) AS file_path,
             unnest(@languages::text[]) AS language, unnest(@start_lines::integer[]) AS start_line,
             unnest(@end_lines::integer[]) AS end_line, unnest(@signatures::text[]) AS signature,
             unnest(@summaries::text[]) AS summary, unnest(@attrs::text[]) AS attrs) u
ON CONFLICT (graph_id, key, reference) DO UPDATE SET
    kind = EXCLUDED.kind, name = EXCLUDED.name, qualified_name = EXCLUDED.qualified_name,
    file_path = EXCLUDED.file_path, language = EXCLUDED.language, start_line = EXCLUDED.start_line,
    end_line = EXCLUDED.end_line, signature = EXCLUDED.signature, summary = EXCLUDED.summary,
    attrs = EXCLUDED.attrs, updated_at = now()
WHERE (code_nodes.kind, code_nodes.name, code_nodes.qualified_name, code_nodes.file_path, code_nodes.language,
       code_nodes.start_line, code_nodes.end_line, code_nodes.signature, code_nodes.summary, code_nodes.attrs)
      IS DISTINCT FROM
      (EXCLUDED.kind, EXCLUDED.name, EXCLUDED.qualified_name, EXCLUDED.file_path, EXCLUDED.language,
       EXCLUDED.start_line, EXCLUDED.end_line, EXCLUDED.signature, EXCLUDED.summary, EXCLUDED.attrs);

-- Nodes of the given files whose keys are no longer extracted. Edges into
-- them go with them (ON DELETE CASCADE).
-- name: DeleteStaleCodeNodes :execrows
DELETE FROM code_nodes
WHERE graph_id = @graph_id AND file_path = ANY(@paths::text[]) AND NOT (key = ANY(@keep::text[]));

-- name: DeleteCodeNodesNotIn :execrows
DELETE FROM code_nodes WHERE graph_id = @graph_id AND NOT (key = ANY(@keep::text[]));

-- A full ingest's deletes. They leave the planning file (.hagane/planning,
-- PL5) be: only WritePlanning writes it, so a build never puts back what a
-- rewrite took out.
-- name: DeleteCodeNodesNotInForIngest :execrows
DELETE FROM code_nodes WHERE graph_id = @graph_id AND NOT (key = ANY(@keep::text[])) AND file_path <> '.hagane/planning';

-- name: DeleteCodeEdgesOfGraphForIngest :execrows
DELETE FROM code_edges WHERE graph_id = @graph_id AND kind <> 'semantically_similar_to' AND origin_path <> '.hagane/planning';

-- name: CodeNodeIDsByKey :many
SELECT id, key FROM code_nodes WHERE graph_id = @graph_id AND key = ANY(@keys::text[]);

-- name: InsertCodeEdges :many
INSERT INTO code_edges (org_id, repo_id, graph_id, src, dst, kind, provenance, confidence, origin_path, line, reference)
SELECT @org_id, @repo_id, @graph_id, u.src, u.dst, u.kind, u.provenance, u.confidence, u.origin_path,
       NULLIF(u.line, 0), (@org_id::uuid IS NOT DISTINCT FROM cb_reference_org())
FROM (SELECT unnest(@srcs::uuid[]) AS src, unnest(@dsts::uuid[]) AS dst, unnest(@kinds::text[]) AS kind,
             unnest(@provenances::text[]) AS provenance, unnest(@confidences::smallint[]) AS confidence,
             unnest(@origin_paths::text[]) AS origin_path, unnest(@lines::integer[]) AS line) u
ON CONFLICT (graph_id, src, dst, kind, reference) DO NOTHING
RETURNING src, dst, kind, provenance, origin_path, coalesce(line, 0)::integer AS line;

-- name: AdvanceCodeGraph :one
UPDATE code_graphs
SET head_commit = @head_commit, extractor = @extractor, state_version = state_version + 1,
    analytics_due = true, updated_at = now()
WHERE id = @id
RETURNING state_version;

-- The change counts are NULL when the ingest has no change log (a graph's
-- first ingest).
-- name: InsertCodeGraphCommit :one
INSERT INTO code_graph_commits (org_id, repo_id, graph_id, commit_sha, base_commit, full_extract, files_changed,
                                files_removed, nodes_written, edges_written, extractor, attribution, ingested_by,
                                state_version, nodes_added, nodes_removed, nodes_changed, edges_added, edges_removed,
                                changes_truncated)
VALUES (@org_id, @repo_id, @graph_id, @commit_sha, @base_commit, @full_extract, @files_changed, @files_removed,
        @nodes_written, @edges_written, @extractor, @attribution, @ingested_by,
        @state_version, sqlc.narg('nodes_added'), sqlc.narg('nodes_removed'), sqlc.narg('nodes_changed'),
        sqlc.narg('edges_added'), sqlc.narg('edges_removed'), @changes_truncated)
RETURNING id;

-- Change log input (migration 00019): the nodes an ingest of @paths can
-- touch, before it writes: those in the changed files, and those whose keys
-- it extracts again (which may move from another file).
-- name: CodeNodesForChangeLog :many
SELECT key, kind, file_path, signature FROM code_nodes WHERE graph_id = @graph_id::uuid AND file_path = ANY(@paths::text[])
UNION
SELECT key, kind, file_path, signature FROM code_nodes WHERE graph_id = @graph_id::uuid AND key = ANY(@keys::text[]);

-- name: CodeAllNodesForChangeLog :many
SELECT key, kind, file_path, signature FROM code_nodes WHERE graph_id = @graph_id;

-- Parallel arrays as for UpsertCodeNodes. @fields are comma-separated.
-- name: InsertCodeGraphChanges :exec
INSERT INTO code_graph_changes (commit_id, seq, org_id, repo_id, graph_id, change, item, kind, key, dst_key,
                                file_path, provenance, line, fields)
SELECT @commit_id, u.seq, @org_id, @repo_id, @graph_id, u.change, u.item, u.kind, u.key, NULLIF(u.dst_key, ''),
       u.file_path, NULLIF(u.provenance, ''), NULLIF(u.line, 0),
       CASE WHEN u.change = 'changed' THEN string_to_array(u.fields, ',') END
FROM (SELECT unnest(@seqs::integer[]) AS seq, unnest(@changes::text[]) AS change, unnest(@items::text[]) AS item,
             unnest(@kinds::text[]) AS kind, unnest(@keys::text[]) AS key, unnest(@dst_keys::text[]) AS dst_key,
             unnest(@file_paths::text[]) AS file_path, unnest(@provenances::text[]) AS provenance,
             unnest(@lines::integer[]) AS line, unnest(@fields::text[]) AS fields) u;

-- Graph maintenance (codeboard_graph role). Graphs changed by an ingest are
-- claimed with SKIP LOCKED, so an ingest in progress (which holds the row)
-- is picked up on a later pass. Graphs whose refresh failed recently are
-- skipped, so they cannot fill the batch (maintain.go).
-- name: ClaimDueCodeGraphs :many
SELECT id FROM code_graphs
WHERE analytics_due AND NOT (id = ANY(coalesce(@skip::uuid[], '{}')))
ORDER BY updated_at LIMIT @batch FOR UPDATE SKIP LOCKED;

-- In+out edge count per node. Only changed values are written, so pgGraph's
-- sync log sees only nodes whose degree moved.
-- name: RefreshCodeNodeDegrees :execrows
-- Similarity and change-pair edges are left out: degree measures structure.
-- So are the planning file's (planning.md §6): an issue's degree would
-- count the projects it is in, private ones too.
WITH ends AS (
    SELECT src AS id FROM code_edges WHERE graph_id = @graph_id::uuid AND kind NOT IN ('semantically_similar_to', 'changes_with', 'member', 'documents', 'documented_in')
      AND origin_path <> '.hagane/planning'
    UNION ALL
    SELECT dst FROM code_edges WHERE graph_id = @graph_id::uuid AND kind NOT IN ('semantically_similar_to', 'changes_with', 'member', 'documents', 'documented_in')
      AND origin_path <> '.hagane/planning'
), d AS (
    SELECT n.id, count(ends.id)::integer AS degree
    FROM code_nodes n LEFT JOIN ends ON ends.id = n.id
    WHERE n.graph_id = @graph_id::uuid
    GROUP BY n.id
)
UPDATE code_nodes c SET degree = d.degree
FROM d WHERE c.id = d.id AND c.degree <> d.degree;

-- Community detection input (codeboard_graph role): every node with its
-- current community, in key order so the partition is deterministic, and
-- every edge.
-- name: CodeNodesForCommunities :many
SELECT id, community FROM code_nodes WHERE graph_id = @graph_id::uuid ORDER BY key;

-- Similarity and change-pair edges are left out: communities are structural.
-- So are the planning file's.
-- name: CodeEdgesForCommunities :many
SELECT src, dst, confidence FROM code_edges WHERE graph_id = @graph_id::uuid AND kind NOT IN ('semantically_similar_to', 'changes_with', 'member', 'documents', 'documented_in')
  AND origin_path <> '.hagane/planning';

-- Hub scores (hubscore.go): dependency edges, and the nodes of test and
-- generated code, whose edges are left out.
-- name: CodeEdgesForHubScores :many
SELECT src, dst, confidence FROM code_edges WHERE graph_id = @graph_id::uuid AND kind = ANY(@kinds::text[])
  AND origin_path <> '.hagane/planning';

-- name: CodePlumbingNodeIDs :many
SELECT id FROM code_nodes
WHERE graph_id = @graph_id::uuid AND (attrs @> '{"test": true}'::jsonb OR attrs @> '{"generated": true}'::jsonb);

-- Nodes that hub scores and communities leave out with their edges
-- (dependency nodes).
-- name: CodeNodeIDsOfKinds :many
SELECT id FROM code_nodes WHERE graph_id = @graph_id::uuid AND kind = ANY(@kinds::text[]);

-- name: SetCodeNodeHubScores :execrows
UPDATE code_nodes c SET hub_score = u.score
FROM (SELECT unnest(@ids::uuid[]) AS id, unnest(@scores::real[]) AS score) u
WHERE c.graph_id = @graph_id::uuid AND c.id = u.id AND c.hub_score IS DISTINCT FROM u.score;

-- Only changed values are written, as for degrees.
-- name: SetCodeNodeCommunities :execrows
UPDATE code_nodes c SET community = u.community
FROM (SELECT unnest(@ids::uuid[]) AS id, unnest(@communities::integer[]) AS community) u
WHERE c.graph_id = @graph_id::uuid AND c.id = u.id AND c.community IS DISTINCT FROM u.community;

-- Nodes left out of every community (no edges) lose any old one.
-- name: ClearCodeNodeCommunities :execrows
UPDATE code_nodes SET community = NULL
WHERE graph_id = @graph_id::uuid AND community IS NOT NULL AND NOT (id = ANY(@keep::uuid[]));

-- Stored layout (layout.go): one row per graph, written only when it
-- changed. The graph's org and scope are copied from the graph itself.
-- name: UpsertCodeGraphLayout :execrows
INSERT INTO code_graph_layouts (graph_id, org_id, repo_id, node_ids, xs, ys)
SELECT g.id, g.org_id, g.repo_id, @node_ids::uuid[], @xs::real[], @ys::real[]
FROM code_graphs g WHERE g.id = @graph_id::uuid
ON CONFLICT (graph_id) DO UPDATE SET node_ids = EXCLUDED.node_ids, xs = EXCLUDED.xs, ys = EXCLUDED.ys, updated_at = now()
WHERE (code_graph_layouts.node_ids, code_graph_layouts.xs, code_graph_layouts.ys)
      IS DISTINCT FROM (EXCLUDED.node_ids, EXCLUDED.xs, EXCLUDED.ys);

-- name: ClearCodeGraphsDue :exec
UPDATE code_graphs SET analytics_due = false WHERE id = ANY(@ids::uuid[]);

-- Reads (app role, RLS decides visibility).

-- A graph with no head commit has nothing in it: it was dropped (or its
-- first ingest is still running), so it is not listed.
-- name: ListCodeGraphsInRepo :many
SELECT g.id, r.name AS repo, g.ref, g.head_commit, g.extractor, g.state_version, g.analytics_due, g.updated_at,
       r.fetch_dependencies
FROM code_graphs g JOIN code_repos r ON r.id = g.repo_id
WHERE g.repo_id = @repo_id AND g.head_commit IS NOT NULL
ORDER BY r.name, g.ref;

-- Whether the reference worker fetches the repository's dependencies
-- (migration 00047; repo.go). Maintainers only, by RLS and the service.
-- name: SetCodeRepoFetchDependencies :one
UPDATE code_repos SET fetch_dependencies = @fetch_dependencies::boolean
WHERE id = @repo_id
RETURNING id;

-- Dropping graphs (drop.go). Locks the repository's listed graphs, or the
-- one at @ref, as an ingest locks its graph, so a drop and an ingest of the
-- same graph run one after the other.
-- name: LockCodeGraphsToDrop :many
SELECT g.id, g.ref, g.state_version
FROM code_graphs g
WHERE g.repo_id = @repo_id AND (@ref::text = '' OR g.ref = @ref::text)
  AND g.head_commit IS NOT NULL
ORDER BY g.ref
FOR UPDATE OF g;

-- The next ingest finds no head, so the client sends a full extraction
-- and the graph starts again (its first ingest has no change log).
-- name: ClearCodeGraph :one
UPDATE code_graphs
SET head_commit = NULL, extractor = NULL, state_version = state_version + 1,
    analytics_due = false, updated_at = now()
WHERE id = @id
RETURNING state_version;

-- Only once the graph is cleared (migration 00033).
-- name: DropCodeGraphLayout :one
SELECT cb_drop_code_graph_layout(@graph_id::uuid)::bigint AS dropped;

-- name: GetCodeNodeByKey :one
SELECT * FROM code_nodes WHERE graph_id = @graph_id AND key = @key;

-- Name search within one graph: exact name, then prefix, then substring
-- (of name, qualified name or key), most-connected first. @pattern is a
-- lower-case LIKE pattern with wildcards escaped by the caller; @file_like,
-- unless empty, a LIKE pattern the node's file must match (a path prefix).
-- name: FindCodeNodes :many
SELECT sqlc.embed(code_nodes), (CASE WHEN lower(name) = @exact::text THEN 0
                WHEN lower(name) LIKE @prefix::text THEN 1
                ELSE 2 END)::integer AS match_rank
FROM code_nodes
WHERE graph_id = @graph_id
  AND (cardinality(@kinds::text[]) = 0 OR kind = ANY(@kinds::text[]))
  -- A file's churn node is named by its path: unless asked for, it would
  -- match every search for the file.
  AND (kind <> 'churn' OR coalesce(cardinality(@kinds::text[]), 0) > 0)
  AND (lower(name) LIKE @pattern::text OR lower(coalesce(qualified_name, '')) LIKE @pattern::text OR lower(key) LIKE @pattern::text)
  AND (@file_like::text = '' OR file_path LIKE @file_like::text)
ORDER BY match_rank, degree DESC, key COLLATE "C"
LIMIT @max_rows;

-- Every node's server-computed fields, in key byte order: what the client
-- daemon's local index adds to its own extraction to rank and report
-- nodes as the server does (docs/decisions/client-graph-index.md).
-- name: CodeNodeStats :many
SELECT key, degree, hub_score, community FROM code_nodes
WHERE graph_id = @graph_id
ORDER BY key COLLATE "C";

-- name: CodeNodesByID :many
SELECT * FROM code_nodes WHERE id = ANY(@ids::uuid[]);

-- name: CodeOutgoing :many
SELECT e.kind AS edge_kind, e.provenance, e.confidence, e.origin_path, e.line, sqlc.embed(n)
FROM code_edges e JOIN code_nodes n ON n.id = e.dst
WHERE e.src = @node_id AND (cardinality(@kinds::text[]) = 0 OR e.kind = ANY(@kinds::text[]))
ORDER BY e.kind, n.degree DESC, n.key
LIMIT @max_rows;

-- name: CodeIncoming :many
SELECT e.kind AS edge_kind, e.provenance, e.confidence, e.origin_path, e.line, sqlc.embed(n)
FROM code_edges e JOIN code_nodes n ON n.id = e.src
WHERE e.dst = @node_id AND (cardinality(@kinds::text[]) = 0 OR e.kind = ANY(@kinds::text[]))
ORDER BY e.kind, n.degree DESC, n.key
LIMIT @max_rows;

-- name: CodeEdgesAmong :many
SELECT e.src, e.dst, e.kind, e.provenance, e.confidence, e.origin_path, e.line
FROM code_edges e
WHERE e.graph_id = @graph_id AND e.src = ANY(@ids::uuid[]) AND e.dst = ANY(@ids::uuid[])
LIMIT @max_rows;

-- Hubs rank by hub score, then degree; by degree alone with @by_degree, or
-- before the worker has scored the graph (scores NULL).
-- The planning file's issues and projects are never hubs.
-- name: CodeHubs :many
SELECT * FROM code_nodes
WHERE graph_id = @graph_id AND NOT (kind = ANY(@exclude_kinds::text[])) AND file_path <> '.hagane/planning'
ORDER BY CASE WHEN @by_degree::boolean THEN NULL ELSE hub_score END DESC NULLS LAST, degree DESC, key
LIMIT @max_rows;

-- Hotspots (graph_report, docs/decisions/code-complexity.md): functions
-- and methods at least @min_complexity complex, outside test and generated
-- code, in files the history shows changing (a churn node), most complex
-- times most changed first; among @keys when there are any
-- (graph_affected's blast radius).
-- name: CodeHotspots :many
SELECT n.key, n.kind, n.name, n.file_path, n.language, n.start_line, n.end_line,
       (n.attrs->>'complexity')::integer AS complexity, coalesce((n.attrs->>'nesting')::integer, 0)::integer AS nesting,
       (c.attrs->>'commits')::integer AS commits
FROM code_nodes n
JOIN code_nodes c ON c.graph_id = n.graph_id AND c.key = 'churn:' || n.file_path AND c.kind = 'churn'
WHERE n.graph_id = @graph_id
  AND n.attrs ? 'complexity' AND (n.attrs->>'complexity')::integer >= @min_complexity::integer
  AND n.attrs->>'test' IS DISTINCT FROM 'true' AND n.attrs->>'generated' IS DISTINCT FROM 'true'
  AND (coalesce(cardinality(@keys::text[]), 0) = 0 OR n.key = ANY(@keys::text[]))
ORDER BY (n.attrs->>'complexity')::integer * (c.attrs->>'commits')::integer DESC, n.key COLLATE "C"
LIMIT @max_rows;

-- How many counted commits changed a file, from its churn node (rounded
-- down to a power of two); 0 without one.
-- name: CodeFileChurn :one
SELECT coalesce((SELECT (attrs->>'commits')::integer FROM code_nodes
  WHERE graph_id = @graph_id AND key = 'churn:' || @path::text AND kind = 'churn'), 0)::integer AS commits;

-- The planning file isn't counted: the stored report is every reader's,
-- and a private project's nodes are not.
-- name: CodeNodeKindCounts :many
SELECT kind, count(*)::bigint AS nodes FROM code_nodes WHERE graph_id = @graph_id AND file_path <> '.hagane/planning'
GROUP BY kind ORDER BY 2 DESC;

-- What extraction could not resolve, per language (graph_report): files,
-- call edges, calls whose target is unknown (file attrs.unresolved_calls),
-- declarations named by calls that were not linked (attrs.unlinked_calls),
-- and relative imports that matched no file (attrs.unresolved_imports).
-- name: CodeResolutionByLanguage :many
WITH n AS (
  SELECT coalesce(x.language, '') AS language,
         count(*) FILTER (WHERE x.kind = 'file') AS files,
         coalesce(sum((x.attrs->>'unresolved_calls')::bigint) FILTER (WHERE x.kind = 'file'), 0) AS unresolved_calls,
         count(*) FILTER (WHERE x.attrs->>'unlinked_calls' IS NOT NULL) AS unlinked_nodes,
         coalesce(sum((x.attrs->>'unresolved_imports')::bigint) FILTER (WHERE x.kind = 'file'), 0) AS unresolved_imports
  FROM code_nodes x WHERE x.graph_id = @graph_id GROUP BY 1
), c AS (
  SELECT coalesce(a.language, '') AS language, count(*) AS calls
  FROM code_edges e JOIN code_nodes a ON a.id = e.src
  WHERE e.graph_id = @graph_id AND e.kind = 'calls' GROUP BY 1
)
SELECT n.language::text AS language, n.files::bigint AS files, coalesce(c.calls, 0)::bigint AS calls,
       n.unresolved_calls::bigint AS unresolved_calls, n.unlinked_nodes::bigint AS unlinked_nodes,
       n.unresolved_imports::bigint AS unresolved_imports
FROM n LEFT JOIN c ON c.language = n.language
WHERE n.files > 0 OR c.calls > 0
ORDER BY 4 DESC, 3 DESC, 1;

-- name: CodeEdgeKindCounts :many
SELECT kind, provenance, count(*)::bigint AS edges FROM code_edges WHERE graph_id = @graph_id
  AND origin_path <> '.hagane/planning'
GROUP BY kind, provenance ORDER BY 3 DESC;

-- name: CodeFileCount :one
SELECT count(DISTINCT file_path)::bigint FROM code_nodes WHERE graph_id = @graph_id AND file_path <> '.hagane/planning';

-- The kinds of the graph's edges that the caller sees.
-- name: VisibleCodeEdgeKinds :many
SELECT DISTINCT kind FROM code_edges WHERE graph_id = @graph_id;

-- name: PresentCodeEdgeKinds :many
SELECT DISTINCT kind FROM code_edges WHERE graph_id = @graph_id AND kind = ANY(@kinds::text[]);

-- Communities, largest first: size, files and the directory most of their
-- nodes live in. @communities narrows to given communities (empty means all).
-- name: CodeCommunities :many
SELECT community::integer AS community, count(*)::bigint AS size, count(DISTINCT file_path)::bigint AS files,
       (mode() WITHIN GROUP (ORDER BY CASE WHEN strpos(file_path, '/') > 0
                                           THEN regexp_replace(file_path, '/[^/]*$', '') ELSE '.' END))::text AS directory
FROM code_nodes
WHERE graph_id = @graph_id AND community IS NOT NULL
  AND (cardinality(@communities::integer[]) = 0 OR community = ANY(@communities::integer[]))
GROUP BY community
ORDER BY size DESC, community
LIMIT @max_rows;

-- The most-connected members of each given community, @per each, files
-- excluded.
-- name: CodeCommunityTop :many
SELECT community::integer AS community, key, name, file_path
FROM (SELECT community, key, name, file_path, row_number() OVER (PARTITION BY community ORDER BY degree DESC, key) AS rn
      FROM code_nodes
      WHERE graph_id = @graph_id AND community = ANY(@communities::integer[]) AND kind <> 'file') t
WHERE rn <= @per::bigint
ORDER BY community, rn;

-- name: CodeCommunityMembers :many
SELECT * FROM code_nodes
WHERE graph_id = @graph_id AND community = @community::integer
ORDER BY degree DESC, key
LIMIT @max_rows;

-- Edges between a community and each other community, either direction.
-- name: CodeCommunityLinks :many
SELECT other::integer AS community, count(*)::bigint AS edges
FROM (SELECT b.community AS other
      FROM code_nodes a JOIN code_edges e ON e.src = a.id JOIN code_nodes b ON b.id = e.dst
      WHERE a.graph_id = @graph_id AND a.community = @community::integer AND b.community <> @community::integer
      UNION ALL
      SELECT a.community
      FROM code_nodes b JOIN code_edges e ON e.dst = b.id JOIN code_nodes a ON a.id = e.src
      WHERE b.graph_id = @graph_id AND b.community = @community::integer AND a.community <> @community::integer) l
GROUP BY other
ORDER BY edges DESC, other
LIMIT @max_rows;

-- Sum of node degrees per community, for the report's null model.
-- name: CodeCommunityStrengths :many
SELECT community::integer AS community, sum(degree)::bigint AS strength
FROM code_nodes
WHERE graph_id = @graph_id AND community IS NOT NULL
GROUP BY community;

-- Edges between each pair of communities, lower community first.
-- name: CodeCommunityPairs :many
SELECT least(a.community, b.community)::integer AS a, greatest(a.community, b.community)::integer AS b,
       count(*)::bigint AS edges
FROM code_edges e JOIN code_nodes a ON a.id = e.src JOIN code_nodes b ON b.id = e.dst
WHERE e.graph_id = @graph_id AND a.community <> b.community AND NOT (e.kind = ANY(@exclude_kinds::text[]))
GROUP BY 1, 2;

-- The edges joining given community pairs (@pair_a[i] < @pair_b[i]).
-- name: CodeEdgesBetweenCommunities :many
SELECT e.kind, e.provenance, e.confidence, e.origin_path, e.line, sqlc.embed(a), sqlc.embed(b)
FROM code_edges e JOIN code_nodes a ON a.id = e.src JOIN code_nodes b ON b.id = e.dst
JOIN (SELECT unnest(@pair_a::integer[]) AS pa, unnest(@pair_b::integer[]) AS pb) p
  ON p.pa = least(a.community, b.community) AND p.pb = greatest(a.community, b.community)
WHERE e.graph_id = @graph_id AND NOT (e.kind = ANY(@exclude_kinds::text[]))
ORDER BY a.key, b.key, e.kind
LIMIT @max_rows;

-- The degree at a percentile of the graph's nodes, for graph_query's hub
-- cut-off.
-- name: CodeDegreePercentile :one
SELECT coalesce(percentile_disc(@fraction::float8) WITHIN GROUP (ORDER BY degree), 0)::integer
FROM code_nodes WHERE graph_id = @graph_id;

-- Staged ingests (migration 00018).

-- Import edges with their ends, for cycle detection.
-- name: CodeImportEdges :many
SELECT a.key AS src_key, a.attrs AS src_attrs, a.language AS src_language, b.key AS dst_key, e.origin_path, e.line
FROM code_edges e JOIN code_nodes a ON a.id = e.src JOIN code_nodes b ON b.id = e.dst
WHERE e.graph_id = @graph_id AND e.kind = 'imports';

-- Which package each file belongs to (Go), for cycles between packages.
-- name: CodePackageFiles :many
SELECT p.key AS package_key, f.key AS file_key
FROM code_edges e JOIN code_nodes p ON p.id = e.src JOIN code_nodes f ON f.id = e.dst
WHERE e.graph_id = @graph_id AND e.kind = 'contains' AND p.kind = 'package' AND f.kind = 'file';

-- Nodes added, removed or changed (kind or signature) from graph @base to
-- graph @head, matched by key, by file then key.
-- name: CodeNodeDiff :many
SELECT coalesce(h.key, b.key)::text AS key, coalesce(h.kind, b.kind)::text AS kind,
       coalesce(h.file_path, b.file_path)::text AS file_path,
       (CASE WHEN b.id IS NULL THEN 'added' WHEN h.id IS NULL THEN 'removed' ELSE 'changed' END)::text AS change,
       b.signature AS old_signature, h.signature AS new_signature
FROM (SELECT id, key, kind, file_path, signature FROM code_nodes WHERE graph_id = @base::uuid AND file_path <> '.hagane/planning') b
FULL JOIN (SELECT id, key, kind, file_path, signature FROM code_nodes WHERE graph_id = @head::uuid AND file_path <> '.hagane/planning') h ON h.key = b.key
WHERE b.id IS NULL OR h.id IS NULL OR h.kind <> b.kind OR h.signature IS DISTINCT FROM b.signature
ORDER BY 3, 1
LIMIT @max_rows;

-- Node changes per file, most changed first.
-- name: CodeNodeDiffFiles :many
SELECT coalesce(h.file_path, b.file_path)::text AS file_path,
       count(*) FILTER (WHERE b.id IS NULL)::bigint AS added,
       count(*) FILTER (WHERE h.id IS NULL)::bigint AS removed,
       count(*) FILTER (WHERE b.id IS NOT NULL AND h.id IS NOT NULL)::bigint AS changed
FROM (SELECT id, key, kind, file_path, signature FROM code_nodes WHERE graph_id = @base::uuid AND file_path <> '.hagane/planning') b
FULL JOIN (SELECT id, key, kind, file_path, signature FROM code_nodes WHERE graph_id = @head::uuid AND file_path <> '.hagane/planning') h ON h.key = b.key
WHERE b.id IS NULL OR h.id IS NULL OR h.kind <> b.kind OR h.signature IS DISTINCT FROM b.signature
GROUP BY 1
ORDER BY count(*) DESC, 1;

-- Edges added and removed from @base to @head, matched by (source key,
-- kind, target key). contains and method edges follow from node changes
-- and are left out, as are the worker's similarity edges and change pairs
-- (which shift with history, not code). rewired marks an edge between nodes present in both
-- graphs: a new or dropped connection in existing code. Those come first.
-- name: CodeEdgeDiff :many
WITH b AS (SELECT s.key AS src, e.kind, d.key AS dst, e.origin_path, e.line, e.provenance
           FROM code_edges e JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst
           WHERE e.graph_id = @base::uuid AND e.kind NOT IN ('contains', 'method', 'semantically_similar_to', 'changes_with', 'member', 'documents', 'documented_in')
             AND e.origin_path <> '.hagane/planning'),
     h AS (SELECT s.key AS src, e.kind, d.key AS dst, e.origin_path, e.line, e.provenance
           FROM code_edges e JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst
           WHERE e.graph_id = @head::uuid AND e.kind NOT IN ('contains', 'method', 'semantically_similar_to', 'changes_with', 'member', 'documents', 'documented_in')
             AND e.origin_path <> '.hagane/planning'),
     changes AS (
       SELECT 'added'::text AS change, h.src, h.kind, h.dst, h.origin_path, h.line, h.provenance,
              (EXISTS (SELECT 1 FROM code_nodes n WHERE n.graph_id = @base::uuid AND n.key = h.src)
               AND EXISTS (SELECT 1 FROM code_nodes n WHERE n.graph_id = @base::uuid AND n.key = h.dst)) AS rewired
       FROM h WHERE NOT EXISTS (SELECT 1 FROM b WHERE b.src = h.src AND b.kind = h.kind AND b.dst = h.dst)
       UNION ALL
       SELECT 'removed'::text, b.src, b.kind, b.dst, b.origin_path, b.line, b.provenance,
              (EXISTS (SELECT 1 FROM code_nodes n WHERE n.graph_id = @head::uuid AND n.key = b.src)
               AND EXISTS (SELECT 1 FROM code_nodes n WHERE n.graph_id = @head::uuid AND n.key = b.dst))
       FROM b WHERE NOT EXISTS (SELECT 1 FROM h WHERE h.src = b.src AND h.kind = b.kind AND h.dst = b.dst))
SELECT change, src, kind, dst, origin_path, line, provenance, rewired, count(*) OVER (PARTITION BY change, rewired) AS total
FROM changes
ORDER BY rewired DESC, change, origin_path, src, kind, dst
LIMIT @max_rows;

-- Totals for CodeEdgeDiff, by change and rewired.
-- name: CodeEdgeDiffCounts :many
WITH b AS (SELECT s.key AS src, e.kind, d.key AS dst, e.origin_path, e.line, e.provenance
           FROM code_edges e JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst
           WHERE e.graph_id = @base::uuid AND e.kind NOT IN ('contains', 'method', 'semantically_similar_to', 'changes_with', 'member', 'documents', 'documented_in')
             AND e.origin_path <> '.hagane/planning'),
     h AS (SELECT s.key AS src, e.kind, d.key AS dst, e.origin_path, e.line, e.provenance
           FROM code_edges e JOIN code_nodes s ON s.id = e.src JOIN code_nodes d ON d.id = e.dst
           WHERE e.graph_id = @head::uuid AND e.kind NOT IN ('contains', 'method', 'semantically_similar_to', 'changes_with', 'member', 'documents', 'documented_in')
             AND e.origin_path <> '.hagane/planning'),
     changes AS (
       SELECT 'added'::text AS change, h.src, h.kind, h.dst, h.origin_path, h.line, h.provenance,
              (EXISTS (SELECT 1 FROM code_nodes n WHERE n.graph_id = @base::uuid AND n.key = h.src)
               AND EXISTS (SELECT 1 FROM code_nodes n WHERE n.graph_id = @base::uuid AND n.key = h.dst)) AS rewired
       FROM h WHERE NOT EXISTS (SELECT 1 FROM b WHERE b.src = h.src AND b.kind = h.kind AND b.dst = h.dst)
       UNION ALL
       SELECT 'removed'::text, b.src, b.kind, b.dst, b.origin_path, b.line, b.provenance,
              (EXISTS (SELECT 1 FROM code_nodes n WHERE n.graph_id = @head::uuid AND n.key = b.src)
               AND EXISTS (SELECT 1 FROM code_nodes n WHERE n.graph_id = @head::uuid AND n.key = b.dst))
       FROM b WHERE NOT EXISTS (SELECT 1 FROM h WHERE h.src = b.src AND h.kind = b.kind AND h.dst = b.dst))
SELECT change, rewired, count(*)::bigint AS edges FROM changes GROUP BY 1, 2;

-- Ingest history for graph_diff with since (migration 00019): the latest
-- ingest of a commit (full SHA or a prefix).
-- name: FindCodeGraphCommit :many
SELECT id, commit_sha, state_version, extractor, ingested_at FROM code_graph_commits
WHERE graph_id = @graph_id AND commit_sha LIKE @prefix::text
ORDER BY state_version DESC NULLS LAST, ingested_at DESC
LIMIT 10;

-- The ingests after @after, oldest first.
-- name: CodeGraphCommitsAfter :many
SELECT id, commit_sha, state_version, extractor, full_extract, nodes_added, nodes_removed, nodes_changed,
       edges_added, edges_removed, changes_truncated, ingested_at
FROM code_graph_commits
WHERE graph_id = @graph_id AND state_version > @after::bigint
ORDER BY state_version;

-- name: CodeGraphChangesOf :many
SELECT c.state_version, ch.seq, ch.change, ch.item, ch.kind, ch.key, ch.dst_key, ch.file_path, ch.provenance,
       ch.line, ch.fields
FROM code_graph_changes ch JOIN code_graph_commits c ON c.id = ch.commit_id
WHERE ch.graph_id = @graph_id AND ch.commit_id = ANY(@commits::uuid[])
ORDER BY c.state_version, ch.seq;

-- name: CodeNodesByKeys :many
SELECT key, kind, file_path, signature FROM code_nodes WHERE graph_id = @graph_id AND key = ANY(@keys::text[]);

-- Similarity edges (graph worker, migration 00020). Graphs whose newest
-- embedding for @model is newer than their last pass and older than
-- @quiet, so a graph still being embedded is not recomputed repeatedly.
-- name: DueSimilarityGraphs :many
SELECT g.id, m.latest::timestamptz AS latest
FROM code_graphs g
CROSS JOIN LATERAL (SELECT max(e.updated_at) AS latest FROM code_node_embeddings e
                    WHERE e.model = @model AND e.graph_id = g.id) m
WHERE m.latest IS NOT NULL AND m.latest < now() - make_interval(secs => @quiet_seconds::float8)
  AND (g.similarity_at IS NULL OR m.latest > g.similarity_at)
ORDER BY m.latest
LIMIT @max_rows;

-- name: LockCodeGraphForSimilarity :one
SELECT id FROM code_graphs WHERE id = @id FOR UPDATE SKIP LOCKED;

-- Declarations with an embedding for @model, tests and generated code
-- left out, in key order.
-- name: SimilarityCandidates :many
SELECT n.id, n.key, n.file_path, n.org_id, n.repo_id, e.embedding
FROM code_nodes n JOIN code_node_embeddings e ON e.node_id = n.id AND e.model = @model
WHERE n.graph_id = @graph_id AND n.kind = ANY(@kinds::text[])
  AND NOT coalesce((n.attrs->>'test')::boolean, false) AND NOT coalesce((n.attrs->>'generated')::boolean, false)
ORDER BY n.key;

-- name: CountSimilarityCandidates :one
SELECT count(*)::bigint FROM code_nodes n JOIN code_node_embeddings e ON e.node_id = n.id AND e.model = @model
WHERE n.graph_id = @graph_id AND n.kind = ANY(@kinds::text[])
  AND NOT coalesce((n.attrs->>'test')::boolean, false) AND NOT coalesce((n.attrs->>'generated')::boolean, false);

-- name: SimilarityEdges :many
SELECT id, src, dst, confidence FROM code_edges WHERE graph_id = @graph_id AND kind = 'semantically_similar_to';

-- name: DeleteSimilarityEdges :execrows
DELETE FROM code_edges WHERE id = ANY(@ids::uuid[]) AND kind = 'semantically_similar_to';

-- name: InsertSimilarityEdges :execrows
INSERT INTO code_edges (org_id, repo_id, graph_id, src, dst, kind, provenance, confidence, origin_path, reference)
SELECT @org_id, @repo_id, @graph_id, u.src, u.dst, 'semantically_similar_to', 'inferred', u.confidence, u.origin_path,
       (@org_id::uuid IS NOT DISTINCT FROM cb_reference_org())
FROM (SELECT unnest(@srcs::uuid[]) AS src, unnest(@dsts::uuid[]) AS dst, unnest(@confidences::smallint[]) AS confidence,
             unnest(@origin_paths::text[]) AS origin_path) u
ON CONFLICT (graph_id, src, dst, kind, reference) DO NOTHING;

-- name: SetCodeGraphSimilarityAt :exec
UPDATE code_graphs SET similarity_at = @similarity_at WHERE id = @id;

-- Files that change together (co-change.md) with the given files: through
-- a change_pair node (history), or a direct changes_with edge between two
-- file nodes (a codeboard:mirrors mark, in either direction).
-- name: CodeChangePartners :many
SELECT f.file_path AS path, o.file_path AS partner, e2.provenance, e2.confidence
FROM code_nodes f
JOIN code_edges e1 ON e1.graph_id = f.graph_id AND e1.dst = f.id AND e1.kind = 'changes_with'
JOIN code_nodes p ON p.id = e1.src AND p.kind = 'change_pair'
JOIN code_edges e2 ON e2.graph_id = f.graph_id AND e2.src = p.id AND e2.kind = 'changes_with' AND e2.dst <> f.id
JOIN code_nodes o ON o.id = e2.dst
WHERE f.graph_id = @graph_id::uuid AND f.kind = 'file' AND f.file_path = ANY(@paths::text[])
UNION
SELECT f.file_path, o.file_path, e.provenance, e.confidence
FROM code_nodes f
JOIN code_edges e ON e.graph_id = f.graph_id AND e.kind = 'changes_with' AND (e.src = f.id OR e.dst = f.id)
JOIN code_nodes o ON o.id = CASE WHEN e.src = f.id THEN e.dst ELSE e.src END AND o.kind = 'file'
WHERE f.graph_id = @graph_id::uuid AND f.kind = 'file' AND f.file_path = ANY(@paths::text[])
ORDER BY 1, 4 DESC, 2;

-- Documents describing the given files, and files the given documents
-- describe (doc-history-links.md): through a doc_link node (history), or a
-- references edge from a document's node to a node of the file (named).
-- asked says which side was among @paths.
-- name: CodeDocLinks :many
SELECT f.file_path AS file, d.file_path AS document, coalesce(p.attrs->>'rule', '')::text AS rule,
       e1.provenance, e1.confidence, 'file'::text AS asked
FROM code_nodes f
JOIN code_edges e1 ON e1.graph_id = f.graph_id AND e1.dst = f.id AND e1.kind = 'documents'
JOIN code_nodes p ON p.id = e1.src AND p.kind = 'doc_link'
JOIN code_edges e2 ON e2.graph_id = f.graph_id AND e2.src = p.id AND e2.kind = 'documented_in'
JOIN code_nodes d ON d.id = e2.dst
WHERE f.graph_id = @graph_id::uuid AND f.kind = 'file' AND f.file_path = ANY(@paths::text[])
UNION ALL
SELECT f.file_path, d.file_path, coalesce(p.attrs->>'rule', '')::text, e1.provenance, e1.confidence, 'document'::text
FROM code_nodes d
JOIN code_edges e2 ON e2.graph_id = d.graph_id AND e2.dst = d.id AND e2.kind = 'documented_in'
JOIN code_nodes p ON p.id = e2.src AND p.kind = 'doc_link'
JOIN code_edges e1 ON e1.graph_id = d.graph_id AND e1.src = p.id AND e1.kind = 'documents'
JOIN code_nodes f ON f.id = e1.dst
WHERE d.graph_id = @graph_id::uuid AND d.kind = 'file' AND d.file_path = ANY(@paths::text[])
UNION ALL
SELECT t.file_path, s.file_path, 'named'::text,
       (array_agg(e.provenance ORDER BY e.confidence DESC, e.provenance))[1], max(e.confidence), 'file'::text
FROM code_nodes t
JOIN code_edges e ON e.graph_id = t.graph_id AND e.dst = t.id AND e.kind = 'references'
JOIN code_nodes s ON s.id = e.src AND s.language = ANY('{markdown,mdoc,drawio}'::text[])
WHERE t.graph_id = @graph_id::uuid AND t.file_path = ANY(@paths::text[])
  AND coalesce(t.language, '') <> ALL('{markdown,mdoc,drawio}'::text[])
GROUP BY t.file_path, s.file_path
UNION ALL
SELECT t.file_path, s.file_path, 'named'::text,
       (array_agg(e.provenance ORDER BY e.confidence DESC, e.provenance))[1], max(e.confidence), 'document'::text
FROM code_nodes s
JOIN code_edges e ON e.graph_id = s.graph_id AND e.src = s.id AND e.kind = 'references'
JOIN code_nodes t ON t.id = e.dst AND coalesce(t.language, '') <> ALL('{markdown,mdoc,drawio}'::text[])
  AND t.kind <> 'dependency'
WHERE s.graph_id = @graph_id::uuid AND s.file_path = ANY(@paths::text[])
  AND s.language = ANY('{markdown,mdoc,drawio}'::text[])
GROUP BY t.file_path, s.file_path
ORDER BY 6, 1, 5 DESC, 2
LIMIT 1000;

-- Change impact (graph_impact). Nodes of the given files, and the package
-- nodes that contain any of those files (Go importers import packages).
-- name: CodeNodesInFiles :many
SELECT * FROM code_nodes WHERE graph_id = @graph_id::uuid AND file_path = ANY(@paths::text[])
UNION
SELECT p.* FROM code_nodes p JOIN code_edges e ON e.src = p.id JOIN code_nodes f ON f.id = e.dst
WHERE p.graph_id = @graph_id::uuid AND p.kind = 'package' AND e.kind = 'contains' AND f.kind = 'file'
  AND f.file_path = ANY(@paths::text[]);

-- name: CodeNodesByKeysFull :many
SELECT * FROM code_nodes WHERE graph_id = @graph_id AND key = ANY(@keys::text[]);

-- One level of a backwards walk: the sources of dependency edges into @ids.
-- name: CodeDependentIDs :many
SELECT DISTINCT e.src FROM code_edges e
WHERE e.graph_id = @graph_id AND e.dst = ANY(@ids::uuid[]) AND e.kind = ANY(@kinds::text[]);

-- Graph worker metrics: graphs waiting for analytics, and how long the
-- oldest has waited (codeboard_graph role).
-- name: CodeGraphsDueStats :one
SELECT count(*)::bigint AS due,
       coalesce(extract(epoch FROM now() - min(updated_at)), 0)::float8 AS oldest_seconds
FROM code_graphs WHERE analytics_due;

-- Change log retention (migration 00021).
-- name: CodeChangeLogRetentionDays :one
SELECT retention_days FROM code_change_log_settings;

-- name: PruneCodeGraphChanges :one
SELECT cb_prune_code_graph_changes(@max_rows::integer)::bigint AS pruned;

-- Mixed-direction paths (graph_path): one step of a breadth-first search
-- from a frontier, along its outgoing or incoming edges. An empty kinds
-- list follows every kind but those in skip.
-- name: CodePathEdgesFrom :many
SELECT src, dst, kind FROM code_edges
WHERE graph_id = @graph_id::uuid AND src = ANY(@ids::uuid[])
  AND (cardinality(@kinds::text[]) = 0 OR kind = ANY(@kinds::text[])) AND kind <> ALL(@skip::text[]);

-- name: CodePathEdgesTo :many
SELECT src, dst, kind FROM code_edges
WHERE graph_id = @graph_id::uuid AND dst = ANY(@ids::uuid[])
  AND (cardinality(@kinds::text[]) = 0 OR kind = ANY(@kinds::text[])) AND kind <> ALL(@skip::text[]);

-- Monitors (monitors.go): one step from a frontier along edges of @kinds,
-- with the kind of the node at the other end, to find metrics, the code
-- defining them and the alerts, recording rules and panels watching them.
-- name: CodeMonitorEdgesFrom :many
SELECT e.src, e.dst, e.kind, n.kind AS node_kind
FROM code_edges e JOIN code_nodes n ON n.id = e.dst
WHERE e.graph_id = @graph_id::uuid AND e.src = ANY(@ids::uuid[]) AND e.kind = ANY(@kinds::text[]);

-- name: CodeMonitorEdgesTo :many
SELECT e.src, e.dst, e.kind, n.kind AS node_kind
FROM code_edges e JOIN code_nodes n ON n.id = e.src
WHERE e.graph_id = @graph_id::uuid AND e.dst = ANY(@ids::uuid[]) AND e.kind = ANY(@kinds::text[]);

-- Groups (hyperedges, groups.go): the groups a node of @ids, or the file
-- node of a path in @paths, is a member of, flows first.
-- name: CodeGroupsOf :many
SELECT DISTINCT g.id, g.key, g.kind, g.name, g.attrs
FROM code_edges m
JOIN code_nodes g ON g.id = m.src
JOIN code_nodes n ON n.id = m.dst
WHERE m.graph_id = @graph_id::uuid AND m.kind = 'member'
  AND (n.id = ANY(@ids::uuid[]) OR (n.kind = 'file' AND n.file_path = ANY(@paths::text[])))
ORDER BY g.kind DESC, g.key
LIMIT @max_rows;

-- name: CodeGroupMembers :many
SELECT m.src AS group_id, n.key, n.kind, n.file_path
FROM code_edges m JOIN code_nodes n ON n.id = m.dst
WHERE m.graph_id = @graph_id::uuid AND m.kind = 'member' AND m.src = ANY(@groups::uuid[])
ORDER BY n.key;

-- name: DeleteCodeExternalRefsByOrigin :execrows
DELETE FROM code_external_refs WHERE graph_id = @graph_id AND origin_path = ANY(@paths::text[]);

-- name: DeleteCodeExternalRefsOfGraph :execrows
DELETE FROM code_external_refs WHERE graph_id = @graph_id;

-- Parallel arrays, one element per row, as InsertCodeEdges.
-- name: InsertCodeExternalRefs :execrows
INSERT INTO code_external_refs (org_id, repo_id, graph_id, src, kind, ecosystem, package, version,
                                target_key, origin_path, line, bound_node, src_reference)
SELECT @org_id, @repo_id, @graph_id, u.src, u.kind, u.ecosystem, u.package, u.version, u.target_key,
       u.origin_path, NULLIF(u.line, 0), NULLIF(u.bound, '00000000-0000-0000-0000-000000000000'::uuid),
       (@org_id::uuid IS NOT DISTINCT FROM cb_reference_org())
FROM (SELECT unnest(@srcs::uuid[]) AS src, unnest(@kinds::text[]) AS kind,
             unnest(@ecosystems::text[]) AS ecosystem, unnest(@packages::text[]) AS package,
             unnest(@versions::text[]) AS version, unnest(@target_keys::text[]) AS target_key,
             unnest(@origin_paths::text[]) AS origin_path, unnest(@lines::integer[]) AS line,
             unnest(@bounds::uuid[]) AS bound) u
ON CONFLICT (graph_id, src, kind, ecosystem, package, target_key, bound_node) DO NOTHING;

-- How many nodes of each file are in each community, for comparing
-- declared components with discovered communities (graph_report).
-- name: CodeFileCommunities :many
SELECT file_path, community::integer AS community, count(*)::bigint AS nodes
FROM code_nodes WHERE graph_id = @graph_id AND community IS NOT NULL
GROUP BY file_path, community;

-- The complexity of the given nodes that have one, for comparing
-- hotspots between branches (graph_diff).
-- name: CodeComplexities :many
SELECT key, (attrs->>'complexity')::integer AS complexity
FROM code_nodes WHERE graph_id = @graph_id AND key = ANY(@keys::text[]) AND attrs ? 'complexity';

-- The package nodes of Cargo manifests, for mapping Rust files to their
-- crates (crate: rule patterns).
-- name: CodeCargoPackages :many
SELECT key, file_path FROM code_nodes
WHERE graph_id = @graph_id AND kind = 'package' AND (file_path = 'Cargo.toml' OR file_path LIKE '%/Cargo.toml');

-- File nodes with standard library imports (attrs.std_imports), for
-- std: rule patterns (codegraph.StdEcosystems names the languages).
-- name: CodeStdImports :many
SELECT key, file_path, coalesce(language, '')::text AS language, attrs FROM code_nodes
WHERE graph_id = @graph_id AND kind = 'file' AND attrs ? 'std_imports';
