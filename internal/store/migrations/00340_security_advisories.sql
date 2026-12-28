-- +goose Up
-- Private vulnerability reports and repository security advisories
-- (docs/design/security-advisories.md). An advisory's insiders are the
-- repo's managers (repo.advisories.write), its author and its
-- collaborators; everyone who sees the repo sees it once it is published.
-- Agents never see one before then.

-- Private vulnerability reporting, off by default as on GitHub.
ALTER TABLE repos ADD COLUMN private_vulnerability_reporting boolean NOT NULL DEFAULT false;

CREATE TABLE security_advisories (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id   uuid NOT NULL REFERENCES enterprises,
  repo_id         uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  -- HGSA- and three groups of four from GHSA's alphabet.
  ghsa_id         text NOT NULL UNIQUE CHECK (ghsa_id ~ '^HGSA(-[23456789cfghjmpqrvwx]{4}){3}$'),
  state           text NOT NULL CHECK (state IN ('triage', 'draft', 'published', 'closed')),
  -- It came as a private vulnerability report.
  reported        boolean NOT NULL,
  summary         text NOT NULL CHECK (length(summary) BETWEEN 1 AND 1024 AND summary !~ '[[:cntrl:]]'),
  description     text NOT NULL DEFAULT '' CHECK (length(description) <= 65536),
  severity        text CHECK (severity IN ('critical', 'high', 'medium', 'low')),
  cvss_vector     text CHECK (length(cvss_vector) <= 200 AND cvss_vector ~ '^CVSS:3\.[01]/'),
  cvss_score      numeric(3,1) CHECK (cvss_score BETWEEN 0 AND 10),
  cwe_ids         text[] NOT NULL DEFAULT '{}'
    CHECK (cardinality(cwe_ids) <= 20 AND array_to_string(cwe_ids, ' ') ~ '^(CWE-[0-9]{1,5}( |$))*$'),
  -- The affected packages, as the API has them (the server checks each).
  vulnerabilities jsonb NOT NULL DEFAULT '[]'
    CHECK (jsonb_typeof(vulnerabilities) = 'array' AND jsonb_array_length(vulnerabilities) <= 50),
  author_id       uuid REFERENCES principals ON DELETE SET NULL,
  created_at      timestamptz NOT NULL,
  updated_at      timestamptz NOT NULL,
  accepted_at     timestamptz,
  published_at    timestamptz,
  published_by    uuid REFERENCES principals ON DELETE SET NULL,
  closed_at       timestamptz,
  closed_by       uuid REFERENCES principals ON DELETE SET NULL,
  CHECK ((cvss_vector IS NULL) = (cvss_score IS NULL)),
  CHECK ((state = 'published') = (published_at IS NOT NULL)),
  CHECK ((state = 'closed') = (closed_at IS NOT NULL)),
  CHECK (state <> 'triage' OR (reported AND accepted_at IS NULL))
);
CREATE INDEX security_advisories_repo ON security_advisories (repo_id, created_at DESC);

-- People a manager adds to a report or a draft, who see and edit it.
CREATE TABLE security_advisory_collaborators (
  advisory_id  uuid NOT NULL REFERENCES security_advisories ON DELETE CASCADE,
  principal_id uuid NOT NULL REFERENCES principals ON DELETE CASCADE,
  added_by     uuid REFERENCES principals ON DELETE SET NULL,
  at           timestamptz NOT NULL,
  PRIMARY KEY (advisory_id, principal_id)
);
CREATE INDEX security_advisory_collaborators_principal ON security_advisory_collaborators (principal_id);

-- The private conversation: its insiders' only, published or not.
CREATE TABLE security_advisory_comments (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  advisory_id uuid NOT NULL REFERENCES security_advisories ON DELETE CASCADE,
  author_id   uuid REFERENCES principals ON DELETE SET NULL,
  body        text NOT NULL CHECK (length(body) BETWEEN 1 AND 65536),
  created_at  timestamptz NOT NULL
);
CREATE INDEX security_advisory_comments_advisory ON security_advisory_comments (advisory_id, created_at);

