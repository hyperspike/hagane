-- Releases (docs/design/daily-use.md §3, D3): a tag with a title, notes and
-- files. The files' bytes are in the blob store.

-- +goose Up
CREATE TABLE releases (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id      uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  tag          text NOT NULL CHECK (length(tag) BETWEEN 1 AND 255),
  -- Where a draft's tag is made when it's published and there is none: a
  -- branch or a commit; '' is the default branch.
  target       text NOT NULL DEFAULT '' CHECK (length(target) <= 255),
  title        text NOT NULL DEFAULT '' CHECK (length(title) <= 255),
  body         text NOT NULL DEFAULT '' CHECK (length(body) <= 100000),
  draft        boolean NOT NULL,
  prerelease   boolean NOT NULL DEFAULT false,
  -- Whether it can be the repo's latest: false for a fix to an old line.
  latest       boolean NOT NULL DEFAULT true,
  -- The commit its tag was at when it was published.
  commit_sha   text,
  author_id    uuid NOT NULL REFERENCES principals(id),
  created_at   timestamptz NOT NULL,
  updated_at   timestamptz NOT NULL,
  published_at timestamptz,
  CHECK (draft = (published_at IS NULL)),
  CHECK (draft = (commit_sha IS NULL)),
  UNIQUE (repo_id, tag),
  UNIQUE (id, repo_id)
);
-- Drafts first, then the newest published: the order they're listed in.
CREATE INDEX releases_list ON releases (repo_id, published_at DESC NULLS FIRST, id);
CREATE INDEX releases_author ON releases (author_id);

CREATE TABLE release_assets (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  release_id  uuid NOT NULL,
  repo_id     uuid NOT NULL,
  uploader_id uuid NOT NULL REFERENCES principals(id),
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  size        bigint NOT NULL CHECK (size >= 0),
  sha256      text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  blob_key    text NOT NULL UNIQUE,
  created_at  timestamptz NOT NULL,
  FOREIGN KEY (release_id, repo_id) REFERENCES releases (id, repo_id) ON DELETE CASCADE,
  UNIQUE (release_id, name)
);
CREATE INDEX release_assets_repo ON release_assets (repo_id);
CREATE INDEX release_assets_uploader ON release_assets (uploader_id);
-- A blob outlives its row only in blob_garbage, as an artifact block's (00062).
CREATE TRIGGER release_assets_gone AFTER DELETE ON release_assets
  FOR EACH ROW EXECUTE FUNCTION hagane_artifact_block_gone();

-- A legal hold on the repo keeps its releases and their files. A purge
-- never gets here with one: it doesn't take a held repo.
-- +goose StatementBegin
CREATE FUNCTION hagane_release_held() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM repos r WHERE r.id = OLD.repo_id AND hagane_hold_covers(r.enterprise_id, r.org_id, r.id)) THEN
    RAISE EXCEPTION 'a legal hold covers the repository' USING ERRCODE = 'HGHLD';
  END IF;
  RETURN OLD;
END $$;

-- The bytes a repo's release files take, for those who may add to them.
CREATE FUNCTION hagane_release_bytes(rid uuid) RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(sum(a.size), 0)::bigint FROM release_assets a
  WHERE a.repo_id = rid AND 'repo.releases.write' = ANY(hagane_request_repo_perms(rid))
