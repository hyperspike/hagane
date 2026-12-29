-- +goose Up
-- As on GitHub, the pull request permissions cover a pull request's
-- comments, labels, assignees, reactions and timeline, though they are
-- issue rows (00570 did a pull request's own row, number and events). On a
-- pull request (kind 'pull') the issue permission or its pull request
-- counterpart is enough:
--
--   repo.issues.read   or repo.pulls.read
--   repo.issues.create or repo.pulls.create
--   repo.issues.triage or repo.pulls.triage (new, the write role's)
--
-- On an issue only the issue permission counts. The repo's labels and
-- milestones, which issues and pull requests share, are read by either.
-- The server says the same for its operations (x-permission-pull).
-- Confidentiality (hagane_sees_issue, 00104/00193) is kept everywhere.

-- What does level on a row of kind: the issue permission, and on a pull
-- request its counterpart too.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_kind_perms(kind text, level text) RETURNS text[]
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN kind = 'pull' THEN CASE level
      WHEN 'read' THEN '{repo.issues.read,repo.pulls.read}'::text[]
      WHEN 'create' THEN '{repo.issues.create,repo.pulls.create}'::text[]
      WHEN 'triage' THEN '{repo.issues.triage,repo.pulls.triage}'::text[] END
    ELSE CASE level
      WHEN 'read' THEN '{repo.issues.read}'::text[]
      WHEN 'create' THEN '{repo.issues.create}'::text[]
      WHEN 'triage' THEN '{repo.issues.triage}'::text[] END END
$$;
-- +goose StatementEnd

-- Whether the request's permissions do level (read, create or triage) on
-- issue iid, by its kind. SECURITY DEFINER to read its kind past issues'
-- row security; confidentiality is the caller's to check
-- (hagane_sees_issue), as with hagane_request_reads_issue_events (00570).
-- +goose StatementBegin
CREATE FUNCTION hagane_request_on_issue(iid uuid, level text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT level IN ('read', 'create', 'triage') AND EXISTS (SELECT 1 FROM issues i WHERE i.id = iid
    AND hagane_request_repo_perms(i.repo_id) && hagane_issue_kind_perms(i.kind, level))
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_request_on_issue(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_request_on_issue(uuid, text) TO hagane_app;

-- 00102's: a pull request is read by either permission, as its row is
-- (00570); an issue by the issue one alone.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_reads_kind(perms text[], kind text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT perms && hagane_issue_kind_perms(kind, 'read')
$$;
-- +goose StatementEnd

-- 00193's: $13 is now the repos whose pull requests the request reads (an
-- issue or a pull request permission), $14 those whose issues it reads.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean, repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean, off_ integer, lim_ integer, only_ uuid[], confidential_ boolean, parent_ uuid, has_sub_ boolean, blocked_ boolean, blocking_ boolean, types_ text[], fields_ jsonb, project_ uuid)
 RETURNS TABLE(id uuid, score double precision, total integer)
 LANGUAGE plpgsql
 STABLE SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
DECLARE
  ids uuid[];
  issue_ids uuid[];
BEGIN
  SELECT coalesce(array_agg(r.id), '{}'), coalesce(array_agg(r.id) FILTER (WHERE 'repo.issues.read' = ANY(rp.perms)), '{}')
  INTO ids, issue_ids
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND rp.perms && hagane_issue_kind_perms('pull', 'read')
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_));
  IF cardinality(ids) = 0 OR (project_ IS NOT NULL AND NOT 'project.read' = ANY(hagane_request_project_perms(project_))) THEN
    RETURN;
  END IF;
  RETURN QUERY EXECUTE $q$
  WITH q AS MATERIALIZED (SELECT websearch_to_tsquery('simple', $1) AS tsq),
  matched AS (
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NULL AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NOT NULL AND i.id = ANY($15) AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 <> '' AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
      AND hagane_issue_search(i.title, i.body) @@ websearch_to_tsquery('simple', $1)
    UNION
    SELECT c.issue_id FROM issue_comments c
    WHERE $1 <> '' AND c.deleted_at IS NULL AND NOT c.confidential AND c.repo_id = ANY($13)
      AND hagane_comment_search(c.body) @@ websearch_to_tsquery('simple', $1)
  ),
  hits AS (
    SELECT i.id, i.number, i.created_at, i.updated_at, i.comments, lower(o.login) AS owner, lower(r.name) AS name,
           CASE WHEN $1 = '' THEN 0 ELSE ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q)) END::float8 AS score
    FROM matched m
    JOIN issues i ON i.id = m.id AND i.deleted_at IS NULL AND i.repo_id = ANY($13) AND ($15 IS NULL OR i.id = ANY($15))
    JOIN repos r ON r.id = i.repo_id
    JOIN orgs o ON o.id = r.org_id
    LEFT JOIN pulls p ON p.issue_id = i.id
    WHERE ((i.kind = 'issue' AND i.repo_id = ANY($14)) OR (i.kind = 'pull' AND p.issue_id IS NOT NULL))
      AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of))
      AND ($16 IS NULL OR i.confidential = $16)
      AND ($2 = '' OR i.kind = $2)
      AND ($3 = '' OR i.state = $3)
      AND ($4 IS NULL OR (p.merged_at IS NOT NULL) = $4)
      AND ($5 IS NULL OR p.draft = $5)
      AND ($6 IS NULL OR i.author_id = $6)
      AND ($7 IS NULL OR EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = $7))
      AND (cardinality($8) = 0 OR (
        SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
        WHERE il.issue_id = i.id AND lower(l.name) = ANY($8)) = cardinality($8))
      AND ($17 IS NULL OR i.parent_id = $17)
      AND (NOT $18 OR EXISTS (SELECT 1 FROM issues c WHERE c.parent_id = i.id AND c.deleted_at IS NULL AND hagane_reads_issue(c.id)))
      AND (NOT $19 OR EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.source_id
        WHERE l.target_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id)))
      AND (NOT $20 OR (i.state = 'open' AND EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.target_id
        WHERE l.source_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id))))
      AND (cardinality($21) = 0 OR EXISTS (SELECT 1 FROM issue_types t WHERE t.id = i.type_id AND lower(t.name) = ANY($21)))
      AND ($22 IS NULL OR hagane_issue_fields_match(i.id, $22))
      AND ($23 IS NULL OR EXISTS (SELECT 1 FROM project_items pi WHERE pi.project_id = $23 AND pi.issue_id = i.id))
  )
  SELECT h.id, h.score, (count(*) OVER ())::integer
  FROM hits h
  ORDER BY
    CASE WHEN $9 = 'best-match' THEN h.score END DESC,
    CASE WHEN $9 = 'created' AND $10 THEN h.created_at END DESC,
    CASE WHEN $9 = 'created' AND NOT $10 THEN h.created_at END ASC,
    CASE WHEN $9 = 'updated' AND $10 THEN h.updated_at END DESC,
    CASE WHEN $9 = 'updated' AND NOT $10 THEN h.updated_at END ASC,
    CASE WHEN $9 = 'comments' AND $10 THEN h.comments END DESC,
    CASE WHEN $9 = 'comments' AND NOT $10 THEN h.comments END ASC,
    h.created_at DESC, h.number DESC, h.owner, h.name
  LIMIT $12 OFFSET $11
  $q$ USING text_, kind_, state_, merged_, draft_, author_, assignee_, labels_, sort_, descending_, off_, lim_, ids, issue_ids, only_,
    confidential_, parent_, coalesce(has_sub_, false), coalesce(blocked_, false), coalesce(blocking_, false),
    coalesce(types_, '{}'), fields_, project_;
