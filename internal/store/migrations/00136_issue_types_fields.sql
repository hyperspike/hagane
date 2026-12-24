-- +goose Up
-- Issue types and issue fields (docs/design/planning.md §2 and §3, PL2).
--
-- Both belong to an owner: an org, or a user through their personal org
-- (00078). An owner has at most 25 types and 25 fields. A new owner gets
-- the types Bug, Feature and Task, and the fields Priority, Effort, Start
-- date and Target date, as on GitHub, and the owners there now get them here.
--
-- An issue has one type at most (issues.type_id), and a value for each
-- field it has one for (issue_field_values), in the typed column of the
-- field's kind, indexed for filtering and sorting. A pull request has
-- neither. When a repo moves to another owner, its issues keep a type only
-- if the new owner has one of the same name, and a value only if it has a
-- field of the same name and kind (and, for a select, an option of the
-- same name).
--
-- Who may: defining types and fields takes org.issues.types.write and
-- org.issues.fields.write, which an org's owners hold, and a user holds in
-- their personal org. Setting an issue's type or values takes
-- repo.issues.triage, except that whoever opens an issue may give it a
-- type then. The server decides that, as it does for labels.

CREATE TABLE issue_types (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id      uuid NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 50 AND name = btrim(name)),
  description text NOT NULL DEFAULT '' CHECK (length(description) <= 255),
  color       text NOT NULL DEFAULT 'gray' CHECK (color IN ('gray', 'blue', 'green', 'yellow', 'orange', 'red', 'pink', 'purple')),
  position    integer NOT NULL DEFAULT 0,
  archived_at timestamptz,
  created_at  timestamptz NOT NULL,
  updated_at  timestamptz NOT NULL
);
CREATE UNIQUE INDEX issue_types_name ON issue_types (org_id, lower(name));

-- options: [{id, name, color, description}], only a select's, at most 50.
-- type_ids: the types the field is for, and none means every type.
CREATE TABLE issue_fields (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id      uuid NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 50 AND name = btrim(name)),
  description text NOT NULL DEFAULT '' CHECK (length(description) <= 255),
  kind        text NOT NULL CHECK (kind IN ('text', 'number', 'date', 'single_select')),
  options     jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(options) = 'array' AND jsonb_array_length(options) <= 50),
  type_ids    uuid[] NOT NULL DEFAULT '{}' CHECK (cardinality(type_ids) <= 25),
  position    integer NOT NULL DEFAULT 0,
  archived_at timestamptz,
  created_at  timestamptz NOT NULL,
  updated_at  timestamptz NOT NULL,
  CHECK ((kind = 'single_select') = (jsonb_array_length(options) > 0))
);
CREATE UNIQUE INDEX issue_fields_name ON issue_fields (org_id, lower(name));
-- Search looks fields up by name across owners.
CREATE INDEX issue_fields_lname ON issue_fields (lower(name));

ALTER TABLE issues ADD COLUMN type_id uuid REFERENCES issue_types(id) ON DELETE SET NULL;
CREATE INDEX issues_type ON issues (type_id) WHERE type_id IS NOT NULL AND deleted_at IS NULL;

-- repo_id is the issue's, kept here for the policies.
CREATE TABLE issue_field_values (
  issue_id     uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  field_id     uuid NOT NULL REFERENCES issue_fields(id) ON DELETE CASCADE,
  repo_id      uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  text_value   text CHECK (length(text_value) BETWEEN 1 AND 1024),
  number_value double precision CHECK (number_value::text NOT IN ('NaN', 'Infinity', '-Infinity')),
  date_value   date CHECK (isfinite(date_value)),
  option_id    uuid,
  updated_at   timestamptz NOT NULL,
  PRIMARY KEY (issue_id, field_id),
  CHECK (num_nonnulls(text_value, number_value, date_value, option_id) = 1)
);
-- What lists and searches filter and sort on, by the field's kind.
CREATE INDEX issue_field_values_text ON issue_field_values (field_id, lower(text_value)) WHERE text_value IS NOT NULL;
CREATE INDEX issue_field_values_number ON issue_field_values (field_id, number_value) WHERE number_value IS NOT NULL;
CREATE INDEX issue_field_values_date ON issue_field_values (field_id, date_value) WHERE date_value IS NOT NULL;
CREATE INDEX issue_field_values_option ON issue_field_values (field_id, option_id) WHERE option_id IS NOT NULL;