$$;
-- +goose StatementEnd
CREATE TRIGGER releases_held BEFORE DELETE ON releases FOR EACH ROW EXECUTE FUNCTION hagane_release_held();
CREATE TRIGGER release_assets_held BEFORE DELETE ON release_assets FOR EACH ROW EXECUTE FUNCTION hagane_release_held();
REVOKE ALL ON FUNCTION hagane_release_held(), hagane_release_bytes(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_release_bytes(uuid) TO hagane_app;

-- Whoever reads the code reads its releases; a draft is for those who can
-- write releases.
ALTER TABLE releases ENABLE ROW LEVEL SECURITY;
CREATE POLICY releases_read ON releases FOR SELECT TO hagane_app
  USING (CASE WHEN draft THEN 'repo.releases.write' ELSE 'repo.contents.read' END = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY releases_add ON releases FOR INSERT TO hagane_app
  WITH CHECK (author_id = hagane_current_principal() AND 'repo.releases.write' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY releases_change ON releases FOR UPDATE TO hagane_app
  USING ('repo.releases.write' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY releases_delete ON releases FOR DELETE TO hagane_app
  USING ('repo.releases.write' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, DELETE ON releases TO hagane_app;
GRANT UPDATE (tag, target, title, body, draft, prerelease, latest, commit_sha, updated_at, published_at) ON releases TO hagane_app;

ALTER TABLE release_assets ENABLE ROW LEVEL SECURITY;
CREATE POLICY release_assets_read ON release_assets FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM releases r WHERE r.id = release_id));
CREATE POLICY release_assets_add ON release_assets FOR INSERT TO hagane_app
  WITH CHECK (uploader_id = hagane_current_principal() AND 'repo.releases.write' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY release_assets_delete ON release_assets FOR DELETE TO hagane_app
  USING ('repo.releases.write' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, DELETE ON release_assets TO hagane_app;

-- Which event types each webhook format has (00098), with releases.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_webhook_translates(fmt text, typ text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT fmt = 'hagane'
    OR typ IN (
      'push.created', 'push.updated', 'push.deleted', 'pull.opened', 'pull.edited', 'pull.closed', 'pull.reopened',
      'pull.merged', 'pull.synchronize', 'pull.converted_to_draft', 'pull.ready_for_review',
      'pull.review_requested', 'pull.review_request_removed', 'issue.opened', 'issue.edited', 'issue.closed',
      'issue.reopened', 'issue.deleted', 'issue.labeled', 'issue.unlabeled', 'issue.assigned', 'issue.unassigned',
      'issue.milestoned', 'issue.demilestoned', 'issue_comment.created', 'issue_comment.edited',
      'issue_comment.deleted', 'pull_review.submitted', 'status.created', 'merge_group.checks_requested',
      'workflow_run.requested', 'workflow_run.in_progress', 'workflow_run.completed', 'workflow_job.waiting',
      'workflow_job.queued', 'workflow_job.in_progress', 'workflow_job.completed',
      'release.published', 'release.edited', 'release.deleted')
    OR fmt = 'github' AND typ IN (
      'pull.enqueued', 'pull.dequeued', 'pull.automerge.enabled', 'pull.automerge.disabled', 'issue.locked',
      'issue.unlocked', 'pull_review.dismissed', 'pull_review_comment.created', 'pull_review_comment.edited',
      'pull_review_comment.deleted')
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_webhook_translates(fmt text, typ text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT fmt = 'hagane'
    OR typ IN (
      'push.created', 'push.updated', 'push.deleted', 'pull.opened', 'pull.edited', 'pull.closed', 'pull.reopened',
      'pull.merged', 'pull.synchronize', 'pull.converted_to_draft', 'pull.ready_for_review',
      'pull.review_requested', 'pull.review_request_removed', 'issue.opened', 'issue.edited', 'issue.closed',
      'issue.reopened', 'issue.deleted', 'issue.labeled', 'issue.unlabeled', 'issue.assigned', 'issue.unassigned',
      'issue.milestoned', 'issue.demilestoned', 'issue_comment.created', 'issue_comment.edited',
      'issue_comment.deleted', 'pull_review.submitted', 'status.created', 'merge_group.checks_requested',
      'workflow_run.requested', 'workflow_run.in_progress', 'workflow_run.completed', 'workflow_job.waiting',
      'workflow_job.queued', 'workflow_job.in_progress', 'workflow_job.completed')
    OR fmt = 'github' AND typ IN (
      'pull.enqueued', 'pull.dequeued', 'pull.automerge.enabled', 'pull.automerge.disabled', 'issue.locked',
      'issue.unlocked', 'pull_review.dismissed', 'pull_review_comment.created', 'pull_review_comment.edited',
      'pull_review_comment.deleted')
$$;
-- +goose StatementEnd
DROP TRIGGER releases_held ON releases;
DROP TRIGGER release_assets_held ON release_assets;
DROP TABLE release_assets;
DROP TABLE releases;
DROP FUNCTION hagane_release_bytes(uuid);
DROP FUNCTION hagane_release_held();
