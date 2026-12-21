-- +goose Up
-- Issues (S3). Issues and, later, pull requests share one number sequence
-- per repo (kind). Everything here is read with repo.issues.read on the
-- repo, through RLS; what a request may change past that (a writer's
-- triage, a poster's own edits, the lock) the server decides with the
-- caller's effective permissions. Deletes are soft and audited.
CREATE TABLE issue_numbers (
  repo_id uuid PRIMARY KEY REFERENCES repos(id) ON DELETE CASCADE,
  last    bigint NOT NULL
);

CREATE TABLE milestones (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id     uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  title       text NOT NULL CHECK (length(title) BETWEEN 1 AND 100),
  description text NOT NULL DEFAULT '' CHECK (length(description) <= 10000),
  due_on      date,
  state       text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'closed')),
  closed_at   timestamptz,
  created_at  timestamptz NOT NULL,
  updated_at  timestamptz NOT NULL
);
CREATE UNIQUE INDEX milestones_title ON milestones (repo_id, lower(title));

CREATE TABLE labels (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id     uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 50 AND name !~ '[[:cntrl:]]'),
  color       text NOT NULL CHECK (color ~ '^#[0-9a-f]{6}$'),
  description text NOT NULL DEFAULT '' CHECK (length(description) <= 200),
  -- An exclusive label's scope (the name up to its last "/") allows one
  -- label of that scope per issue.
  exclusive   boolean NOT NULL DEFAULT false,
  archived_at timestamptz,
  created_at  timestamptz NOT NULL,
  updated_at  timestamptz NOT NULL
);
CREATE UNIQUE INDEX labels_name ON labels (repo_id, lower(name));

CREATE TABLE issues (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id         uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  number          bigint NOT NULL,
  kind            text NOT NULL DEFAULT 'issue' CHECK (kind IN ('issue', 'pull')),
  title           text NOT NULL CHECK (length(title) BETWEEN 1 AND 256),
  body            text NOT NULL DEFAULT '' CHECK (length(body) <= 65536),
  state           text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'closed')),
  state_reason    text CHECK (state_reason IN ('completed', 'not_planned', 'duplicate', 'reopened')),
  author_id       uuid REFERENCES principals(id) ON DELETE SET NULL,
  on_behalf_of    uuid REFERENCES principals(id) ON DELETE SET NULL,
  milestone_id    uuid REFERENCES milestones(id) ON DELETE SET NULL,
  locked_at       timestamptz,
  lock_reason     text CHECK (lock_reason IN ('off_topic', 'too_heated', 'resolved', 'spam')),
  comments        integer NOT NULL DEFAULT 0,
  created_at      timestamptz NOT NULL,
  updated_at      timestamptz NOT NULL,
  closed_at       timestamptz,
  closed_by       uuid REFERENCES principals(id) ON DELETE SET NULL,
  deleted_at      timestamptz,
  deleted_by      uuid REFERENCES principals(id) ON DELETE SET NULL,
  UNIQUE (repo_id, number),
  CHECK ((state = 'closed') = (closed_at IS NOT NULL))
);
CREATE INDEX issues_list ON issues (repo_id, kind, state, number DESC) WHERE deleted_at IS NULL;
CREATE INDEX issues_updated ON issues (repo_id, updated_at DESC) WHERE deleted_at IS NULL;
CREATE INDEX issues_author ON issues (author_id) WHERE deleted_at IS NULL;
CREATE INDEX issues_milestone ON issues (milestone_id) WHERE milestone_id IS NOT NULL;
-- What a text query matches: the title, and the body's start.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_search(title text, body text) RETURNS tsvector
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT setweight(to_tsvector('simple'::regconfig, title), 'A') || setweight(to_tsvector('simple'::regconfig, left(body, 20000)), 'B')
$$;
-- +goose StatementEnd
CREATE INDEX issues_search ON issues USING gin (hagane_issue_search(title, body)) WHERE deleted_at IS NULL;

CREATE TABLE issue_labels (
  issue_id uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  label_id uuid NOT NULL REFERENCES labels(id) ON DELETE CASCADE,
  PRIMARY KEY (issue_id, label_id)
);
CREATE INDEX issue_labels_label ON issue_labels (label_id);

CREATE TABLE issue_assignees (
  issue_id     uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  PRIMARY KEY (issue_id, principal_id)
);
CREATE INDEX issue_assignees_principal ON issue_assignees (principal_id);