END $function$
;
-- +goose StatementEnd

-- 00140's, by kind.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_reads_issue(iid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM issues i WHERE i.id = iid AND i.deleted_at IS NULL
    AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind)
    AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of)))
$$;
-- +goose StatementEnd

-- 00036's hagane_issue_assignee, on an issue or pull request: who may be
-- assigned iid reads its kind, and so does the request.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_assignee_on(iid uuid, login_ text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id FROM issues i JOIN repos r ON r.id = i.repo_id
  JOIN principals p ON lower(p.login) = lower(login_) AND p.deleted_at IS NULL AND p.enterprise_id = r.enterprise_id
  WHERE i.id = iid
    AND hagane_reads_kind(hagane_effective_repo_perms(p.id, NULL, i.repo_id), i.kind)
    AND hagane_reads_kind(hagane_request_repo_perms(i.repo_id), i.kind)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_issue_assignee_on(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_issue_assignee_on(uuid, text) TO hagane_app;

-- 00193's, by the issue's kind.
DROP POLICY issue_comments_read ON issue_comments;
CREATE POLICY issue_comments_read ON issue_comments FOR SELECT TO hagane_app
  USING (('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'read'))
    AND hagane_sees_issue(issue_id)
    AND (NOT confidential OR hagane_request_sees_confidential_comment(repo_id, author_id, on_behalf_of)));
DROP POLICY issue_comments_update ON issue_comments;
CREATE POLICY issue_comments_update ON issue_comments FOR UPDATE TO hagane_app
  USING (('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'read'))
    AND hagane_sees_issue(issue_id)
    AND (NOT confidential OR hagane_request_sees_confidential_comment(repo_id, author_id, on_behalf_of)));
DROP POLICY issue_comments_insert ON issue_comments;
CREATE POLICY issue_comments_insert ON issue_comments FOR INSERT TO hagane_app
  WITH CHECK (('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'create'))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_comments.issue_id AND i.repo_id = issue_comments.repo_id)
    AND (NOT confidential OR hagane_request_sees_confidential_comment(repo_id, author_id, on_behalf_of)));

-- 00193's and 00036's, by the issue's kind.
DROP POLICY reactions_read ON reactions;
CREATE POLICY reactions_read ON reactions FOR SELECT TO hagane_app
  USING (('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'read'))
    AND hagane_sees_issue(issue_id) AND (comment_id IS NULL OR hagane_sees_comment(comment_id)));
DROP POLICY reactions_own ON reactions;
CREATE POLICY reactions_own ON reactions FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal())
  WITH CHECK (principal_id = hagane_current_principal()
    AND ('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_on_issue(issue_id, 'create'))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = reactions.repo_id));

-- 00036's, by the issue's kind (issues' own row security, 00570, still
-- says whether the request sees it).
DROP POLICY issue_labels_write ON issue_labels;
CREATE POLICY issue_labels_write ON issue_labels FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id
    AND hagane_request_repo_perms(i.repo_id) && hagane_issue_kind_perms(i.kind, 'triage')))
  WITH CHECK (EXISTS (SELECT 1 FROM issues i JOIN labels l ON l.id = label_id AND l.repo_id = i.repo_id
    WHERE i.id = issue_id AND hagane_request_repo_perms(i.repo_id) && hagane_issue_kind_perms(i.kind, 'triage')));
DROP POLICY issue_assignees_write ON issue_assignees;
CREATE POLICY issue_assignees_write ON issue_assignees FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id
    AND hagane_request_repo_perms(i.repo_id) && hagane_issue_kind_perms(i.kind, 'triage')))
  WITH CHECK (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id
    AND hagane_request_repo_perms(i.repo_id) && hagane_issue_kind_perms(i.kind, 'triage')));

-- 00036's: shared by issues and pull requests, so read by either.
DROP POLICY labels_read ON labels;
CREATE POLICY labels_read ON labels FOR SELECT TO hagane_app
  USING (hagane_request_repo_perms(repo_id) && ARRAY['repo.issues.read', 'repo.pulls.read']);
DROP POLICY milestones_read ON milestones;
CREATE POLICY milestones_read ON milestones FOR SELECT TO hagane_app
  USING (hagane_request_repo_perms(repo_id) && ARRAY['repo.issues.read', 'repo.pulls.read']);

-- 00041's and 00042's: review requests are on pull requests alone, so a
-- pull request's triage does as an issue's.
DROP POLICY pull_review_requests_write ON pull_review_requests;
CREATE POLICY pull_review_requests_write ON pull_review_requests FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_requests.issue_id
    AND (hagane_request_repo_perms(p.repo_id) && hagane_issue_kind_perms('pull', 'triage') OR principal_id = hagane_current_principal())))
  WITH CHECK (EXISTS (SELECT 1 FROM pulls p JOIN issues i ON i.id = p.issue_id WHERE p.issue_id = pull_review_requests.issue_id
    AND (hagane_request_repo_perms(p.repo_id) && hagane_issue_kind_perms('pull', 'triage')
      OR (i.author_id = hagane_current_principal() AND 'repo.pulls.create' = ANY(hagane_request_repo_perms(p.repo_id))))));
