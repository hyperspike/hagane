-- +goose Up
-- Pinned issues, saved replies and edit history (docs/design/everyday.md,
-- D4).

-- Up to three issues pinned to the top of a repo's list, in order. Read by
-- whoever sees the issue; pinned with repo.issues.triage.
CREATE TABLE issue_pins (
  issue_id  uuid PRIMARY KEY REFERENCES issues(id) ON DELETE CASCADE,
  repo_id   uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  position  smallint NOT NULL CHECK (position BETWEEN 0 AND 2),
  pinned_by uuid REFERENCES principals(id) ON DELETE SET NULL,
  at        timestamptz NOT NULL,
  UNIQUE (repo_id, position) DEFERRABLE INITIALLY DEFERRED
);
ALTER TABLE issue_pins ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_pins_read ON issue_pins FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id));
CREATE POLICY issue_pins_write ON issue_pins FOR ALL TO hagane_app
  USING ('repo.issues.triage' = ANY(hagane_request_repo_perms(repo_id)))
  WITH CHECK ('repo.issues.triage' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = issue_pins.repo_id AND i.kind = 'issue' AND NOT i.confidential AND i.deleted_at IS NULL));
GRANT SELECT, INSERT, UPDATE, DELETE ON issue_pins TO hagane_app;

-- A pin is seen by everyone who reads the repo's issues, so an issue made
-- confidential, or deleted, is unpinned and the rest close up.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_pin_drop() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  pos smallint;
BEGIN
  DELETE FROM issue_pins WHERE issue_id = NEW.id RETURNING position INTO pos;
  IF pos IS NOT NULL THEN
    UPDATE issue_pins SET position = position - 1 WHERE repo_id = NEW.repo_id AND position > pos;
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_issue_pin_drop() FROM PUBLIC;
CREATE TRIGGER issues_pin_drop AFTER UPDATE OF confidential, deleted_at ON issues
  FOR EACH ROW WHEN ((NEW.confidential AND NOT OLD.confidential) OR (NEW.deleted_at IS NOT NULL AND OLD.deleted_at IS NULL))
  EXECUTE FUNCTION hagane_issue_pin_drop();

-- Your saved replies, for any composer: at most 100.
CREATE TABLE saved_replies (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  principal_id uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  title        text NOT NULL CHECK (length(title) BETWEEN 1 AND 100 AND title !~ '[[:cntrl:]]'),
  body         text NOT NULL CHECK (length(body) BETWEEN 1 AND 65536),
  created_at   timestamptz NOT NULL,
  updated_at   timestamptz NOT NULL
);
CREATE INDEX saved_replies_mine ON saved_replies (principal_id, lower(title));
ALTER TABLE saved_replies ENABLE ROW LEVEL SECURITY;
CREATE POLICY saved_replies_own ON saved_replies FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal())
  WITH CHECK (principal_id = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM principals p WHERE p.id = principal_id AND p.kind = 'user' AND p.deleted_at IS NULL));
GRANT SELECT, INSERT, UPDATE, DELETE ON saved_replies TO hagane_app;

-- +goose StatementBegin
CREATE FUNCTION hagane_saved_replies_limit() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM pg_advisory_xact_lock(hashtextextended('saved_replies:' || NEW.principal_id, 0));
  IF (SELECT count(*) FROM saved_replies WHERE principal_id = NEW.principal_id) >= 100 THEN
    RAISE EXCEPTION 'at most 100 saved replies' USING ERRCODE = 'check_violation', CONSTRAINT = 'saved_replies_limit';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_saved_replies_limit() FROM PUBLIC;
CREATE TRIGGER saved_replies_limit BEFORE INSERT ON saved_replies FOR EACH ROW EXECUTE FUNCTION hagane_saved_replies_limit();