-- At most 25 types and 25 fields an owner. The org's row is locked, so
-- two at once can't both be the 26th.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_planning_limit() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n integer;
BEGIN
  PERFORM 1 FROM orgs WHERE id = NEW.org_id FOR UPDATE;
  IF TG_TABLE_NAME = 'issue_types' THEN
    SELECT count(*) INTO n FROM issue_types WHERE org_id = NEW.org_id;
  ELSE
    SELECT count(*) INTO n FROM issue_fields WHERE org_id = NEW.org_id;
  END IF;
  IF n >= 25 THEN
    RAISE EXCEPTION 'an owner has at most 25 %', replace(TG_TABLE_NAME, '_', ' ') USING ERRCODE = 'check_violation',
      CONSTRAINT = TG_TABLE_NAME || '_limit';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER issue_types_limit BEFORE INSERT ON issue_types FOR EACH ROW EXECUTE FUNCTION hagane_issue_planning_limit();
CREATE TRIGGER issue_fields_limit BEFORE INSERT ON issue_fields FOR EACH ROW EXECUTE FUNCTION hagane_issue_planning_limit();

-- A field's options each have an id and a name, the names differ, and
-- its types are its owner's.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_field_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM jsonb_array_elements(NEW.options) o
             WHERE jsonb_typeof(o) <> 'object' OR (o->>'id') IS NULL OR (o->>'id') !~ '^[0-9a-f-]{36}$'
               OR length(btrim(coalesce(o->>'name', ''))) NOT BETWEEN 1 AND 50
               OR coalesce(o->>'color', 'gray') NOT IN ('gray', 'blue', 'green', 'yellow', 'orange', 'red', 'pink', 'purple')
               OR length(coalesce(o->>'description', '')) > 255) THEN
    RAISE EXCEPTION 'an option needs an id and a name of 1 to 50 characters' USING ERRCODE = 'check_violation';
  END IF;
  IF (SELECT count(DISTINCT lower(o->>'name')) <> count(*) OR count(DISTINCT o->>'id') <> count(*)
      FROM jsonb_array_elements(NEW.options) o) THEN
    RAISE EXCEPTION 'a field''s options have different names' USING ERRCODE = 'unique_violation';
  END IF;
  -- FOR SHARE holds the types until this commits: a type deleted at the
  -- same moment waits, then takes itself off the field (issue_types_gone).
  -- One deleted first isn't found.
  IF (SELECT count(*) FROM (SELECT 1 FROM issue_types x WHERE x.id = ANY(NEW.type_ids) AND x.org_id = NEW.org_id FOR SHARE) l)
     <> (SELECT count(DISTINCT u) FROM unnest(NEW.type_ids) u) THEN
    RAISE EXCEPTION 'a field is only for its owner''s types' USING ERRCODE = 'foreign_key_violation';
  END IF;
  IF TG_OP = 'UPDATE' AND NEW.kind <> OLD.kind THEN
    RAISE EXCEPTION 'a field''s kind doesn''t change' USING ERRCODE = 'check_violation';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER issue_fields_check BEFORE INSERT OR UPDATE ON issue_fields FOR EACH ROW EXECUTE FUNCTION hagane_issue_field_check();

-- A type gone from the owner comes off the fields that named it.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_type_gone() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  UPDATE issue_fields SET type_ids = array_remove(type_ids, OLD.id) WHERE org_id = OLD.org_id AND OLD.id = ANY(type_ids);
  RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER issue_types_gone BEFORE DELETE ON issue_types FOR EACH ROW EXECUTE FUNCTION hagane_issue_type_gone();

-- An option taken off a field takes its values with it.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_field_options_gone() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM issue_field_values v WHERE v.field_id = NEW.id AND v.option_id IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(NEW.options) o WHERE o->>'id' = v.option_id::text);
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER issue_fields_options_gone AFTER UPDATE OF options ON issue_fields FOR EACH ROW
  WHEN (OLD.options IS DISTINCT FROM NEW.options) EXECUTE FUNCTION hagane_issue_field_options_gone();

