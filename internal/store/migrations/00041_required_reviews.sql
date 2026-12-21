-- +goose Up
-- Reviews submitted in one instant keep their order.
ALTER TABLE pull_reviews ADD COLUMN pos bigint NOT NULL DEFAULT nextval('issue_timeline_pos');

-- Required reviews (the pull_request rule, internal/rules): an approval
-- counts toward a rule only from someone who may merge the pull request
-- themselves. Which of ids hold perm on repo rid, for a caller who can see
-- the repo.
-- +goose StatementBegin
CREATE FUNCTION hagane_principals_with_repo_perm(rid uuid, ids uuid[], perm text) RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id FROM principals p
  WHERE p.id = ANY(ids) AND p.deleted_at IS NULL
    AND perm = ANY(hagane_effective_repo_perms(p.id, NULL, rid))
    AND cardinality(hagane_request_repo_perms(rid)) > 0
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_principals_with_repo_perm(uuid, uuid[], text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_principals_with_repo_perm(uuid, uuid[], text) TO hagane_app;

-- A new pull request's code owners are asked for their reviews as its
-- author opens it, who needn't be a triager: the author may add requests
-- on their own pull request (the API asks triage of anyone else).
DROP POLICY pull_review_requests_write ON pull_review_requests;
CREATE POLICY pull_review_requests_write ON pull_review_requests FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_requests.issue_id
    AND ('repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id)) OR principal_id = hagane_current_principal())))
  WITH CHECK (EXISTS (SELECT 1 FROM pulls p JOIN issues i ON i.id = p.issue_id WHERE p.issue_id = pull_review_requests.issue_id
    AND ('repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id))
      OR (i.author_id = hagane_current_principal() AND 'repo.pulls.create' = ANY(hagane_request_repo_perms(p.repo_id))))));

-- +goose Down
DROP POLICY pull_review_requests_write ON pull_review_requests;
CREATE POLICY pull_review_requests_write ON pull_review_requests FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_requests.issue_id
    AND ('repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id)) OR principal_id = hagane_current_principal())))
  WITH CHECK (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_requests.issue_id
    AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id))));
DROP FUNCTION hagane_principals_with_repo_perm(uuid, uuid[], text);
ALTER TABLE pull_reviews DROP COLUMN pos;