DROP POLICY pull_review_team_requests_write ON pull_review_team_requests;
CREATE POLICY pull_review_team_requests_write ON pull_review_team_requests FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_team_requests.issue_id
    AND (hagane_request_repo_perms(p.repo_id) && hagane_issue_kind_perms('pull', 'triage')
      OR hagane_current_principal() IN (SELECT hagane_repo_team_members(p.repo_id, team_id)))))
  WITH CHECK (EXISTS (SELECT 1 FROM pulls p JOIN issues i ON i.id = p.issue_id WHERE p.issue_id = pull_review_team_requests.issue_id
    AND (hagane_request_repo_perms(p.repo_id) && hagane_issue_kind_perms('pull', 'triage')
      OR (i.author_id = hagane_current_principal() AND 'repo.pulls.create' = ANY(hagane_request_repo_perms(p.repo_id))))));

-- 00570's, the same with the issue permission checked first: a request
-- that has it (most) needs no per-row lookup of the issue's kind.
DROP POLICY issue_events_read ON issue_events;
CREATE POLICY issue_events_read ON issue_events FOR SELECT TO hagane_app
  USING (('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_reads_issue_events(issue_id))
    AND hagane_sees_issue(issue_id)
    AND (project_id IS NULL OR 'project.read' = ANY(hagane_request_project_perms(project_id))));
DROP POLICY issue_events_insert ON issue_events;
CREATE POLICY issue_events_insert ON issue_events FOR INSERT TO hagane_app
  WITH CHECK (('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) OR hagane_request_reads_issue_events(issue_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = issue_events.repo_id));

-- +goose Down
DROP POLICY issue_events_insert ON issue_events;
CREATE POLICY issue_events_insert ON issue_events FOR INSERT TO hagane_app
  WITH CHECK (hagane_request_reads_issue_events(issue_id)
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = issue_events.repo_id));
DROP POLICY issue_events_read ON issue_events;
CREATE POLICY issue_events_read ON issue_events FOR SELECT TO hagane_app
  USING (hagane_request_reads_issue_events(issue_id) AND hagane_sees_issue(issue_id)
    AND (project_id IS NULL OR 'project.read' = ANY(hagane_request_project_perms(project_id))));
DROP POLICY pull_review_team_requests_write ON pull_review_team_requests;
CREATE POLICY pull_review_team_requests_write ON pull_review_team_requests FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_team_requests.issue_id
    AND ('repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id))
      OR hagane_current_principal() IN (SELECT hagane_repo_team_members(p.repo_id, team_id)))))
  WITH CHECK (EXISTS (SELECT 1 FROM pulls p JOIN issues i ON i.id = p.issue_id WHERE p.issue_id = pull_review_team_requests.issue_id
    AND ('repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id))
      OR (i.author_id = hagane_current_principal() AND 'repo.pulls.create' = ANY(hagane_request_repo_perms(p.repo_id))))));
