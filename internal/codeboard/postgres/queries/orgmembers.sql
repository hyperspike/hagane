-- Organization membership (migration 00048, docs/decisions/portal-admin.md).
-- Every query runs as the acting principal unless noted; RLS lets members
-- read their organization's list and everyone read their own memberships.

-- name: ListOwnOrgMemberships :many
-- The acting principal's memberships, any status, with the organization's
-- root scope where it is readable (an active member with a grant).
SELECT om.org_id, om.status, om.source, om.handle, om.added_at,
       coalesce(s.path, '')::text AS org_path, coalesce(s.name, '')::text AS org_name
FROM org_members om
LEFT JOIN scopes s ON s.id = om.org_id
WHERE om.principal_id = cb_principal()
ORDER BY s.path NULLS LAST, om.org_id;

-- name: GetOrgMember :one
SELECT om.org_id, om.principal_id, om.status, om.source, om.handle, om.added_by, om.added_at, om.updated_at,
       p.kind, p.display_name, p.disabled_at
FROM org_members om JOIN principals p ON p.id = om.principal_id
WHERE om.org_id = @org_id AND om.principal_id = @principal_id;

-- name: ListOrgMembers :many
-- An organization's members, filtered by status (empty: any) and by a
-- case-insensitive substring of the display name or handle (empty: all).
SELECT om.org_id, om.principal_id, om.status, om.source, om.handle, om.added_by, om.added_at, om.updated_at,
       p.kind, p.display_name, p.disabled_at
FROM org_members om JOIN principals p ON p.id = om.principal_id
WHERE om.org_id = @org_id
  AND (@status::text = '' OR om.status = @status::text)
  AND (@search::text = '' OR p.display_name ILIKE '%' || @search::text || '%'
       OR om.handle ILIKE '%' || @search::text || '%')
ORDER BY p.display_name, om.principal_id
LIMIT @max_rows;

-- name: MyOrgs :many
-- The acting principal's memberships with root path and name, whichever
-- organization the transaction acts in (migration 00049).
SELECT org_id::uuid, path::text, name::text, status::text, coalesce(handle, '')::text AS handle FROM cb_my_orgs();

-- name: OwnOrgMemberStatus :one
-- The acting principal's membership status in one organization, '' when
-- it has none (credential checks: a token works only for an active member).
SELECT coalesce((SELECT om.status FROM org_members om
                 WHERE om.org_id = @org_id AND om.principal_id = cb_principal()), '')::text AS status;