-- Orders an issue's timeline (comments and events) where times tie.
CREATE SEQUENCE issue_timeline_pos;
GRANT USAGE ON SEQUENCE issue_timeline_pos TO hagane_app;

CREATE TABLE issue_comments (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  issue_id     uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  repo_id      uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  author_id    uuid REFERENCES principals(id) ON DELETE SET NULL,
  on_behalf_of uuid REFERENCES principals(id) ON DELETE SET NULL,
  body         text NOT NULL CHECK (length(body) BETWEEN 1 AND 65536),
  created_at   timestamptz NOT NULL,
  updated_at   timestamptz NOT NULL,
  edited_at    timestamptz,
  deleted_at   timestamptz,
  deleted_by   uuid REFERENCES principals(id) ON DELETE SET NULL,
  pos          bigint NOT NULL DEFAULT nextval('issue_timeline_pos')
);
CREATE INDEX issue_comments_issue ON issue_comments (issue_id, created_at, pos);

-- The timeline's other entries: closed, reopened, labeled, assigned,
-- renamed, locked, ... (kind), with what changed (data).
CREATE TABLE issue_events (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  issue_id     uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  repo_id      uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  kind         text NOT NULL CHECK (kind ~ '^[a-z_]+$'),
  actor_id     uuid REFERENCES principals(id) ON DELETE SET NULL,
  on_behalf_of uuid REFERENCES principals(id) ON DELETE SET NULL,
  data         jsonb NOT NULL DEFAULT '{}',
  at           timestamptz NOT NULL,
  pos          bigint NOT NULL DEFAULT nextval('issue_timeline_pos')
);
CREATE INDEX issue_events_issue ON issue_events (issue_id, at, pos);

CREATE TABLE reactions (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id      uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  issue_id     uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  comment_id   uuid REFERENCES issue_comments(id) ON DELETE CASCADE,
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  content      text NOT NULL CHECK (content IN ('+1', '-1', 'laugh', 'hooray', 'confused', 'heart', 'rocket', 'eyes')),
  created_at   timestamptz NOT NULL
);
CREATE UNIQUE INDEX reactions_one ON reactions (issue_id, coalesce(comment_id, '00000000-0000-0000-0000-000000000000'), principal_id, content);