-- +goose StatementBegin
-- Whether p, with credential c (null: p's own permissions), is an insider of
-- advisory aid of repo rid, whose author is author: a manager, its author
-- or a collaborator, while they see the repo. Never an agent. A narrowed
-- credential reads its owner's own reports, and the drafts they help with,
-- only when it names repo.advisories.write and the repo.
CREATE FUNCTION hagane_advisory_insider(p uuid, c uuid, rid uuid, aid uuid, author uuid) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE perms text[];
BEGIN
  IF p IS NULL OR NOT EXISTS (SELECT 1 FROM principals x WHERE x.id = p AND x.kind <> 'agent' AND x.deleted_at IS NULL) THEN
    RETURN false;
  END IF;
  perms := hagane_effective_repo_perms(p, c, rid);
  IF NOT coalesce('repo.metadata.read' = ANY(perms), false) THEN RETURN false; END IF;
  IF 'repo.advisories.write' = ANY(perms) THEN RETURN true; END IF;
  RETURN (author = p OR EXISTS (SELECT 1 FROM security_advisory_collaborators k WHERE k.advisory_id = aid AND k.principal_id = p))
    AND (c IS NULL OR hagane_window_credential(c) OR EXISTS (SELECT 1 FROM credentials x WHERE x.id = c
      AND (x.permissions IS NULL OR 'repo.advisories.write' = ANY(x.permissions))
      AND (x.repo_ids IS NULL OR rid = ANY(x.repo_ids))));
END $$;

-- The same for the request.
CREATE FUNCTION hagane_request_advisory_insider(rid uuid, aid uuid, author uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_advisory_insider(hagane_current_principal(), hagane_current_credential(), rid, aid, author)
$$;

-- Whether the request manages repo rid's advisories. Never an agent.
CREATE FUNCTION hagane_advisory_manager(rid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM principals x WHERE x.id = hagane_current_principal() AND x.kind <> 'agent')
    AND coalesce('repo.advisories.write' = ANY(hagane_request_repo_perms(rid)), false)
$$;

-- Whether the request sees an advisory: published, to whoever sees the
-- repo; otherwise to its insiders.
CREATE FUNCTION hagane_sees_advisory(rid uuid, aid uuid, state text, author uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN state = 'published' THEN coalesce('repo.metadata.read' = ANY(hagane_request_repo_perms(rid)), false)
    ELSE hagane_request_advisory_insider(rid, aid, author) END
$$;

-- What a policy can't see: only a manager changes the state, and only as
-- docs/design/security-advisories.md §1 has it; an advisory's id, repo,
-- author and origin never change.
CREATE FUNCTION hagane_advisory_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.id <> OLD.id OR NEW.enterprise_id <> OLD.enterprise_id OR NEW.repo_id <> OLD.repo_id OR NEW.ghsa_id <> OLD.ghsa_id
     OR NEW.reported <> OLD.reported OR NEW.author_id IS DISTINCT FROM OLD.author_id OR NEW.created_at <> OLD.created_at THEN
    RAISE EXCEPTION 'an advisory''s id, repo, author and origin are fixed' USING ERRCODE = 'check_violation', CONSTRAINT = 'security_advisories_fixed';
  END IF;
  -- When it was accepted, published and closed, and by whom, follow the
  -- state, and nothing else sets them.
  NEW.accepted_at := OLD.accepted_at;
  NEW.published_at := OLD.published_at;
  NEW.published_by := OLD.published_by;
  NEW.closed_at := OLD.closed_at;
  NEW.closed_by := OLD.closed_by;
  IF NEW.state = OLD.state THEN
    RETURN NEW;
  END IF;
  IF NOT hagane_advisory_manager(NEW.repo_id) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  IF NOT ((OLD.state = 'triage' AND NEW.state IN ('draft', 'closed'))
       OR (OLD.state = 'draft' AND NEW.state IN ('published', 'closed'))
       OR (OLD.state = 'closed' AND NEW.state = 'draft')
       OR (OLD.state = 'closed' AND NEW.state = 'triage' AND OLD.reported AND OLD.accepted_at IS NULL)) THEN
    RAISE EXCEPTION 'an advisory doesn''t go from % to %', OLD.state, NEW.state
      USING ERRCODE = 'check_violation', CONSTRAINT = 'security_advisories_state';
  END IF;
  IF NEW.state = 'draft' AND OLD.state = 'triage' THEN
    NEW.accepted_at := NEW.updated_at;
  END IF;
  IF NEW.state = 'published' THEN
    NEW.published_at := NEW.updated_at;
    NEW.published_by := hagane_current_principal();
  END IF;
  IF NEW.state = 'closed' THEN
    NEW.closed_at := NEW.updated_at;
    NEW.closed_by := hagane_current_principal();
  ELSE
    NEW.closed_at := NULL;
    NEW.closed_by := NULL;
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_advisory_insider(uuid, uuid, uuid, uuid, uuid), hagane_advisory_guard() FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_request_advisory_insider(uuid, uuid, uuid), hagane_advisory_manager(uuid),
  hagane_sees_advisory(uuid, uuid, text, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_request_advisory_insider(uuid, uuid, uuid), hagane_advisory_manager(uuid),
  hagane_sees_advisory(uuid, uuid, text, uuid) TO hagane_app;
CREATE TRIGGER security_advisories_guard BEFORE UPDATE ON security_advisories FOR EACH ROW EXECUTE FUNCTION hagane_advisory_guard();

ALTER TABLE security_advisories ENABLE ROW LEVEL SECURITY;
CREATE POLICY security_advisories_read ON security_advisories FOR SELECT TO hagane_app
  USING (hagane_sees_advisory(repo_id, id, state, author_id));
-- A manager's draft, or a report while the repo takes them, by someone
-- (not an agent) who reads its code.
CREATE POLICY security_advisories_insert ON security_advisories FOR INSERT TO hagane_app
  WITH CHECK (author_id = hagane_current_principal() AND published_at IS NULL AND closed_at IS NULL AND accepted_at IS NULL
    AND EXISTS (SELECT 1 FROM repos r WHERE r.id = repo_id AND r.enterprise_id = security_advisories.enterprise_id AND r.deleted_at IS NULL)
    AND ((state = 'draft' AND NOT reported AND hagane_advisory_manager(repo_id))
      OR (state = 'triage' AND reported
        AND EXISTS (SELECT 1 FROM repos r WHERE r.id = repo_id AND r.private_vulnerability_reporting)
        AND EXISTS (SELECT 1 FROM principals x WHERE x.id = hagane_current_principal() AND x.kind <> 'agent')
        AND coalesce('repo.contents.read' = ANY(hagane_request_repo_perms(repo_id)), false))));
-- Managers edit any; its author and collaborators a report's or a draft's
-- text (the guard keeps the state to managers).
CREATE POLICY security_advisories_update ON security_advisories FOR UPDATE TO hagane_app
  USING (hagane_advisory_manager(repo_id) OR (state IN ('triage', 'draft') AND hagane_request_advisory_insider(repo_id, id, author_id)))
  WITH CHECK (hagane_advisory_manager(repo_id) OR (state IN ('triage', 'draft') AND hagane_request_advisory_insider(repo_id, id, author_id)));
GRANT SELECT, INSERT, UPDATE ON security_advisories TO hagane_app;

ALTER TABLE security_advisory_collaborators ENABLE ROW LEVEL SECURITY;
CREATE POLICY security_advisory_collaborators_read ON security_advisory_collaborators FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM security_advisories a WHERE a.id = advisory_id AND hagane_request_advisory_insider(a.repo_id, a.id, a.author_id)));
-- A manager adds people who see the repo, while it isn't published.
CREATE POLICY security_advisory_collaborators_write ON security_advisory_collaborators FOR INSERT TO hagane_app
  WITH CHECK (added_by = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM security_advisories a WHERE a.id = advisory_id AND a.state <> 'published' AND hagane_advisory_manager(a.repo_id)
      AND 'repo.metadata.read' = ANY(hagane_principal_repo_perms(principal_id, a.repo_id)))
    AND EXISTS (SELECT 1 FROM principals x WHERE x.id = principal_id AND x.kind = 'user' AND x.deleted_at IS NULL));
CREATE POLICY security_advisory_collaborators_drop ON security_advisory_collaborators FOR DELETE TO hagane_app
  USING (EXISTS (SELECT 1 FROM security_advisories a WHERE a.id = advisory_id AND hagane_advisory_manager(a.repo_id)));
GRANT SELECT, INSERT, DELETE ON security_advisory_collaborators TO hagane_app;

ALTER TABLE security_advisory_comments ENABLE ROW LEVEL SECURITY;
CREATE POLICY security_advisory_comments_read ON security_advisory_comments FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM security_advisories a WHERE a.id = advisory_id AND hagane_request_advisory_insider(a.repo_id, a.id, a.author_id)));
CREATE POLICY security_advisory_comments_write ON security_advisory_comments FOR INSERT TO hagane_app
  WITH CHECK (author_id = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM security_advisories a WHERE a.id = advisory_id AND hagane_request_advisory_insider(a.repo_id, a.id, a.author_id)));