-- An issue's type is its repo owner's, and a pull request has none.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_type_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE owner_ uuid;
BEGIN
  IF NEW.type_id IS NULL THEN
    RETURN NEW;
  END IF;
  IF NEW.kind <> 'issue' THEN
    RAISE EXCEPTION 'a pull request has no type' USING ERRCODE = 'check_violation';
  END IF;
  -- FOR SHARE: a transfer, which remaps types, waits for this, or this for it.
  SELECT r.org_id INTO owner_ FROM repos r WHERE r.id = NEW.repo_id FOR SHARE;
  IF NOT EXISTS (SELECT 1 FROM issue_types t WHERE t.id = NEW.type_id AND t.org_id = owner_) THEN
    RAISE EXCEPTION 'an issue''s type is its owner''s' USING ERRCODE = 'foreign_key_violation';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER issues_type_check BEFORE INSERT OR UPDATE OF type_id ON issues FOR EACH ROW
  WHEN (NEW.type_id IS NOT NULL) EXECUTE FUNCTION hagane_issue_type_check();

-- A value is of a field of the issue's owner, in the column of its kind,
-- and a select's is one of its options. repo_id is set from the issue.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_field_value_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE f issue_fields; i issues; owner_ uuid;
BEGIN
  SELECT * INTO i FROM issues WHERE id = NEW.issue_id;
  SELECT * INTO f FROM issue_fields WHERE id = NEW.field_id;
  IF i.kind <> 'issue' THEN
    RAISE EXCEPTION 'a pull request has no issue fields' USING ERRCODE = 'check_violation';
  END IF;
  -- FOR SHARE: a transfer, which remaps values, waits for this, or this for it.
  SELECT r.org_id INTO owner_ FROM repos r WHERE r.id = i.repo_id FOR SHARE;
  IF owner_ IS DISTINCT FROM f.org_id THEN
    RAISE EXCEPTION 'an issue''s fields are its owner''s' USING ERRCODE = 'foreign_key_violation';
  END IF;
  NEW.repo_id := i.repo_id;
  IF NOT (CASE f.kind
      WHEN 'text' THEN NEW.text_value IS NOT NULL
      WHEN 'number' THEN NEW.number_value IS NOT NULL
      WHEN 'date' THEN NEW.date_value IS NOT NULL
      ELSE NEW.option_id IS NOT NULL
        AND EXISTS (SELECT 1 FROM jsonb_array_elements(f.options) o WHERE o->>'id' = NEW.option_id::text) END) THEN
    RAISE EXCEPTION 'the value isn''t one a % field takes', f.kind USING ERRCODE = 'check_violation';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER issue_field_values_check BEFORE INSERT OR UPDATE ON issue_field_values FOR EACH ROW
  EXECUTE FUNCTION hagane_issue_field_value_check();

-- A value outlives no fit: when an issue's type changes, a field's types
-- change, or a repo moves, the values of fields for other types go, each
-- with a field_changed entry on the issue's timeline (reason says why).
-- iid, fid and rid narrow it to an issue, a field or a repo.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_values_prune(iid uuid, fid uuid, rid uuid, why text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  actor  uuid := hagane_current_principal();
  behalf uuid := (SELECT p.on_behalf_of FROM principals p WHERE p.id = hagane_current_principal());
  r      record;
BEGIN
  FOR r IN
    DELETE FROM issue_field_values v USING issue_fields f, issues i
    WHERE f.id = v.field_id AND i.id = v.issue_id AND cardinality(f.type_ids) > 0
      AND (i.type_id IS NULL OR NOT i.type_id = ANY(f.type_ids))
      AND (iid IS NULL OR v.issue_id = iid) AND (fid IS NULL OR v.field_id = fid) AND (rid IS NULL OR v.repo_id = rid)
    RETURNING v.issue_id, v.repo_id, f.name, f.kind,
      coalesce(to_jsonb(v.text_value), to_jsonb(v.number_value), to_jsonb(v.date_value::text),
        (SELECT to_jsonb(o->>'name') FROM jsonb_array_elements(f.options) o WHERE o->>'id' = v.option_id::text)) AS was
  LOOP
    INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at) VALUES
      (r.issue_id, r.repo_id, 'field_changed', actor, behalf,
       jsonb_build_object('field', r.name, 'data_type', r.kind, 'from', r.was, 'reason', why), now());
  END LOOP;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_issue_values_prune(uuid, uuid, uuid, text) FROM PUBLIC;

-- +goose StatementBegin
CREATE FUNCTION hagane_issue_retyped() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_issue_values_prune(NEW.id, NULL, NULL, 'retyped');
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER issues_retyped AFTER UPDATE OF type_id ON issues FOR EACH ROW
  WHEN (OLD.type_id IS DISTINCT FROM NEW.type_id) EXECUTE FUNCTION hagane_issue_retyped();