DROP POLICY pull_review_requests_write ON pull_review_requests;
CREATE POLICY pull_review_requests_write ON pull_review_requests FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_requests.issue_id
    AND ('repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id)) OR principal_id = hagane_current_principal())))
  WITH CHECK (EXISTS (SELECT 1 FROM pulls p JOIN issues i ON i.id = p.issue_id WHERE p.issue_id = pull_review_requests.issue_id
    AND ('repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id))
      OR (i.author_id = hagane_current_principal() AND 'repo.pulls.create' = ANY(hagane_request_repo_perms(p.repo_id))))));
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_reads_issue(iid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM issues i WHERE i.id = iid AND i.deleted_at IS NULL
    AND 'repo.issues.read' = ANY(hagane_request_repo_perms(i.repo_id))
    AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of)))
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean, repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean, off_ integer, lim_ integer, only_ uuid[], confidential_ boolean, parent_ uuid, has_sub_ boolean, blocked_ boolean, blocking_ boolean, types_ text[], fields_ jsonb, project_ uuid)
 RETURNS TABLE(id uuid, score double precision, total integer)
 LANGUAGE plpgsql
 STABLE SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
DECLARE
  ids uuid[];
  pull_ids uuid[];
BEGIN
  SELECT coalesce(array_agg(r.id), '{}'), coalesce(array_agg(r.id) FILTER (WHERE 'repo.pulls.read' = ANY(rp.perms)), '{}')
  INTO ids, pull_ids
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_));
  IF cardinality(ids) = 0 OR (project_ IS NOT NULL AND NOT 'project.read' = ANY(hagane_request_project_perms(project_))) THEN
    RETURN;
  END IF;
  RETURN QUERY EXECUTE $q$
  WITH q AS MATERIALIZED (SELECT websearch_to_tsquery('simple', $1) AS tsq),
  matched AS (
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NULL AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NOT NULL AND i.id = ANY($15) AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 <> '' AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
      AND hagane_issue_search(i.title, i.body) @@ websearch_to_tsquery('simple', $1)
    UNION
    SELECT c.issue_id FROM issue_comments c
    WHERE $1 <> '' AND c.deleted_at IS NULL AND NOT c.confidential AND c.repo_id = ANY($13)
      AND hagane_comment_search(c.body) @@ websearch_to_tsquery('simple', $1)
  ),
  hits AS (
    SELECT i.id, i.number, i.created_at, i.updated_at, i.comments, lower(o.login) AS owner, lower(r.name) AS name,
           CASE WHEN $1 = '' THEN 0 ELSE ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q)) END::float8 AS score
    FROM matched m
    JOIN issues i ON i.id = m.id AND i.deleted_at IS NULL AND i.repo_id = ANY($13) AND ($15 IS NULL OR i.id = ANY($15))
    JOIN repos r ON r.id = i.repo_id
    JOIN orgs o ON o.id = r.org_id
    LEFT JOIN pulls p ON p.issue_id = i.id
    WHERE (i.kind = 'issue' OR (i.repo_id = ANY($14) AND p.issue_id IS NOT NULL))
      AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of))
      AND ($16 IS NULL OR i.confidential = $16)
      AND ($2 = '' OR i.kind = $2)
      AND ($3 = '' OR i.state = $3)
      AND ($4 IS NULL OR (p.merged_at IS NOT NULL) = $4)
      AND ($5 IS NULL OR p.draft = $5)
      AND ($6 IS NULL OR i.author_id = $6)
      AND ($7 IS NULL OR EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = $7))
      AND (cardinality($8) = 0 OR (
        SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
        WHERE il.issue_id = i.id AND lower(l.name) = ANY($8)) = cardinality($8))
      AND ($17 IS NULL OR i.parent_id = $17)
      AND (NOT $18 OR EXISTS (SELECT 1 FROM issues c WHERE c.parent_id = i.id AND c.deleted_at IS NULL AND hagane_reads_issue(c.id)))
      AND (NOT $19 OR EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.source_id
        WHERE l.target_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id)))
      AND (NOT $20 OR (i.state = 'open' AND EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.target_id
        WHERE l.source_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id))))
      AND (cardinality($21) = 0 OR EXISTS (SELECT 1 FROM issue_types t WHERE t.id = i.type_id AND lower(t.name) = ANY($21)))
      AND ($22 IS NULL OR hagane_issue_fields_match(i.id, $22))
      AND ($23 IS NULL OR EXISTS (SELECT 1 FROM project_items pi WHERE pi.project_id = $23 AND pi.issue_id = i.id))
  )
  SELECT h.id, h.score, (count(*) OVER ())::integer
  FROM hits h
  ORDER BY
    CASE WHEN $9 = 'best-match' THEN h.score END DESC,
    CASE WHEN $9 = 'created' AND $10 THEN h.created_at END DESC,
    CASE WHEN $9 = 'created' AND NOT $10 THEN h.created_at END ASC,
    CASE WHEN $9 = 'updated' AND $10 THEN h.updated_at END DESC,
    CASE WHEN $9 = 'updated' AND NOT $10 THEN h.updated_at END ASC,
    CASE WHEN $9 = 'comments' AND $10 THEN h.comments END DESC,
    CASE WHEN $9 = 'comments' AND NOT $10 THEN h.comments END ASC,
    h.created_at DESC, h.number DESC, h.owner, h.name
  LIMIT $12 OFFSET $11
  $q$ USING text_, kind_, state_, merged_, draft_, author_, assignee_, labels_, sort_, descending_, off_, lim_, ids, pull_ids, only_,
    confidential_, parent_, coalesce(has_sub_, false), coalesce(blocked_, false), coalesce(blocking_, false),
    coalesce(types_, '{}'), fields_, project_;
