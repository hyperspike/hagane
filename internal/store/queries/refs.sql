-- name: SetIssueRefs :exec
SELECT hagane_set_issue_refs(sqlc.arg(source)::uuid, sqlc.narg(comment)::uuid, sqlc.narg(review)::uuid, sqlc.narg(line)::uuid,
  sqlc.arg(owners)::text[], sqlc.arg(names)::text[],
  sqlc.arg(numbers)::bigint[], sqlc.arg(closing)::boolean[], sqlc.arg(at)::timestamptz);

-- name: RefLinks :many
-- ord counts from 1 through the arrays; a name the request can't read has no row.
SELECT l.ord::bigint AS ord, l.owner::text AS owner, l.repo::text AS repo, l.number::bigint AS number, l.kind::text AS kind, l.title::text AS title
FROM hagane_ref_links(sqlc.arg(repo_id)::uuid, sqlc.arg(owners)::text[], sqlc.arg(names)::text[], sqlc.arg(numbers)::bigint[]) AS l;

-- name: MentionedPeople :many
SELECT login FROM principals WHERE lower(login) = ANY(sqlc.arg(logins)::text[]) AND deleted_at IS NULL;

-- name: ClosingLinks :many
SELECT l.repository::text AS repository, l.number::bigint AS number, l.title::text AS title, l.state::text AS state, l.kind::text AS kind
FROM hagane_closing_links(sqlc.arg(issue_id)::uuid) AS l;

-- name: CloseIssues :many
SELECT x.issue_id::uuid AS issue_id, x.repo_id::uuid AS repo_id, x.number::bigint AS number, x.title::text AS title
FROM hagane_request_close_issues(sqlc.arg(pull)::uuid, sqlc.arg(repo_id)::uuid, sqlc.arg(numbers)::bigint[], sqlc.arg(via)::jsonb,
  sqlc.arg(at)::timestamptz) AS x;

-- name: WorkerCloseIssues :one
SELECT hagane_worker_close_issues(sqlc.arg(actor)::uuid, sqlc.narg(pull)::uuid, sqlc.arg(repo_id)::uuid, sqlc.arg(numbers)::bigint[],
  sqlc.arg(via)::jsonb, sqlc.arg(operation)::text, sqlc.arg(at)::timestamptz)::int AS closed;

-- name: PushDefaultBranch :one
SELECT hagane_push_default_branch(sqlc.arg(repo_id)::uuid, sqlc.arg(branch)::text)::boolean AS is_default;

-- name: MentionedTeams :many
-- names are org/slug, in lower case.
SELECT o.login AS org, t.slug FROM teams t JOIN orgs o ON o.id = t.org_id
WHERE lower(o.login) || '/' || t.slug = ANY(sqlc.arg(names)::text[]) AND t.deleted_at IS NULL;