GRANT SELECT, INSERT ON security_advisory_comments TO hagane_app;

-- The inbox: an advisory is a subject of its own, read under its policy.
ALTER TABLE notifications ADD COLUMN advisory_id uuid REFERENCES security_advisories ON DELETE CASCADE;
ALTER TABLE notifications DROP CONSTRAINT notifications_subject;
ALTER TABLE notifications ADD CONSTRAINT notifications_subject
  CHECK (num_nonnulls(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id, release_id, advisory_id) = 1);
ALTER TABLE notifications ALTER COLUMN subject
  SET EXPRESSION AS (coalesce(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id, release_id, advisory_id));
CREATE INDEX notifications_advisory ON notifications (advisory_id) WHERE advisory_id IS NOT NULL;
-- Managers' entries (reason security) may be routed to your Hagane
-- conversation, which reads the inbox under the same policies.
ALTER TABLE chat_user_settings DROP CONSTRAINT chat_user_settings_chat_reasons_check;
ALTER TABLE chat_user_settings ADD CONSTRAINT chat_user_settings_chat_reasons_check
  CHECK (chat_reasons <@ ARRAY['mention', 'team_mention', 'direct', 'review_requested', 'assigned', 'access', 'channel', 'here', 'author',
                               'participating', 'subscribed', 'watching', 'security']);