END $function$
;
-- +goose StatementEnd
DROP POLICY milestones_read ON milestones;
CREATE POLICY milestones_read ON milestones FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
DROP POLICY labels_read ON labels;
CREATE POLICY labels_read ON labels FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
DROP POLICY issue_assignees_write ON issue_assignees;
CREATE POLICY issue_assignees_write ON issue_assignees FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(i.repo_id))))
  WITH CHECK (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(i.repo_id))));
DROP POLICY issue_labels_write ON issue_labels;
CREATE POLICY issue_labels_write ON issue_labels FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(i.repo_id))))
  WITH CHECK (EXISTS (SELECT 1 FROM issues i JOIN labels l ON l.id = label_id AND l.repo_id = i.repo_id
    WHERE i.id = issue_id AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(i.repo_id))));
DROP POLICY reactions_own ON reactions;
CREATE POLICY reactions_own ON reactions FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal())
  WITH CHECK (principal_id = hagane_current_principal() AND 'repo.issues.create' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = reactions.repo_id));
DROP POLICY reactions_read ON reactions;
CREATE POLICY reactions_read ON reactions FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id)
    AND (comment_id IS NULL OR hagane_sees_comment(comment_id)));
DROP POLICY issue_comments_insert ON issue_comments;
CREATE POLICY issue_comments_insert ON issue_comments FOR INSERT TO hagane_app
  WITH CHECK ('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_comments.issue_id AND i.repo_id = issue_comments.repo_id)
    AND (NOT confidential OR hagane_request_sees_confidential_comment(repo_id, author_id, on_behalf_of)));
DROP POLICY issue_comments_update ON issue_comments;
CREATE POLICY issue_comments_update ON issue_comments FOR UPDATE TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id)
    AND (NOT confidential OR hagane_request_sees_confidential_comment(repo_id, author_id, on_behalf_of)));
DROP POLICY issue_comments_read ON issue_comments;
CREATE POLICY issue_comments_read ON issue_comments FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id)
    AND (NOT confidential OR hagane_request_sees_confidential_comment(repo_id, author_id, on_behalf_of)));
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_reads_kind(perms text[], kind text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT 'repo.issues.read' = ANY(perms) AND (kind = 'issue' OR 'repo.pulls.read' = ANY(perms))
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_issue_assignee_on(uuid, text);
DROP FUNCTION hagane_request_on_issue(uuid, text);
DROP FUNCTION hagane_issue_kind_perms(text, text);
