-- +goose Up
-- CH4 part two, slice 2 (docs/design/chat.md): being given access makes an
-- inbox entry, reason access. Being added to an org, to a team or to a
-- repo (a role on it), or made the human an agent acts for (who manages
-- it), each a subject of its own beside the issue and the conversation,
-- with its cascade. Taking the access away takes the entry.
--
-- Only access someone gave: a grant with no person acting (a migration, a
-- fixture), or one you gave yourself (making an org, accepting an
-- invitation), says nothing. Nothing of it is mailed yet: email takes
-- issues and conversations only.

ALTER TABLE notifications ADD COLUMN access_org_id uuid REFERENCES orgs ON DELETE CASCADE;
ALTER TABLE notifications ADD COLUMN access_team_id uuid REFERENCES teams ON DELETE CASCADE;
ALTER TABLE notifications ADD COLUMN access_repo_id uuid REFERENCES repos ON DELETE CASCADE;
ALTER TABLE notifications ADD COLUMN access_agent_id uuid REFERENCES principals ON DELETE CASCADE;
ALTER TABLE notifications DROP CONSTRAINT notifications_subject;
ALTER TABLE notifications ADD CONSTRAINT notifications_subject
  CHECK (num_nonnulls(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id) = 1);
ALTER TABLE notifications ALTER COLUMN subject
  SET EXPRESSION AS (coalesce(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id));
CREATE INDEX notifications_access_org ON notifications (access_org_id) WHERE access_org_id IS NOT NULL;
CREATE INDEX notifications_access_team ON notifications (access_team_id) WHERE access_team_id IS NOT NULL;
CREATE INDEX notifications_access_repo ON notifications (access_repo_id) WHERE access_repo_id IS NOT NULL;
CREATE INDEX notifications_access_agent ON notifications (access_agent_id) WHERE access_agent_id IS NOT NULL;

-- +goose StatementBegin
-- Reasons, the most personal first: access after assigned.
CREATE OR REPLACE FUNCTION hagane_reason_rank(reason text) RETURNS int
LANGUAGE sql IMMUTABLE AS $$
  SELECT array_position(ARRAY['mention', 'team_mention', 'direct', 'review_requested', 'assigned', 'access', 'channel', 'here', 'author',
                              'participating', 'subscribed', 'watching'], reason)
$$;

-- As 00212's: only an issue's or a conversation's entry is mailed.
CREATE OR REPLACE FUNCTION hagane_email_enqueue() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE wait interval := interval '2 minutes';
BEGIN
  IF NEW.state = 'unread' AND (NEW.issue_id IS NOT NULL OR NEW.conversation_id IS NOT NULL)
     AND NEW.reason = ANY(hagane_email_reasons(NEW.principal_id))
     AND EXISTS (SELECT 1 FROM principals WHERE id = NEW.principal_id AND kind = 'user' AND deleted_at IS NULL) THEN
    IF NEW.part = 'chat' THEN
      wait := make_interval(secs => coalesce((SELECT s.email_delay FROM chat_user_settings s WHERE s.principal_id = NEW.principal_id), 120));
    END IF;
    INSERT INTO email_queue (principal_id, issue_id, conversation_id, reason, event, actor_id, part, part_id, due_at)
    VALUES (NEW.principal_id, NEW.issue_id, NEW.conversation_id, NEW.reason, NEW.event, NEW.actor_id, NEW.part, NEW.part_id, NEW.updated_at + wait);
  END IF;
  RETURN NEW;
END $$;

-- Tells person p of access kind_ (org, team, repo or agent) to target, given
-- by the request's principal: unread again, at the top, if it was told
-- before. Nothing for anyone but a person, nor for access p gave itself
-- or nobody gave.
CREATE FUNCTION hagane_notify_access(p uuid, kind_ text, target uuid) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE actor uuid := hagane_current_principal();
BEGIN
  IF actor IS NULL OR actor = p OR NOT EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind = 'user' AND x.deleted_at IS NULL) THEN
    RETURN;
  END IF;
  INSERT INTO notifications (principal_id, access_org_id, access_team_id, access_repo_id, access_agent_id, reason, state, event, actor_id,
                             updated_at)
  VALUES (p, CASE WHEN kind_ = 'org' THEN target END, CASE WHEN kind_ = 'team' THEN target END,
          CASE WHEN kind_ = 'repo' THEN target END, CASE WHEN kind_ = 'agent' THEN target END,
          'access', 'unread', 'access.' || kind_, actor, clock_timestamp())
  ON CONFLICT (principal_id, subject) DO UPDATE SET reason = 'access', state = 'unread', event = EXCLUDED.event,
    actor_id = EXCLUDED.actor_id, updated_at = EXCLUDED.updated_at;
END $$;