-- A purged principal's saved replies go with it (its row stays as a tombstone).
-- +goose StatementBegin
CREATE FUNCTION hagane_saved_replies_purge() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM saved_replies WHERE principal_id = NEW.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_saved_replies_purge() FROM PUBLIC;
CREATE TRIGGER principals_saved_replies_purge AFTER UPDATE OF purged_at ON principals
  FOR EACH ROW WHEN (NEW.purged_at IS NOT NULL AND OLD.purged_at IS NULL) EXECUTE FUNCTION hagane_saved_replies_purge();

-- Edit history: each version of an issue's (or pull request's) body and of
-- a comment's body, as it was before an edit, with who replaced it. Read
-- by whoever sees the issue and the comment; a version deleted (a leaked
-- secret) keeps its row without its text.
CREATE TABLE issue_edits (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id    uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  issue_id   uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  comment_id uuid REFERENCES issue_comments(id) ON DELETE CASCADE,
  body       text,
  -- Who replaced it, and when. Who wrote it is the edit before's
  -- edited_by, or the first version's author.
  edited_by  uuid REFERENCES principals(id) ON DELETE SET NULL,
  at         timestamptz NOT NULL,
  deleted_at timestamptz,
  deleted_by uuid REFERENCES principals(id) ON DELETE SET NULL,
  CHECK ((deleted_at IS NULL) = (body IS NOT NULL))
);
CREATE INDEX issue_edits_of ON issue_edits (issue_id, comment_id, at DESC);
ALTER TABLE issue_edits ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_edits_read ON issue_edits FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id)
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = comment_id)));
GRANT SELECT ON issue_edits TO hagane_app;

-- +goose StatementBegin
CREATE FUNCTION hagane_issue_body_edited() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.body IS NOT DISTINCT FROM OLD.body THEN
    RETURN NEW;
  END IF;
  IF TG_TABLE_NAME = 'issues' THEN
    INSERT INTO issue_edits (repo_id, issue_id, body, edited_by, at)
    VALUES (OLD.repo_id, OLD.id, OLD.body, hagane_current_principal(), now());
  ELSE
    INSERT INTO issue_edits (repo_id, issue_id, comment_id, body, edited_by, at)
    VALUES (OLD.repo_id, OLD.issue_id, OLD.id, OLD.body, hagane_current_principal(), now());
  END IF;
  RETURN NEW;
END $$;

-- Deletes a version's text, keeping that it was there. The server has
-- checked repo.issues.delete; this checks it again.
CREATE FUNCTION hagane_issue_edit_delete(edit uuid) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  rid uuid;
BEGIN
  SELECT e.repo_id INTO rid FROM issue_edits e WHERE e.id = edit AND e.deleted_at IS NULL;
  IF rid IS NULL OR NOT 'repo.issues.delete' = ANY(hagane_request_repo_perms(rid)) THEN
    RETURN false;
  END IF;
  UPDATE issue_edits SET body = NULL, deleted_at = now(), deleted_by = hagane_current_principal() WHERE id = edit;
  RETURN true;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_issue_body_edited(), hagane_issue_edit_delete(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_issue_edit_delete(uuid) TO hagane_app;
CREATE TRIGGER issues_body_edited BEFORE UPDATE OF body ON issues FOR EACH ROW EXECUTE FUNCTION hagane_issue_body_edited();
CREATE TRIGGER issue_comments_body_edited BEFORE UPDATE OF body ON issue_comments FOR EACH ROW EXECUTE FUNCTION hagane_issue_body_edited();

-- +goose Down
DROP TRIGGER issue_comments_body_edited ON issue_comments;
DROP TRIGGER issues_body_edited ON issues;
DROP FUNCTION hagane_issue_edit_delete(uuid);
DROP FUNCTION hagane_issue_body_edited();
DROP TABLE issue_edits;
DROP TRIGGER principals_saved_replies_purge ON principals;
DROP FUNCTION hagane_saved_replies_purge();
DROP TRIGGER saved_replies_limit ON saved_replies;
DROP FUNCTION hagane_saved_replies_limit();
DROP TABLE saved_replies;
DROP TRIGGER issues_pin_drop ON issues;
DROP FUNCTION hagane_issue_pin_drop();
DROP TABLE issue_pins;