-- +goose StatementBegin
CREATE FUNCTION hagane_issue_field_retyped() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_issue_values_prune(NULL, NEW.id, NULL, 'field_types_changed');
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER issue_fields_retyped AFTER UPDATE OF type_ids ON issue_fields FOR EACH ROW
  WHEN (OLD.type_ids IS DISTINCT FROM NEW.type_ids) EXECUTE FUNCTION hagane_issue_field_retyped();

-- A repo moved to another owner (a transfer, or a personal repo given to
-- an org): its issues' types and values follow by name, or are dropped.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_planning_moved() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  -- Each old field matches one new one at most: names are unique.
  DELETE FROM issue_field_values v USING issue_fields f1
  WHERE v.repo_id = NEW.id AND f1.id = v.field_id AND NOT EXISTS (
    SELECT 1 FROM issue_fields f2 WHERE f2.org_id = NEW.org_id AND lower(f2.name) = lower(f1.name) AND f2.kind = f1.kind
      AND (v.option_id IS NULL OR EXISTS (
        SELECT 1 FROM jsonb_array_elements(f1.options) o1, jsonb_array_elements(f2.options) o2
        WHERE o1->>'id' = v.option_id::text AND lower(o2->>'name') = lower(o1->>'name'))));
  UPDATE issue_field_values v SET field_id = f2.id,
    option_id = CASE WHEN v.option_id IS NULL THEN NULL ELSE (
      SELECT (o2->>'id')::uuid FROM jsonb_array_elements(f1.options) o1, jsonb_array_elements(f2.options) o2
      WHERE o1->>'id' = v.option_id::text AND lower(o2->>'name') = lower(o1->>'name') LIMIT 1) END
  FROM issue_fields f1, issue_fields f2
  WHERE v.repo_id = NEW.id AND f1.id = v.field_id
    AND f2.org_id = NEW.org_id AND lower(f2.name) = lower(f1.name) AND f2.kind = f1.kind;
  -- Types after values, so that a retype prunes against the new owner's
  -- fields; then what no longer fits an untyped issue goes too.
  UPDATE issues i SET type_id = (SELECT t2.id FROM issue_types t1
      JOIN issue_types t2 ON t2.org_id = NEW.org_id AND lower(t2.name) = lower(t1.name) WHERE t1.id = i.type_id)
  WHERE i.repo_id = NEW.id AND i.type_id IS NOT NULL;
  PERFORM hagane_issue_values_prune(NULL, NULL, NEW.id, 'transferred');
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER repos_issue_planning_moved AFTER UPDATE OF org_id ON repos FOR EACH ROW
  WHEN (OLD.org_id IS DISTINCT FROM NEW.org_id) EXECUTE FUNCTION hagane_issue_planning_moved();