CREATE FUNCTION hagane_access_announce() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    CASE TG_TABLE_NAME
      WHEN 'org_members' THEN DELETE FROM notifications WHERE principal_id = OLD.principal_id AND access_org_id = OLD.org_id;
      WHEN 'team_members' THEN DELETE FROM notifications WHERE principal_id = OLD.principal_id AND access_team_id = OLD.team_id;
      WHEN 'repo_grants' THEN DELETE FROM notifications WHERE principal_id = OLD.principal_id AND access_repo_id = OLD.repo_id;
    END CASE;
    RETURN NULL;
  END IF;
  CASE TG_TABLE_NAME
    WHEN 'org_members' THEN PERFORM hagane_notify_access(NEW.principal_id, 'org', NEW.org_id);
    WHEN 'team_members' THEN PERFORM hagane_notify_access(NEW.principal_id, 'team', NEW.team_id);
    WHEN 'repo_grants' THEN PERFORM hagane_notify_access(NEW.principal_id, 'repo', NEW.repo_id);
  END CASE;
  RETURN NULL;
END $$;

-- An agent's human (on_behalf_of) manages it: the new one is told, the
-- old one's entry goes.
CREATE FUNCTION hagane_agent_manager_announce() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.kind <> 'agent' OR NEW.on_behalf_of IS NOT DISTINCT FROM (CASE WHEN TG_OP = 'UPDATE' THEN OLD.on_behalf_of END) THEN
    RETURN NULL;
  END IF;
  IF TG_OP = 'UPDATE' AND OLD.on_behalf_of IS NOT NULL THEN
    DELETE FROM notifications WHERE principal_id = OLD.on_behalf_of AND access_agent_id = NEW.id;
  END IF;
  IF NEW.on_behalf_of IS NOT NULL THEN
    PERFORM hagane_notify_access(NEW.on_behalf_of, 'agent', NEW.id);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd

CREATE TRIGGER org_members_access AFTER INSERT OR DELETE ON org_members FOR EACH ROW EXECUTE FUNCTION hagane_access_announce();
CREATE TRIGGER team_members_access AFTER INSERT OR DELETE ON team_members FOR EACH ROW EXECUTE FUNCTION hagane_access_announce();
CREATE TRIGGER repo_grants_access AFTER INSERT OR DELETE ON repo_grants FOR EACH ROW EXECUTE FUNCTION hagane_access_announce();
CREATE TRIGGER principals_agent_manager AFTER INSERT OR UPDATE OF on_behalf_of ON principals
  FOR EACH ROW EXECUTE FUNCTION hagane_agent_manager_announce();

REVOKE ALL ON FUNCTION hagane_notify_access(uuid, text, uuid) FROM PUBLIC;

-- +goose Down
DROP TRIGGER principals_agent_manager ON principals;
DROP TRIGGER repo_grants_access ON repo_grants;
DROP TRIGGER team_members_access ON team_members;
DROP TRIGGER org_members_access ON org_members;
DROP FUNCTION hagane_agent_manager_announce();
DROP FUNCTION hagane_access_announce();
DROP FUNCTION hagane_notify_access(uuid, text, uuid);
DELETE FROM notifications WHERE issue_id IS NULL AND conversation_id IS NULL;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_email_enqueue() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE wait interval := interval '2 minutes';
BEGIN
  IF NEW.state = 'unread' AND NEW.reason = ANY(hagane_email_reasons(NEW.principal_id))
     AND EXISTS (SELECT 1 FROM principals WHERE id = NEW.principal_id AND kind = 'user' AND deleted_at IS NULL) THEN
    IF NEW.part = 'chat' THEN
      wait := make_interval(secs => coalesce((SELECT s.email_delay FROM chat_user_settings s WHERE s.principal_id = NEW.principal_id), 120));
    END IF;
    INSERT INTO email_queue (principal_id, issue_id, conversation_id, reason, event, actor_id, part, part_id, due_at)
    VALUES (NEW.principal_id, NEW.issue_id, NEW.conversation_id, NEW.reason, NEW.event, NEW.actor_id, NEW.part, NEW.part_id, NEW.updated_at + wait);
  END IF;
  RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION hagane_reason_rank(reason text) RETURNS int
LANGUAGE sql IMMUTABLE AS $$
  SELECT array_position(ARRAY['mention', 'team_mention', 'direct', 'review_requested', 'assigned', 'channel', 'here', 'author', 'participating', 'subscribed', 'watching'], reason)
$$;
-- +goose StatementEnd

ALTER TABLE notifications ALTER COLUMN subject SET EXPRESSION AS (coalesce(issue_id, conversation_id));
DROP INDEX notifications_access_agent;
DROP INDEX notifications_access_repo;
DROP INDEX notifications_access_team;
DROP INDEX notifications_access_org;
ALTER TABLE notifications DROP CONSTRAINT notifications_subject;
ALTER TABLE notifications ADD CONSTRAINT notifications_subject CHECK (num_nonnulls(issue_id, conversation_id) = 1);
ALTER TABLE notifications DROP COLUMN access_agent_id;
ALTER TABLE notifications DROP COLUMN access_repo_id;
ALTER TABLE notifications DROP COLUMN access_team_id;
ALTER TABLE notifications DROP COLUMN access_org_id;
