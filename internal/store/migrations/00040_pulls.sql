-- +goose Up
-- Pull requests (S3). A pull request is an issue of kind 'pull' (00036):
-- its number, title, body, state, labels, assignees, milestone, comments,
-- reactions, lock and timeline are the issue's, through the issues API.
-- This adds what is a pull request's own: its branches, the commits it was
-- last seen at, draft, how it merged, reviews, line comments and review
-- requests. The code is gitdb's; Hagane keeps only ids into it.
--
-- Everything is read with repo.pulls.read (and, being an issue, its row
-- with repo.issues.read). Writes take at least repo.pulls.create; who may
-- do what beyond that (the author, triagers, mergers) the handlers decide.
-- 00037 is a gap; 00039 is the repo topics work's.
CREATE TABLE pulls (
  issue_id         uuid PRIMARY KEY REFERENCES issues(id) ON DELETE CASCADE,
  repo_id          uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  head_ref         text NOT NULL CHECK (head_ref <> '' AND length(head_ref) <= 255),
  base_ref         text NOT NULL CHECK (base_ref <> '' AND length(base_ref) <= 255),
  head_sha         text NOT NULL,
  base_sha         text NOT NULL,
  draft            boolean NOT NULL DEFAULT false,
  merged_at        timestamptz,
  merged_by        uuid REFERENCES principals(id) ON DELETE SET NULL,
  merge_commit_sha text,
  merge_method     text CHECK (merge_method IN ('merge', 'squash', 'rebase', 'fast_forward')),
  CHECK (head_ref <> base_ref),
  CHECK ((merged_at IS NULL) = (merge_commit_sha IS NULL))
);
CREATE INDEX pulls_repo_refs ON pulls (repo_id, head_ref, base_ref);
CREATE INDEX pulls_repo_base ON pulls (repo_id, base_ref);

CREATE TABLE pull_reviews (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  issue_id        uuid NOT NULL REFERENCES pulls(issue_id) ON DELETE CASCADE,
  repo_id         uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  author_id       uuid REFERENCES principals(id) ON DELETE SET NULL,
  on_behalf_of    uuid REFERENCES principals(id) ON DELETE SET NULL,
  state           text NOT NULL CHECK (state IN ('commented', 'approved', 'changes_requested')),
  body            text NOT NULL DEFAULT '' CHECK (length(body) <= 65536),
  commit_sha      text NOT NULL,
  submitted_at    timestamptz NOT NULL,
  dismissed_at    timestamptz,
  dismissed_by    uuid REFERENCES principals(id) ON DELETE SET NULL,
  dismiss_message text NOT NULL DEFAULT ''
);
CREATE INDEX pull_reviews_pull ON pull_reviews (issue_id, submitted_at, id);

-- A line comment, in a review or alone. A reply (in_reply_to, a thread's
-- first comment) takes its thread's place in the diff; the thread's first
-- comment carries whether the thread is resolved.
CREATE TABLE pull_review_comments (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  issue_id     uuid NOT NULL REFERENCES pulls(issue_id) ON DELETE CASCADE,
  repo_id      uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  review_id    uuid REFERENCES pull_reviews(id) ON DELETE CASCADE,
  in_reply_to  uuid REFERENCES pull_review_comments(id) ON DELETE CASCADE,
  author_id    uuid REFERENCES principals(id) ON DELETE SET NULL,
  on_behalf_of uuid REFERENCES principals(id) ON DELETE SET NULL,
  path         text NOT NULL CHECK (path <> '' AND length(path) <= 4096),
  line         integer NOT NULL CHECK (line > 0),
  side         text NOT NULL CHECK (side IN ('left', 'right')),
  commit_sha   text NOT NULL,
  body         text NOT NULL CHECK (body <> '' AND length(body) <= 65536),
  created_at   timestamptz NOT NULL,
  updated_at   timestamptz NOT NULL,
  edited_at    timestamptz,
  deleted_at   timestamptz,
  resolved_at  timestamptz,
  resolved_by  uuid REFERENCES principals(id) ON DELETE SET NULL,
  pos          bigint NOT NULL DEFAULT nextval('issue_timeline_pos'),
  CHECK (in_reply_to IS NULL OR resolved_at IS NULL)
);
CREATE INDEX pull_review_comments_pull ON pull_review_comments (issue_id, pos);

CREATE TABLE pull_review_requests (
  issue_id     uuid NOT NULL REFERENCES pulls(issue_id) ON DELETE CASCADE,
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  requested_by uuid REFERENCES principals(id) ON DELETE SET NULL,
  at           timestamptz NOT NULL,
  PRIMARY KEY (issue_id, principal_id)
);