-- An owner's defaults, as GitHub's.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_planning_defaults(oid uuid, at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  INSERT INTO issue_types (org_id, name, description, color, position, created_at, updated_at) VALUES
    (oid, 'Task', 'A specific piece of work', 'yellow', 0, at, at),
    (oid, 'Bug', 'An unexpected problem or behavior', 'red', 1, at, at),
    (oid, 'Feature', 'A request, idea, or new functionality', 'blue', 2, at, at)
  ON CONFLICT DO NOTHING;
  INSERT INTO issue_fields (org_id, name, description, kind, options, position, created_at, updated_at) VALUES
    (oid, 'Priority', 'How soon it matters', 'single_select', jsonb_build_array(
      jsonb_build_object('id', gen_random_uuid(), 'name', 'Urgent', 'color', 'red', 'description', ''),
      jsonb_build_object('id', gen_random_uuid(), 'name', 'High', 'color', 'orange', 'description', ''),
      jsonb_build_object('id', gen_random_uuid(), 'name', 'Medium', 'color', 'yellow', 'description', ''),
      jsonb_build_object('id', gen_random_uuid(), 'name', 'Low', 'color', 'gray', 'description', '')), 0, at, at),
    (oid, 'Effort', 'How much work it is', 'number', '[]', 1, at, at),
    (oid, 'Start date', 'When work starts', 'date', '[]', 2, at, at),
    (oid, 'Target date', 'When it should be done', 'date', '[]', 3, at, at)
  ON CONFLICT DO NOTHING;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_issue_planning_defaults(uuid, timestamptz) FROM PUBLIC;

-- +goose StatementBegin
CREATE FUNCTION hagane_org_planning_defaults() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_issue_planning_defaults(NEW.id, NEW.created_at);
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER orgs_planning_defaults AFTER INSERT ON orgs FOR EACH ROW EXECUTE FUNCTION hagane_org_planning_defaults();

SELECT hagane_issue_planning_defaults(o.id, now()) FROM orgs o WHERE o.deleted_at IS NULL;

-- What the request holds on an owner's planning: an org's as
-- hagane_request_org_perms says, and a user's own personal org's when
-- their credential allows user.profile.write, which the /user/ paths
-- take. Nothing on anyone else's personal org.
-- +goose StatementBegin
CREATE FUNCTION hagane_request_planning_perms(oid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce((
    SELECT CASE
      WHEN o.personal_principal_id IS NULL THEN hagane_request_org_perms(o.id)
      WHEN o.personal_principal_id = hagane_current_principal() AND o.deleted_at IS NULL
        AND coalesce((SELECT 'user.profile.write' = ANY(c.permissions) FROM credentials c WHERE c.id = hagane_current_credential()), true)
        THEN hagane_principal_org_perms(o.personal_principal_id, o.id)
      END
    FROM orgs o WHERE o.id = oid), '{}')
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_request_planning_perms(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_request_planning_perms(uuid) TO hagane_app;

-- Who reads an owner's types and fields: anyone of its enterprise (an
-- org's profile is anyone's there), and anyone at all once it has a
-- public repo, whose issues show them.
-- +goose StatementBegin
CREATE FUNCTION hagane_reads_org_planning(oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM orgs o WHERE o.id = oid AND o.enterprise_id = hagane_current_enterprise())
    OR EXISTS (SELECT 1 FROM repos r WHERE r.org_id = oid AND r.visibility = 'public' AND r.deleted_at IS NULL)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_reads_org_planning(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_reads_org_planning(uuid) TO hagane_app;

ALTER TABLE issue_types ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_types_read ON issue_types FOR SELECT TO hagane_app USING (hagane_reads_org_planning(org_id));
CREATE POLICY issue_types_insert ON issue_types FOR INSERT TO hagane_app
  WITH CHECK ('org.issues.types.write' = ANY(hagane_request_planning_perms(org_id)));
CREATE POLICY issue_types_update ON issue_types FOR UPDATE TO hagane_app
  USING ('org.issues.types.write' = ANY(hagane_request_planning_perms(org_id)))
  WITH CHECK ('org.issues.types.write' = ANY(hagane_request_planning_perms(org_id)));
CREATE POLICY issue_types_delete ON issue_types FOR DELETE TO hagane_app
  USING ('org.issues.types.write' = ANY(hagane_request_planning_perms(org_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON issue_types TO hagane_app;

ALTER TABLE issue_fields ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_fields_read ON issue_fields FOR SELECT TO hagane_app USING (hagane_reads_org_planning(org_id));
CREATE POLICY issue_fields_insert ON issue_fields FOR INSERT TO hagane_app
  WITH CHECK ('org.issues.fields.write' = ANY(hagane_request_planning_perms(org_id)));
CREATE POLICY issue_fields_update ON issue_fields FOR UPDATE TO hagane_app
  USING ('org.issues.fields.write' = ANY(hagane_request_planning_perms(org_id)))
  WITH CHECK ('org.issues.fields.write' = ANY(hagane_request_planning_perms(org_id)));
CREATE POLICY issue_fields_delete ON issue_fields FOR DELETE TO hagane_app
  USING ('org.issues.fields.write' = ANY(hagane_request_planning_perms(org_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON issue_fields TO hagane_app;

-- Values are read as the issue is, and written by its triagers.
ALTER TABLE issue_field_values ENABLE ROW LEVEL SECURITY;
CREATE POLICY issue_field_values_read ON issue_field_values FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id));
CREATE POLICY issue_field_values_write ON issue_field_values FOR ALL TO hagane_app
  USING ('repo.issues.triage' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id))
  WITH CHECK ('repo.issues.triage' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id));
GRANT SELECT, INSERT, UPDATE, DELETE ON issue_field_values TO hagane_app;

-- Sort keys for lists sorted by a field: a number, a date as days, or a
-- select's option by its place. Text sorts by hagane_issue_field_text.
-- Under the caller's policies, like the rest of the list.
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_field_key(iid uuid, fid uuid) RETURNS double precision
LANGUAGE sql STABLE AS $$
  SELECT coalesce(v.number_value, (v.date_value - DATE '2000-01-01')::double precision,
    (SELECT o.n::double precision FROM issue_fields f, jsonb_array_elements(f.options) WITH ORDINALITY o(x, n)
     WHERE f.id = v.field_id AND o.x->>'id' = v.option_id::text))
  FROM issue_field_values v WHERE v.issue_id = iid AND v.field_id = fid
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_field_text(iid uuid, fid uuid) RETURNS text
LANGUAGE sql STABLE AS $$
  SELECT lower(v.text_value) FROM issue_field_values v WHERE v.issue_id = iid AND v.field_id = fid
$$;
-- +goose StatementEnd

-- As in 00110, and GitHub's issues typed and untyped.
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
      'issue.typed', 'issue.untyped')
$$;
-- +goose StatementEnd

-- Whether an issue's values hold every term of a field filter. A term is
-- {name, field_id?, text?, opts?, nlo?, nhi?, dlo?, dhi?}: a field of that
-- name (and id, when given) whose value is the text (ignoring case), one
-- of the options, or in the number or date range. The server builds the
-- terms; each kind reads its value by the issue and field (the key).
-- +goose StatementBegin
CREATE FUNCTION hagane_issue_fields_match(iid uuid, terms jsonb) RETURNS boolean
LANGUAGE sql STABLE SET search_path = public, pg_temp AS $$
  SELECT NOT EXISTS (
    SELECT 1 FROM jsonb_array_elements(terms) t
    WHERE NOT EXISTS (
      SELECT 1 FROM issue_field_values v JOIN issue_fields f ON f.id = v.field_id
      WHERE v.issue_id = iid AND lower(f.name) = t->>'name'
        AND (t->>'field_id' IS NULL OR f.id = (t->>'field_id')::uuid)
        AND CASE f.kind
          WHEN 'text' THEN t ? 'text' AND lower(v.text_value) = t->>'text'
          WHEN 'number' THEN t ? 'nlo' AND v.number_value BETWEEN (t->>'nlo')::float8 AND (t->>'nhi')::float8
          WHEN 'date' THEN t ? 'dlo' AND v.date_value BETWEEN (t->>'dlo')::date AND (t->>'dhi')::date
          ELSE t ? 'opts' AND EXISTS (SELECT 1 FROM jsonb_array_elements(f.options) o
            WHERE o->>'id' = v.option_id::text AND lower(o->>'name') IN (SELECT jsonb_array_elements_text(t->'opts')))
          END))
$$;
-- +goose StatementEnd
GRANT EXECUTE ON FUNCTION hagane_issue_fields_match(uuid, jsonb) TO hagane_app;

-- Search gains type: (any of the names) and field.<name>: (each term), in
-- the query, scoped and paged with the rest. 00135's, with types_ and fields_.
DROP FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean);
-- +goose StatementBegin
CREATE FUNCTION hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean,
  repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean,
  off_ integer, lim_ integer, only_ uuid[], confidential_ boolean, parent_ uuid, has_sub_ boolean, blocked_ boolean,
  blocking_ boolean, types_ text[], fields_ jsonb)
RETURNS TABLE (id uuid, score float8, total integer)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ids uuid[];
  pull_ids uuid[];
BEGIN
  SELECT coalesce(array_agg(r.id), '{}'), coalesce(array_agg(r.id) FILTER (WHERE 'repo.pulls.read' = ANY(rp.perms)), '{}')
  INTO ids, pull_ids
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_));
  IF cardinality(ids) = 0 THEN
    RETURN;
  END IF;
  RETURN QUERY EXECUTE $q$
  WITH q AS MATERIALIZED (SELECT websearch_to_tsquery('simple', $1) AS tsq),
  matched AS (
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NULL AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NOT NULL AND i.id = ANY($15) AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 <> '' AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
      AND hagane_issue_search(i.title, i.body) @@ websearch_to_tsquery('simple', $1)
    UNION
    SELECT c.issue_id FROM issue_comments c
    WHERE $1 <> '' AND c.deleted_at IS NULL AND c.repo_id = ANY($13)
      AND hagane_comment_search(c.body) @@ websearch_to_tsquery('simple', $1)
  ),
  hits AS (
    SELECT i.id, i.number, i.created_at, i.updated_at, i.comments, lower(o.login) AS owner, lower(r.name) AS name,
           CASE WHEN $1 = '' THEN 0 ELSE ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q)) END::float8 AS score
    FROM matched m
    JOIN issues i ON i.id = m.id AND i.deleted_at IS NULL AND i.repo_id = ANY($13) AND ($15 IS NULL OR i.id = ANY($15))
    JOIN repos r ON r.id = i.repo_id
    JOIN orgs o ON o.id = r.org_id
    LEFT JOIN pulls p ON p.issue_id = i.id
    WHERE (i.kind = 'issue' OR (i.repo_id = ANY($14) AND p.issue_id IS NOT NULL))
      AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of))
      AND ($16 IS NULL OR i.confidential = $16)
      AND ($2 = '' OR i.kind = $2)
      AND ($3 = '' OR i.state = $3)
      AND ($4 IS NULL OR (p.merged_at IS NOT NULL) = $4)
      AND ($5 IS NULL OR p.draft = $5)
      AND ($6 IS NULL OR i.author_id = $6)
      AND ($7 IS NULL OR EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = $7))
      AND (cardinality($8) = 0 OR (
        SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
        WHERE il.issue_id = i.id AND lower(l.name) = ANY($8)) = cardinality($8))
      AND ($17 IS NULL OR i.parent_id = $17)
      AND (NOT $18 OR EXISTS (SELECT 1 FROM issues c WHERE c.parent_id = i.id AND c.deleted_at IS NULL AND hagane_reads_issue(c.id)))
      AND (NOT $19 OR EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.source_id
        WHERE l.target_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id)))
      AND (NOT $20 OR (i.state = 'open' AND EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.target_id
        WHERE l.source_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id))))
      AND (cardinality($21) = 0 OR EXISTS (SELECT 1 FROM issue_types t WHERE t.id = i.type_id AND lower(t.name) = ANY($21)))
      AND ($22 IS NULL OR hagane_issue_fields_match(i.id, $22))
  )
  SELECT h.id, h.score, (count(*) OVER ())::integer
  FROM hits h
  ORDER BY
    CASE WHEN $9 = 'best-match' THEN h.score END DESC,
    CASE WHEN $9 = 'created' AND $10 THEN h.created_at END DESC,
    CASE WHEN $9 = 'created' AND NOT $10 THEN h.created_at END ASC,
    CASE WHEN $9 = 'updated' AND $10 THEN h.updated_at END DESC,
    CASE WHEN $9 = 'updated' AND NOT $10 THEN h.updated_at END ASC,
    CASE WHEN $9 = 'comments' AND $10 THEN h.comments END DESC,
    CASE WHEN $9 = 'comments' AND NOT $10 THEN h.comments END ASC,
    h.created_at DESC, h.number DESC, h.owner, h.name
  LIMIT $12 OFFSET $11
  $q$ USING text_, kind_, state_, merged_, draft_, author_, assignee_, labels_, sort_, descending_, off_, lim_, ids, pull_ids, only_,
    confidential_, parent_, coalesce(has_sub_, false), coalesce(blocked_, false), coalesce(blocking_, false),
    coalesce(types_, '{}'), fields_;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean, text[], jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean, text[], jsonb) TO hagane_app;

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
      'pull_review_comment.deleted', 'issue.parent_changed', 'issue.sub_issues_changed', 'issue.links_changed')
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean, text[], jsonb);
-- +goose StatementBegin
CREATE FUNCTION hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean,
  repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean,
  off_ integer, lim_ integer, only_ uuid[], confidential_ boolean, parent_ uuid, has_sub_ boolean, blocked_ boolean,
  blocking_ boolean)
