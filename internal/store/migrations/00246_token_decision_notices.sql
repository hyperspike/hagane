-- +goose Up
-- Token policy's last piece (docs/design/token-policy.md): an org owner's
-- decision on a token's approval tells the token's owner, in their inbox,
-- as an access entry of kind token: approved, denied or revoked (by an
-- owner, or by leaving the org). One entry per approval, unread again at
-- each decision; asking again (pending) takes it away. A decision on your
-- own token, or one nobody made, says nothing. Like the other access
-- entries, it isn't mailed.

ALTER TABLE notifications ADD COLUMN access_token_approval_id uuid REFERENCES token_approvals ON DELETE CASCADE;
ALTER TABLE notifications DROP CONSTRAINT notifications_subject;
ALTER TABLE notifications ADD CONSTRAINT notifications_subject
  CHECK (num_nonnulls(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id) = 1);
ALTER TABLE notifications ALTER COLUMN subject
  SET EXPRESSION AS (coalesce(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id));
CREATE INDEX notifications_access_token ON notifications (access_token_approval_id) WHERE access_token_approval_id IS NOT NULL;

-- +goose StatementBegin
CREATE FUNCTION hagane_token_decision_notice() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  owner_ uuid;
  actor uuid := hagane_current_principal();
BEGIN
  IF NEW.state IS NOT DISTINCT FROM OLD.state THEN
    RETURN NULL;
  END IF;
  SELECT cr.principal_id INTO owner_ FROM credentials cr JOIN principals p ON p.id = cr.principal_id
  WHERE cr.id = NEW.credential_id AND p.kind = 'user' AND p.deleted_at IS NULL;
  IF owner_ IS NULL THEN
    RETURN NULL;
  END IF;
  IF NEW.state = 'pending' THEN
    DELETE FROM notifications WHERE principal_id = owner_ AND access_token_approval_id = NEW.id;
    RETURN NULL;
  END IF;
  IF actor IS NULL OR actor = owner_ THEN
    RETURN NULL;
  END IF;
  INSERT INTO notifications (principal_id, access_token_approval_id, reason, state, event, actor_id, updated_at)
  VALUES (owner_, NEW.id, 'access', 'unread', 'access.token.' || NEW.state, actor, clock_timestamp())
  ON CONFLICT (principal_id, subject) DO UPDATE SET reason = 'access', state = 'unread', event = EXCLUDED.event,
    actor_id = EXCLUDED.actor_id, updated_at = EXCLUDED.updated_at;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The inbox's name for a token approval: org/the token's name, and only
-- for the caller's own token in an org that still exists.
CREATE FUNCTION hagane_token_approval_label(aid uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT o.login || '/' || coalesce(cr.name, '')
  FROM token_approvals a JOIN orgs o ON o.id = a.org_id AND o.deleted_at IS NULL JOIN credentials cr ON cr.id = a.credential_id
  WHERE a.id = aid AND cr.principal_id = hagane_current_principal()
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_token_approval_label(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_token_approval_label(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_token_decision_notice() FROM PUBLIC;

CREATE TRIGGER token_approvals_notice AFTER UPDATE OF state ON token_approvals
  FOR EACH ROW EXECUTE FUNCTION hagane_token_decision_notice();

-- +goose Down
DROP TRIGGER token_approvals_notice ON token_approvals;
DROP FUNCTION hagane_token_decision_notice();
DROP FUNCTION hagane_token_approval_label(uuid);
DELETE FROM notifications WHERE access_token_approval_id IS NOT NULL;
ALTER TABLE notifications ALTER COLUMN subject
  SET EXPRESSION AS (coalesce(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id));
ALTER TABLE notifications DROP CONSTRAINT notifications_subject;
ALTER TABLE notifications ADD CONSTRAINT notifications_subject
  CHECK (num_nonnulls(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id) = 1);
DROP INDEX notifications_access_token;
ALTER TABLE notifications DROP COLUMN access_token_approval_id;
