-- +goose Up
-- Autolinks and Slack (docs/design/everyday.md, D11). An autolink is a
-- prefix and a URL template: PROJ-123 in a body links to the template
-- with 123 for <num>, for Jira or any tracker, as GitHub's are. A repo's
-- and its org's apply. The slack webhook format posts an event as a Slack
-- incoming webhook's message.

CREATE TABLE autolinks (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id        uuid REFERENCES orgs(id) ON DELETE CASCADE,
  repo_id       uuid REFERENCES repos(id) ON DELETE CASCADE,
  key_prefix    text NOT NULL CHECK (key_prefix ~ '^[A-Za-z0-9][A-Za-z0-9._+/#:-]{0,31}$'),
  url_template  text NOT NULL CHECK (url_template ~ '^https?://[^\s"]+$' AND position('<num>' IN url_template) > 0
    AND length(url_template) <= 1000),
  alphanumeric  boolean NOT NULL DEFAULT true,
  created_by    uuid REFERENCES principals(id) ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  CHECK (num_nonnulls(org_id, repo_id) = 1)
);
CREATE UNIQUE INDEX autolinks_repo_prefix ON autolinks (repo_id, lower(key_prefix)) WHERE repo_id IS NOT NULL;
CREATE UNIQUE INDEX autolinks_org_prefix ON autolinks (org_id, lower(key_prefix)) WHERE org_id IS NOT NULL;
ALTER TABLE autolinks ENABLE ROW LEVEL SECURITY;
CREATE POLICY autolinks_read ON autolinks FOR SELECT TO hagane_app
  USING (repo_id IS NOT NULL AND EXISTS (SELECT 1 FROM repos r WHERE r.id = repo_id)
    OR org_id IS NOT NULL AND hagane_reads_org_planning(org_id));
CREATE POLICY autolinks_write ON autolinks FOR ALL TO hagane_app
  USING (repo_id IS NOT NULL AND 'repo.settings.write' = ANY(hagane_request_repo_perms(repo_id))
    OR org_id IS NOT NULL AND 'org.autolinks.write' = ANY(hagane_request_planning_perms(org_id)))
  WITH CHECK (repo_id IS NOT NULL AND 'repo.settings.write' = ANY(hagane_request_repo_perms(repo_id))
    OR org_id IS NOT NULL AND 'org.autolinks.write' = ANY(hagane_request_planning_perms(org_id)));
GRANT SELECT, INSERT, DELETE ON autolinks TO hagane_app;

-- +goose StatementBegin
-- At most 100 of a repo's, and 100 of an org's.
CREATE FUNCTION hagane_autolinks_limit() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.repo_id IS NOT NULL THEN
    PERFORM 1 FROM repos WHERE id = NEW.repo_id FOR UPDATE;
  ELSE
    PERFORM 1 FROM orgs WHERE id = NEW.org_id FOR UPDATE;
  END IF;
  IF (SELECT count(*) FROM autolinks WHERE repo_id IS NOT DISTINCT FROM NEW.repo_id AND org_id IS NOT DISTINCT FROM NEW.org_id) >= 100 THEN
    RAISE EXCEPTION 'at most 100 autolinks' USING ERRCODE = 'check_violation', CONSTRAINT = 'autolinks_limit';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_autolinks_limit() FROM PUBLIC;
CREATE TRIGGER autolinks_limit BEFORE INSERT ON autolinks FOR EACH ROW EXECUTE FUNCTION hagane_autolinks_limit();

ALTER TABLE webhooks DROP CONSTRAINT webhooks_format_check;
ALTER TABLE webhooks ADD CONSTRAINT webhooks_format_check CHECK (format IN ('hagane', 'github', 'gitea', 'slack'));

-- The events each format has: slack's are those people read in a channel
-- (internal/webhook/slack.go has the same list).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_webhook_translates(fmt text, typ text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT fmt = 'hagane'
    OR fmt = 'slack' AND typ IN (
      'push.created', 'push.updated', 'pull.opened', 'pull.closed', 'pull.reopened', 'pull.merged', 'pull.ready_for_review',
      'issue.opened', 'issue.closed', 'issue.reopened', 'issue_comment.created', 'pull_review.submitted',
      'release.published', 'workflow_run.completed')
    OR fmt IN ('github', 'gitea') AND typ IN (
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
      'pull_review_comment.deleted', 'issue.parent_changed', 'issue.sub_issues_changed', 'issue.links_changed',
      'issue.typed', 'issue.untyped',
      'project.created', 'project.edited', 'project.closed', 'project.reopened', 'project.deleted',
      'project_item.created', 'project_item.edited', 'project_item.archived', 'project_item.restored',
      'project_item.deleted', 'project_item.converted', 'project_item.reordered')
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
      'workflow_job.queued', 'workflow_job.in_progress', 'workflow_job.completed',
      'release.published', 'release.edited', 'release.deleted')
    OR fmt = 'github' AND typ IN (
      'pull.enqueued', 'pull.dequeued', 'pull.automerge.enabled', 'pull.automerge.disabled', 'issue.locked',
      'issue.unlocked', 'pull_review.dismissed', 'pull_review_comment.created', 'pull_review_comment.edited',
      'pull_review_comment.deleted', 'issue.parent_changed', 'issue.sub_issues_changed', 'issue.links_changed',
      'issue.typed', 'issue.untyped',
      'project.created', 'project.edited', 'project.closed', 'project.reopened', 'project.deleted',
      'project_item.created', 'project_item.edited', 'project_item.archived', 'project_item.restored',
      'project_item.deleted', 'project_item.converted', 'project_item.reordered')
$$;
-- +goose StatementEnd
DELETE FROM webhooks WHERE format = 'slack';
ALTER TABLE webhooks DROP CONSTRAINT webhooks_format_check;
ALTER TABLE webhooks ADD CONSTRAINT webhooks_format_check CHECK (format IN ('hagane', 'github', 'gitea'));
DROP TRIGGER autolinks_limit ON autolinks;
DROP FUNCTION hagane_autolinks_limit();
DROP TABLE autolinks;