-- +goose StatementBegin
-- Tells advisory aid's insiders, all but the caller, that event happened:
-- its author (author), its collaborators (participating) and the people of
-- the repo's org who manage its advisories (security). Not mailed. The
-- caller must be an insider.
CREATE FUNCTION hagane_advisory_notify(aid uuid, event_ text, at_ timestamptz) RETURNS integer
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE a security_advisories; me uuid := hagane_current_principal(); n integer;
BEGIN
  SELECT x.* INTO a FROM security_advisories x WHERE x.id = aid;
  IF a.id IS NULL OR NOT hagane_request_advisory_insider(a.repo_id, a.id, a.author_id) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  WITH who AS (
    SELECT a.author_id AS id, 1 AS rank, 'author' AS reason WHERE a.author_id IS NOT NULL
    UNION ALL SELECT k.principal_id, 2, 'participating' FROM security_advisory_collaborators k WHERE k.advisory_id = aid
    UNION ALL SELECT m.principal_id, 3, 'security' FROM org_members m JOIN repos r ON r.org_id = m.org_id AND r.id = a.repo_id
      JOIN principals p ON p.id = m.principal_id AND p.kind = 'user' AND p.deleted_at IS NULL
      WHERE 'repo.advisories.write' = ANY(hagane_principal_repo_perms(m.principal_id, a.repo_id))
  ),
  best AS (
    SELECT DISTINCT ON (w.id) w.id, w.reason FROM who w
    JOIN principals p ON p.id = w.id AND p.kind = 'user' AND p.deleted_at IS NULL
    WHERE w.id IS DISTINCT FROM me AND hagane_advisory_insider(w.id, NULL, a.repo_id, a.id, a.author_id)
    ORDER BY w.id, w.rank
  )
  INSERT INTO notifications (principal_id, advisory_id, reason, state, event, actor_id, updated_at)
  SELECT b.id, aid, b.reason, 'unread', event_, me, at_ FROM best b
  ON CONFLICT (principal_id, subject) DO UPDATE SET reason = excluded.reason, state = 'unread', event = excluded.event,
    actor_id = excluded.actor_id, updated_at = excluded.updated_at, part = '', part_id = NULL;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_advisory_notify(uuid, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_advisory_notify(uuid, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_advisory_notify(uuid, text, timestamptz);
DELETE FROM notifications WHERE advisory_id IS NOT NULL;
UPDATE chat_user_settings SET chat_reasons = array_remove(chat_reasons, 'security') WHERE 'security' = ANY(chat_reasons);
ALTER TABLE chat_user_settings DROP CONSTRAINT chat_user_settings_chat_reasons_check;
ALTER TABLE chat_user_settings ADD CONSTRAINT chat_user_settings_chat_reasons_check
  CHECK (chat_reasons <@ ARRAY['mention', 'team_mention', 'direct', 'review_requested', 'assigned', 'access', 'channel', 'here', 'author',
                               'participating', 'subscribed', 'watching']);
ALTER TABLE notifications ALTER COLUMN subject
  SET EXPRESSION AS (coalesce(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id, release_id));
ALTER TABLE notifications DROP CONSTRAINT notifications_subject;
ALTER TABLE notifications ADD CONSTRAINT notifications_subject
  CHECK (num_nonnulls(issue_id, conversation_id, access_org_id, access_team_id, access_repo_id, access_agent_id, access_token_approval_id, release_id) = 1);
DROP INDEX notifications_advisory;
ALTER TABLE notifications DROP COLUMN advisory_id;
DROP TABLE security_advisory_comments;
DROP TABLE security_advisory_collaborators;
DROP TRIGGER security_advisories_guard ON security_advisories;
DROP TABLE security_advisories;
DROP FUNCTION hagane_sees_advisory(uuid, uuid, text, uuid);
DROP FUNCTION hagane_advisory_guard();
DROP FUNCTION hagane_advisory_manager(uuid);
DROP FUNCTION hagane_request_advisory_insider(uuid, uuid, uuid);
DROP FUNCTION hagane_advisory_insider(uuid, uuid, uuid, uuid, uuid);
ALTER TABLE repos DROP COLUMN private_vulnerability_reporting;
