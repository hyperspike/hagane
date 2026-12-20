-- Findings imported from SARIF (migration 00058,
-- docs/decisions/code-graph-findings.md). RLS limits them to writers of
-- the scope.

-- name: DeleteToolFindings :execrows
DELETE FROM code_findings WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref AND tool = @tool;

-- name: InsertFindings :execrows
-- One upload's findings for one tool, as parallel arrays. (COPY is not
-- allowed under row-level security.)
INSERT INTO code_findings (org_id, scope_id, repo, ref, found_commit, tool, tool_version, uploaded_by, rule_id, severity,
                           category, path, start_line, end_line, node_key, message, fingerprint, suppressed, first_seen_commit)
SELECT @org_id, @scope_id, @repo, @ref, @found_commit, @tool, @tool_version, @uploaded_by,
       unnest(@rule_ids::text[]), unnest(@severities::text[]), unnest(@categories::text[]), unnest(@paths::text[]),
       unnest(@start_lines::integer[]), unnest(@end_lines::integer[]), nullif(unnest(@node_keys::text[]), ''),
       unnest(@messages::text[]), unnest(@fingerprints::text[]), unnest(@suppressed::boolean[]),
       unnest(@first_seen_commits::text[]);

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

-- name: DeleteBranchFindingUploads :execrows
-- And its findings history (changes go with their uploads).
DELETE FROM code_finding_uploads WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref;

-- name: ToolFindings :many
-- A tool's findings on a branch, before an upload replaces them.
SELECT * FROM code_findings WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref AND tool = @tool;

-- name: ToolUploaded :one
SELECT EXISTS (SELECT 1 FROM code_finding_uploads
               WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref AND tool = @tool)::boolean AS uploaded;

-- name: InsertFindingUpload :one
INSERT INTO code_finding_uploads (org_id, scope_id, repo, ref, tool, commit_sha, findings, introduced, fixed, baseline, uploaded_by)
VALUES (@org_id, @scope_id, @repo, @ref, @tool, @commit_sha, @findings, @introduced, @fixed, @baseline, @uploaded_by)
RETURNING id;

-- name: InsertFindingChanges :execrows
INSERT INTO code_finding_changes (upload_id, org_id, scope_id, change, fingerprint, rule_id, severity, category, path,
                                  start_line, node_key, message, suppressed)
SELECT @upload_id, @org_id, @scope_id, unnest(@changes::text[]), unnest(@fingerprints::text[]), unnest(@rule_ids::text[]),
       unnest(@severities::text[]), unnest(@categories::text[]), unnest(@paths::text[]), unnest(@start_lines::integer[]),
       nullif(unnest(@node_keys::text[]), ''), unnest(@messages::text[]), unnest(@suppressed::boolean[]);

-- name: PruneFindingUploads :execrows
-- Delete a tool's uploads on a branch older than its latest @older + 1.
DELETE FROM code_finding_uploads d
WHERE d.scope_id = @scope_id AND d.repo = @repo AND d.ref = @ref AND d.tool = @tool
  AND d.id < coalesce((SELECT u.id FROM code_finding_uploads u
                     WHERE u.scope_id = @scope_id AND u.repo = @repo AND u.ref = @ref AND u.tool = @tool
                     ORDER BY u.id DESC LIMIT 1 OFFSET @older::integer), 0);

-- name: BranchFindingUploads :many
-- A branch's logged uploads, oldest first.
SELECT id, tool, commit_sha, baseline, uploaded_at FROM code_finding_uploads
WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref
ORDER BY id;

-- name: FindingChangesAfter :many
-- The changes of a tool's uploads on a branch after upload @after, oldest
-- first.
SELECT c.*, u.tool, u.commit_sha FROM code_finding_changes c
JOIN code_finding_uploads u ON u.id = c.upload_id
WHERE u.scope_id = @scope_id AND u.repo = @repo AND u.ref = @ref AND u.tool = @tool AND u.id > @after::bigint
ORDER BY u.id, c.fingerprint
LIMIT @max_rows;

-- name: BranchFindings :many
-- A branch's findings, for comparing two branches.
SELECT * FROM code_findings WHERE scope_id = @scope_id AND repo = @repo AND ref = @ref
ORDER BY tool, fingerprint
LIMIT @max_rows;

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

-- name: FindingStyleEnabled :one
-- Whether the scope stores style findings (migration 00060).
SELECT EXISTS (SELECT 1 FROM scope_finding_style WHERE scope_id = @scope_id)::boolean AS enabled;

-- name: EnableFindingStyle :exec
INSERT INTO scope_finding_style (scope_id, org_id, enabled_by) VALUES (@scope_id, @org_id, @enabled_by)
ON CONFLICT (scope_id) DO NOTHING;

-- name: DisableFindingStyle :execrows
DELETE FROM scope_finding_style WHERE scope_id = @scope_id;

-- name: DeleteScopeStyleFindings :execrows
-- Turning style off drops the scope's stored style findings.
DELETE FROM code_findings WHERE scope_id = @scope_id AND category = 'style';
