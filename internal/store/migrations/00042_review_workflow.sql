-- +goose Up
-- Reviews, continued: review requests to teams, pending reviews and
-- suggested changes.

-- A team of a repo's org, by slug (slugs don't change), for a caller who
-- can read the repo's pull requests: teams are an enterprise's, and a
-- public repo's reader may be from another.
-- +goose StatementBegin
CREATE FUNCTION hagane_repo_team(rid uuid, slug_ text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.id FROM teams t JOIN repos r ON r.org_id = t.org_id
  WHERE r.id = rid AND t.slug = lower(slug_) AND t.deleted_at IS NULL
    AND 'repo.pulls.read' = ANY(hagane_request_repo_perms(rid))
$$;
-- The team's members (directly), for such a caller.
CREATE FUNCTION hagane_repo_team_members(rid uuid, tid uuid) RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT m.principal_id FROM team_membership m
  JOIN teams t ON t.id = m.team_id AND t.deleted_at IS NULL
  JOIN repos r ON r.org_id = t.org_id AND r.id = rid
  JOIN principals p ON p.id = m.principal_id AND p.deleted_at IS NULL
  WHERE m.team_id = tid AND 'repo.pulls.read' = ANY(hagane_request_repo_perms(rid))
$$;
-- Teams' slugs and names, for showing their review requests.
CREATE FUNCTION hagane_team_refs(rid uuid, ids uuid[]) RETURNS TABLE (id uuid, slug text, name text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.id, t.slug, t.name FROM teams t JOIN repos r ON r.org_id = t.org_id AND r.id = rid
  WHERE t.id = ANY(ids) AND 'repo.pulls.read' = ANY(hagane_request_repo_perms(rid))
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_repo_team(uuid, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_repo_team_members(uuid, uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_team_refs(uuid, uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_repo_team(uuid, text) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_repo_team_members(uuid, uuid) TO hagane_app;
GRANT EXECUTE ON FUNCTION hagane_team_refs(uuid, uuid[]) TO hagane_app;

-- A request for a team's review, which any member's review answers.
CREATE TABLE pull_review_team_requests (
  issue_id     uuid NOT NULL REFERENCES pulls(issue_id) ON DELETE CASCADE,
  team_id      uuid NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
  requested_by uuid REFERENCES principals(id) ON DELETE SET NULL,
  at           timestamptz NOT NULL,
  PRIMARY KEY (issue_id, team_id)
);
ALTER TABLE pull_review_team_requests ENABLE ROW LEVEL SECURITY;
CREATE POLICY pull_review_team_requests_read ON pull_review_team_requests FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_team_requests.issue_id));
-- A triager's, or the author's as they open it (code owners); a member's
-- review answers it (the handler checks membership).
CREATE POLICY pull_review_team_requests_write ON pull_review_team_requests FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_team_requests.issue_id
    AND ('repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id))
      OR hagane_current_principal() IN (SELECT hagane_repo_team_members(p.repo_id, team_id)))))
  WITH CHECK (EXISTS (SELECT 1 FROM pulls p JOIN issues i ON i.id = p.issue_id WHERE p.issue_id = pull_review_team_requests.issue_id
    AND ('repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id))
      OR (i.author_id = hagane_current_principal() AND 'repo.pulls.create' = ANY(hagane_request_repo_perms(p.repo_id))))));
GRANT SELECT, INSERT, DELETE ON pull_review_team_requests TO hagane_app;

-- A pending review is its author's alone until it is submitted, with its
-- line comments: one per author per pull request.
ALTER TABLE pull_reviews DROP CONSTRAINT pull_reviews_state_check;
ALTER TABLE pull_reviews ADD CONSTRAINT pull_reviews_state_check
  CHECK (state IN ('pending', 'commented', 'approved', 'changes_requested'));
CREATE UNIQUE INDEX pull_reviews_one_pending ON pull_reviews (issue_id, author_id) WHERE state = 'pending';
DROP POLICY pull_reviews_read ON pull_reviews;
CREATE POLICY pull_reviews_read ON pull_reviews FOR SELECT TO hagane_app
  USING ('repo.pulls.read' = ANY(hagane_request_repo_perms(repo_id))
    AND (state <> 'pending' OR author_id = hagane_current_principal()));
CREATE POLICY pull_reviews_own_pending ON pull_reviews FOR UPDATE TO hagane_app
  USING (state = 'pending' AND author_id = hagane_current_principal())
  WITH CHECK (author_id = hagane_current_principal());
CREATE POLICY pull_reviews_delete_pending ON pull_reviews FOR DELETE TO hagane_app
  USING (state = 'pending' AND author_id = hagane_current_principal());
GRANT DELETE ON pull_reviews TO hagane_app;

-- Line comments: pending with their review; start_line for a range;
-- applied_* once its suggestion is committed.
ALTER TABLE pull_review_comments
  ADD COLUMN pending boolean NOT NULL DEFAULT false,
  ADD COLUMN start_line integer CHECK (start_line > 0),
  ADD COLUMN applied_sha text,
  ADD COLUMN applied_by uuid REFERENCES principals(id) ON DELETE SET NULL,
  ADD CONSTRAINT pull_review_comments_range CHECK (start_line IS NULL OR start_line <= line);
DROP POLICY pull_review_comments_read ON pull_review_comments;
CREATE POLICY pull_review_comments_read ON pull_review_comments FOR SELECT TO hagane_app
  USING ('repo.pulls.read' = ANY(hagane_request_repo_perms(repo_id))
    AND (NOT pending OR author_id = hagane_current_principal()));

-- +goose Down
DROP POLICY pull_review_comments_read ON pull_review_comments;
CREATE POLICY pull_review_comments_read ON pull_review_comments FOR SELECT TO hagane_app
  USING ('repo.pulls.read' = ANY(hagane_request_repo_perms(repo_id)));
DELETE FROM pull_review_comments WHERE pending;
ALTER TABLE pull_review_comments DROP CONSTRAINT pull_review_comments_range,
  DROP COLUMN applied_by, DROP COLUMN applied_sha, DROP COLUMN start_line, DROP COLUMN pending;
REVOKE DELETE ON pull_reviews FROM hagane_app;
DROP POLICY pull_reviews_delete_pending ON pull_reviews;
DROP POLICY pull_reviews_own_pending ON pull_reviews;
DROP POLICY pull_reviews_read ON pull_reviews;
CREATE POLICY pull_reviews_read ON pull_reviews FOR SELECT TO hagane_app
  USING ('repo.pulls.read' = ANY(hagane_request_repo_perms(repo_id)));
DROP INDEX pull_reviews_one_pending;
DELETE FROM pull_reviews WHERE state = 'pending';
ALTER TABLE pull_reviews DROP CONSTRAINT pull_reviews_state_check;
ALTER TABLE pull_reviews ADD CONSTRAINT pull_reviews_state_check CHECK (state IN ('commented', 'approved', 'changes_requested'));
DROP TABLE pull_review_team_requests;
DROP FUNCTION hagane_team_refs(uuid, uuid[]);
DROP FUNCTION hagane_repo_team_members(uuid, uuid);
DROP FUNCTION hagane_repo_team(uuid, text);
