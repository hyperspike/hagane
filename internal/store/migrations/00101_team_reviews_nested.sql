-- +goose Up
-- A team's reviewers include the members of the teams below it (00014): a
-- review request to a team, or a CODEOWNERS line naming it, is answered by
-- any of them. Before, a parent team with no members of its own could be
-- asked for a review nobody could give. Ruleset bypass still takes a direct
-- member (hagane_ruleset_bypassed), so a new child team never widens who
-- may skip the rules.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_repo_team_members(rid uuid, tid uuid) RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  -- The team and the live teams below it (the tree is at most 8 deep; the
  -- bound only guards the recursion).
  WITH RECURSIVE below(team_id, n) AS (
    SELECT t.id, 1 FROM teams t JOIN repos r ON r.org_id = t.org_id AND r.id = rid
    WHERE t.id = tid AND t.deleted_at IS NULL
    UNION ALL
    SELECT c.id, below.n + 1 FROM below JOIN teams c ON c.parent_id = below.team_id AND c.deleted_at IS NULL
    WHERE below.n < 16
  )
  SELECT DISTINCT m.principal_id FROM below
  JOIN team_membership m ON m.team_id = below.team_id
  JOIN principals p ON p.id = m.principal_id AND p.deleted_at IS NULL
  WHERE 'repo.pulls.read' = ANY(hagane_request_repo_perms(rid))
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_repo_team_members(rid uuid, tid uuid) RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT m.principal_id FROM team_membership m
  JOIN teams t ON t.id = m.team_id AND t.deleted_at IS NULL
  JOIN repos r ON r.org_id = t.org_id AND r.id = rid
  JOIN principals p ON p.id = m.principal_id AND p.deleted_at IS NULL
  WHERE m.team_id = tid AND 'repo.pulls.read' = ANY(hagane_request_repo_perms(rid))
$$;
-- +goose StatementEnd