-- A user who may be asked to review: in the repo's enterprise, able to
-- read its pull requests (as hagane_issue_assignee, 00036).
-- +goose StatementBegin
CREATE FUNCTION hagane_pull_reviewer(rid uuid, login_ text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id FROM principals p
  WHERE lower(p.login) = lower(login_) AND p.kind = 'user' AND p.deleted_at IS NULL
    AND p.enterprise_id = (SELECT enterprise_id FROM repos WHERE id = rid)
    AND 'repo.pulls.read' = ANY(hagane_effective_repo_perms(p.id, NULL, rid))
    AND 'repo.pulls.read' = ANY(hagane_request_repo_perms(rid))
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_pull_reviewer(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_pull_reviewer(uuid, text) TO hagane_app;

-- A renamed branch: open pull requests follow it, as base or head. For
-- whoever may rename branches, which needn't include repo.pulls.*.
-- +goose StatementBegin
CREATE FUNCTION hagane_rename_pull_refs(rid uuid, old_name text, new_name text) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE pulls p SET base_ref = CASE WHEN p.base_ref = old_name THEN new_name ELSE p.base_ref END,
    head_ref = CASE WHEN p.head_ref = old_name THEN new_name ELSE p.head_ref END
  FROM issues i
  WHERE i.id = p.issue_id AND i.state = 'open' AND p.repo_id = rid
    AND (p.base_ref = old_name OR p.head_ref = old_name)
    AND 'repo.branches.write' = ANY(hagane_request_repo_perms(rid))
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_rename_pull_refs(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_rename_pull_refs(uuid, text, text) TO hagane_app;

ALTER TABLE pulls ENABLE ROW LEVEL SECURITY;
CREATE POLICY pulls_read ON pulls FOR SELECT TO hagane_app
  USING ('repo.pulls.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY pulls_insert ON pulls FOR INSERT TO hagane_app
  WITH CHECK ('repo.pulls.create' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = pulls.repo_id AND i.kind = 'pull'));
CREATE POLICY pulls_update ON pulls FOR UPDATE TO hagane_app
  USING ('repo.pulls.create' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, UPDATE ON pulls TO hagane_app;

ALTER TABLE pull_reviews ENABLE ROW LEVEL SECURITY;
CREATE POLICY pull_reviews_read ON pull_reviews FOR SELECT TO hagane_app
  USING ('repo.pulls.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY pull_reviews_insert ON pull_reviews FOR INSERT TO hagane_app
  WITH CHECK ('repo.pulls.create' = ANY(hagane_request_repo_perms(repo_id))
    AND author_id = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_reviews.issue_id AND p.repo_id = pull_reviews.repo_id));
-- Dismissing a review is a merger's.
CREATE POLICY pull_reviews_dismiss ON pull_reviews FOR UPDATE TO hagane_app
  USING ('repo.pulls.merge' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, UPDATE ON pull_reviews TO hagane_app;

ALTER TABLE pull_review_comments ENABLE ROW LEVEL SECURITY;
CREATE POLICY pull_review_comments_read ON pull_review_comments FOR SELECT TO hagane_app
  USING ('repo.pulls.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY pull_review_comments_insert ON pull_review_comments FOR INSERT TO hagane_app
  WITH CHECK ('repo.pulls.create' = ANY(hagane_request_repo_perms(repo_id))
    AND author_id = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_comments.issue_id AND p.repo_id = pull_review_comments.repo_id));
CREATE POLICY pull_review_comments_update ON pull_review_comments FOR UPDATE TO hagane_app
  USING ('repo.pulls.create' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, UPDATE ON pull_review_comments TO hagane_app;

ALTER TABLE pull_review_requests ENABLE ROW LEVEL SECURITY;
CREATE POLICY pull_review_requests_read ON pull_review_requests FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_requests.issue_id));
-- Asking for a review is a triager's; a reviewer's own request goes when
-- they review.
CREATE POLICY pull_review_requests_write ON pull_review_requests FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_requests.issue_id
    AND ('repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id)) OR principal_id = hagane_current_principal())))
  WITH CHECK (EXISTS (SELECT 1 FROM pulls p WHERE p.issue_id = pull_review_requests.issue_id
    AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(p.repo_id))));
GRANT SELECT, INSERT, DELETE ON pull_review_requests TO hagane_app;

-- +goose Down
DROP TABLE pull_review_requests;
DROP TABLE pull_review_comments;
DROP TABLE pull_reviews;
DROP TABLE pulls;
DROP FUNCTION hagane_pull_reviewer(uuid, text);
DROP FUNCTION hagane_rename_pull_refs(uuid, text, text);