RETURNS TABLE (id uuid, score float8, total integer)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ids uuid[];
  pull_ids uuid[];
BEGIN
  SELECT coalesce(array_agg(r.id), '{}'), coalesce(array_agg(r.id) FILTER (WHERE 'repo.pulls.read' = ANY(rp.perms)), '{}')
  INTO ids, pull_ids
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_));
  IF cardinality(ids) = 0 THEN
    RETURN;
  END IF;
  RETURN QUERY EXECUTE $q$
  WITH q AS MATERIALIZED (SELECT websearch_to_tsquery('simple', $1) AS tsq),
  matched AS (
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NULL AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NOT NULL AND i.id = ANY($15) AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 <> '' AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
      AND hagane_issue_search(i.title, i.body) @@ websearch_to_tsquery('simple', $1)
    UNION
    SELECT c.issue_id FROM issue_comments c
    WHERE $1 <> '' AND c.deleted_at IS NULL AND c.repo_id = ANY($13)
      AND hagane_comment_search(c.body) @@ websearch_to_tsquery('simple', $1)
  ),
  hits AS (
    SELECT i.id, i.number, i.created_at, i.updated_at, i.comments, lower(o.login) AS owner, lower(r.name) AS name,
           CASE WHEN $1 = '' THEN 0 ELSE ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q)) END::float8 AS score
    FROM matched m
    JOIN issues i ON i.id = m.id AND i.deleted_at IS NULL AND i.repo_id = ANY($13) AND ($15 IS NULL OR i.id = ANY($15))
    JOIN repos r ON r.id = i.repo_id
    JOIN orgs o ON o.id = r.org_id
    LEFT JOIN pulls p ON p.issue_id = i.id
    WHERE (i.kind = 'issue' OR (i.repo_id = ANY($14) AND p.issue_id IS NOT NULL))
      AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of))
      AND ($16 IS NULL OR i.confidential = $16)
      AND ($2 = '' OR i.kind = $2)
      AND ($3 = '' OR i.state = $3)
      AND ($4 IS NULL OR (p.merged_at IS NOT NULL) = $4)
      AND ($5 IS NULL OR p.draft = $5)
      AND ($6 IS NULL OR i.author_id = $6)
      AND ($7 IS NULL OR EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = $7))
      AND (cardinality($8) = 0 OR (
        SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
        WHERE il.issue_id = i.id AND lower(l.name) = ANY($8)) = cardinality($8))
      AND ($17 IS NULL OR i.parent_id = $17)
      AND (NOT $18 OR EXISTS (SELECT 1 FROM issues c WHERE c.parent_id = i.id AND c.deleted_at IS NULL AND hagane_reads_issue(c.id)))
      AND (NOT $19 OR EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.source_id
        WHERE l.target_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id)))
      AND (NOT $20 OR (i.state = 'open' AND EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.target_id
        WHERE l.source_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id))))
  )
  SELECT h.id, h.score, (count(*) OVER ())::integer
  FROM hits h
  ORDER BY
    CASE WHEN $9 = 'best-match' THEN h.score END DESC,
    CASE WHEN $9 = 'created' AND $10 THEN h.created_at END DESC,
    CASE WHEN $9 = 'created' AND NOT $10 THEN h.created_at END ASC,
    CASE WHEN $9 = 'updated' AND $10 THEN h.updated_at END DESC,
    CASE WHEN $9 = 'updated' AND NOT $10 THEN h.updated_at END ASC,
    CASE WHEN $9 = 'comments' AND $10 THEN h.comments END DESC,
    CASE WHEN $9 = 'comments' AND NOT $10 THEN h.comments END ASC,
    h.created_at DESC, h.number DESC, h.owner, h.name
  LIMIT $12 OFFSET $11
  $q$ USING text_, kind_, state_, merged_, draft_, author_, assignee_, labels_, sort_, descending_, off_, lim_, ids, pull_ids, only_,
    confidential_, parent_, coalesce(has_sub_, false), coalesce(blocked_, false), coalesce(blocking_, false);
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_search_issues(text, text, text, boolean, boolean, text[], text[], uuid, uuid, text[], text, boolean, integer, integer, uuid[], boolean, uuid, boolean, boolean, boolean) TO hagane_app;
DROP FUNCTION hagane_issue_fields_match(uuid, jsonb);
DROP FUNCTION hagane_issue_field_text(uuid, uuid);
DROP FUNCTION hagane_issue_field_key(uuid, uuid);
DROP TABLE issue_field_values;
DROP TRIGGER issues_retyped ON issues;
DROP FUNCTION hagane_issue_retyped();
DROP TRIGGER issues_type_check ON issues;
DROP INDEX issues_type;
ALTER TABLE issues DROP COLUMN type_id;
DROP TRIGGER repos_issue_planning_moved ON repos;
DROP TRIGGER orgs_planning_defaults ON orgs;
DROP TABLE issue_fields;
DROP FUNCTION hagane_issue_field_retyped();
DROP TABLE issue_types;
DROP FUNCTION hagane_reads_org_planning(uuid);
DROP FUNCTION hagane_request_planning_perms(uuid);
DROP FUNCTION hagane_org_planning_defaults();
DROP FUNCTION hagane_issue_planning_defaults(uuid, timestamptz);
DROP FUNCTION hagane_issue_planning_moved();
DROP FUNCTION hagane_issue_values_prune(uuid, uuid, uuid, text);
DROP FUNCTION hagane_issue_field_value_check();
DROP FUNCTION hagane_issue_type_check();
DROP FUNCTION hagane_issue_field_options_gone();
DROP FUNCTION hagane_issue_type_gone();
DROP FUNCTION hagane_issue_field_check();
DROP FUNCTION hagane_issue_planning_limit();