-- The next number in repo rid, for an issue or a pull request.
-- +goose StatementBegin
CREATE FUNCTION hagane_next_issue_number(rid uuid) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  n bigint;
BEGIN
  IF NOT 'repo.issues.create' = ANY(hagane_request_repo_perms(rid)) THEN
    RAISE EXCEPTION 'insufficient privilege' USING ERRCODE = '42501';
  END IF;
  INSERT INTO issue_numbers (repo_id, last) VALUES (rid, 1)
  ON CONFLICT (repo_id) DO UPDATE SET last = issue_numbers.last + 1
  RETURNING last INTO n;
  RETURN n;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_next_issue_number(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_next_issue_number(uuid) TO hagane_app;

-- Keeps issues.comments in step with the visible comments.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_comment_count() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  iid uuid := coalesce(NEW.issue_id, OLD.issue_id);
BEGIN
  UPDATE issues SET comments = (SELECT count(*) FROM issue_comments WHERE issue_id = iid AND deleted_at IS NULL)
  WHERE id = iid;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER issue_comments_count AFTER INSERT OR UPDATE OF deleted_at OR DELETE ON issue_comments
  FOR EACH ROW EXECUTE FUNCTION hagane_issue_comment_count();

-- Who these principals are, for showing authors, assignees and actors on
-- what the caller can read: a public repo's issues are read across
-- enterprises, past principals' RLS. Only what a byline shows.
-- +goose StatementBegin
CREATE FUNCTION hagane_principal_refs(ids uuid[])
RETURNS TABLE (id uuid, login text, kind text, display_name text, on_behalf_login text, avatar_hash text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id, p.login, p.kind, p.display_name, coalesce(h.login, ''), coalesce(a.hash, '')
  FROM principals p
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  LEFT JOIN avatars a ON a.principal_id = p.id
  WHERE p.id = ANY(ids) AND p.deleted_at IS NULL
$$;
-- +goose StatementEnd

-- The principal login names, if they may be assigned issues in repo rid:
-- they can read its issues themselves.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_assignee(rid uuid, login_ text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id FROM principals p
  WHERE lower(p.login) = lower(login_) AND p.deleted_at IS NULL
    AND p.enterprise_id = (SELECT enterprise_id FROM repos WHERE id = rid)
    AND 'repo.issues.read' = ANY(hagane_effective_repo_perms(p.id, NULL, rid))
    AND 'repo.issues.read' = ANY(hagane_request_repo_perms(rid))
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_principal_refs(uuid[]), hagane_issue_assignee(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_principal_refs(uuid[]), hagane_issue_assignee(uuid, text) TO hagane_app;

-- RLS: read with repo.issues.read; write with the permission the change
-- needs at least (the server checks the rest).
ALTER TABLE issue_numbers ENABLE ROW LEVEL SECURITY; -- only through hagane_next_issue_number
ALTER TABLE issues ENABLE ROW LEVEL SECURITY;
CREATE POLICY issues_read ON issues FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY issues_insert ON issues FOR INSERT TO hagane_app
  WITH CHECK ('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY issues_update ON issues FOR UPDATE TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, UPDATE ON issues TO hagane_app;

ALTER TABLE issue_comments ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_comments_read ON issue_comments FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY issue_comments_insert ON issue_comments FOR INSERT TO hagane_app
  WITH CHECK ('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = issue_comments.repo_id));
CREATE POLICY issue_comments_update ON issue_comments FOR UPDATE TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, UPDATE ON issue_comments TO hagane_app;

ALTER TABLE issue_events ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_events_read ON issue_events FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY issue_events_insert ON issue_events FOR INSERT TO hagane_app
  WITH CHECK ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = issue_events.repo_id));
GRANT SELECT, INSERT ON issue_events TO hagane_app;

ALTER TABLE labels ENABLE ROW LEVEL SECURITY;
CREATE POLICY labels_read ON labels FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY labels_write ON labels FOR ALL TO hagane_app
  USING ('repo.labels.write' = ANY(hagane_request_repo_perms(repo_id)))
  WITH CHECK ('repo.labels.write' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON labels TO hagane_app;

ALTER TABLE milestones ENABLE ROW LEVEL SECURITY;
CREATE POLICY milestones_read ON milestones FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY milestones_write ON milestones FOR ALL TO hagane_app
  USING ('repo.labels.write' = ANY(hagane_request_repo_perms(repo_id)))
  WITH CHECK ('repo.labels.write' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON milestones TO hagane_app;

ALTER TABLE issue_labels ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_labels_read ON issue_labels FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id));
CREATE POLICY issue_labels_write ON issue_labels FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(i.repo_id))))
  WITH CHECK (EXISTS (SELECT 1 FROM issues i JOIN labels l ON l.id = label_id AND l.repo_id = i.repo_id
    WHERE i.id = issue_id AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(i.repo_id))));
GRANT SELECT, INSERT, DELETE ON issue_labels TO hagane_app;

ALTER TABLE issue_assignees ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_assignees_read ON issue_assignees FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id));
CREATE POLICY issue_assignees_write ON issue_assignees FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(i.repo_id))))
  WITH CHECK (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND 'repo.issues.triage' = ANY(hagane_request_repo_perms(i.repo_id))));
GRANT SELECT, INSERT, DELETE ON issue_assignees TO hagane_app;

ALTER TABLE reactions ENABLE ROW LEVEL SECURITY;
CREATE POLICY reactions_read ON reactions FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY reactions_own ON reactions FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal())
  WITH CHECK (principal_id = hagane_current_principal() AND 'repo.issues.create' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = reactions.repo_id));
GRANT SELECT, INSERT, DELETE ON reactions TO hagane_app;

-- +goose Down
DROP TABLE reactions;
DROP TABLE issue_events;
DROP TABLE issue_comments;
DROP TABLE issue_assignees;
DROP TABLE issue_labels;
DROP TABLE issues;
DROP TABLE labels;
DROP TABLE milestones;
DROP TABLE issue_numbers;
DROP SEQUENCE issue_timeline_pos;
DROP FUNCTION hagane_next_issue_number(uuid);
DROP FUNCTION hagane_principal_refs(uuid[]);
DROP FUNCTION hagane_issue_assignee(uuid, text);
DROP FUNCTION hagane_issue_comment_count();
DROP FUNCTION hagane_issue_search(text, text);
