-- Findings imported from SARIF (migration 00058,
-- docs/decisions/code-graph-findings.md). RLS limits them to writers of
-- the scope.

-- name: DeleteToolFindings :execrows
DELETE FROM code_findings WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref AND tool = @tool;

-- name: InsertFindings :execrows
-- One upload's findings for one tool, as parallel arrays. (COPY is not
-- allowed under row-level security.)
INSERT INTO code_findings (org_id, scope_id, repo, ref, found_commit, tool, tool_version, uploaded_by, rule_id, severity,
                           category, path, start_line, end_line, node_key, message, fingerprint, suppressed)
SELECT @org_id, @scope_id, @repo, @ref, @found_commit, @tool, @tool_version, @uploaded_by,
       unnest(@rule_ids::text[]), unnest(@severities::text[]), unnest(@categories::text[]), unnest(@paths::text[]),
       unnest(@start_lines::integer[]), unnest(@end_lines::integer[]), nullif(unnest(@node_keys::text[]), ''),
       unnest(@messages::text[]), unnest(@fingerprints::text[]), unnest(@suppressed::boolean[]);

-- name: ListFindings :many
SELECT * FROM code_findings
WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref
  AND (@path::text = '' OR path = @path::text OR path LIKE @path_prefix::text)
  AND (@node_key::text = '' OR node_key = @node_key::text)
  AND (@rule_id::text = '' OR rule_id = @rule_id::text)
  AND (@tool::text = '' OR tool = @tool::text)
  AND (@severity::text = '' OR severity = @severity::text)
  AND (@category::text = '' OR category = @category::text)
  AND (@include_suppressed::boolean OR NOT suppressed)
ORDER BY CASE severity WHEN 'error' THEN 0 WHEN 'warning' THEN 1 ELSE 2 END, path, start_line, id
LIMIT @max_rows;

-- name: FindingCounts :many
-- Unsuppressed findings per tool and rule, most first.
SELECT tool, rule_id, category, count(*)::integer AS n FROM code_findings
WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref AND NOT suppressed
GROUP BY tool, rule_id, category ORDER BY n DESC, tool, rule_id;

-- name: FindingsByKey :many
-- The findings todos cite, by tool and fingerprint.
SELECT * FROM code_findings
WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref
  AND (tool || '|' || fingerprint) = ANY(@keys::text[]);

-- name: GetTodoCheck :one
SELECT * FROM todo_checks WHERE todo_id = @todo_id;

-- name: UpsertTodoCheck :exec
INSERT INTO todo_checks (todo_id, org_id, scope_id, checked_commit, status, digest)
VALUES (@todo_id, @org_id, @scope_id, @checked_commit, @status, @digest)
ON CONFLICT (todo_id) DO UPDATE SET checked_commit = excluded.checked_commit, status = excluded.status,
    digest = excluded.digest, checked_at = now();

-- name: DeleteBranchFindings :execrows
-- Dropping a branch's graph drops its findings.
DELETE FROM code_findings WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref;

-- name: FindingsWithin :many
-- Unsuppressed findings inside the given declarations, or in the given
-- files, errors first.
SELECT * FROM code_findings
WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref AND NOT suppressed
  AND (node_key = ANY(@node_keys::text[]) OR path = ANY(@paths::text[]))
ORDER BY CASE severity WHEN 'error' THEN 0 WHEN 'warning' THEN 1 ELSE 2 END, path, start_line, id
LIMIT @max_rows;

-- name: FindingTotals :many
-- Unsuppressed findings by severity and category.
SELECT severity, category, count(*)::integer AS n FROM code_findings
WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref AND NOT suppressed
GROUP BY severity, category;

-- name: FindingNodeCounts :many
-- Declarations by how many unsuppressed findings they hold, most first;
-- with keys, only those declarations.
SELECT node_key::text AS node_key, count(*)::integer AS n,
       (count(*) FILTER (WHERE category = 'security'))::integer AS security
FROM code_findings
WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref AND NOT suppressed AND node_key IS NOT NULL
  AND (coalesce(cardinality(@keys::text[]), 0) = 0 OR node_key = ANY(@keys::text[]))
GROUP BY node_key ORDER BY n DESC, node_key
LIMIT @max_rows;
