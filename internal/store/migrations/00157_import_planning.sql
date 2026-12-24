-- +goose Up
-- Importing planning (docs/design/planning.md §9, PL7): sub-issues and
-- links, issue types and fields with their values, and projects with
-- their items, fields, views and workflows. It comes in a phase of its
-- own, planning, after refs, when every issue of the repo is here.
--
-- Everything is written by the worker, under its lease, through these
-- functions, as the rest of an import is. Nothing makes an event or a
-- timeline entry: an import is history. The triggers of 00140, 00141 and
-- 00147 hold as they do for anyone: a sub-issue or link stays within one
-- owner, and an issue's type and values are its owner's. What they refuse
-- is counted, never written.
--
-- An issue of another repo is linked only when it is here, and the one
-- who started the import may read it (a confidential one too). One of a
-- repo of the same import that hasn't arrived yet waits for it
-- (import_pending). Of an issue that can't be linked nothing is kept: not
-- its title, and not a draft in its place.

ALTER TABLE import_repos DROP CONSTRAINT import_repos_phase_check, ADD CONSTRAINT import_repos_phase_check
  CHECK (phase IN ('repo', 'git', 'labels', 'issues', 'comments', 'pulls', 'events', 'reactions', 'refs', 'planning', 'lfs', 'scan')),
  -- What the planning phase has counted so far, for the report.
  ADD COLUMN tally jsonb NOT NULL DEFAULT '{}';

-- What an issue's listing said of planning, until the phase writes it: its
-- type, its values, and how many sub-issues and blockers it has there.
CREATE TABLE import_plans (
  import_repo_id uuid NOT NULL REFERENCES import_repos ON DELETE CASCADE,
  number         bigint NOT NULL,
  plan           jsonb NOT NULL CHECK (jsonb_typeof(plan) = 'object'),
  PRIMARY KEY (import_repo_id, number)
);
ALTER TABLE import_plans ENABLE ROW LEVEL SECURITY;

-- A relation to an issue of a repo of the same import that hasn't come
-- yet. issue_id is the side that is here; kind says what the other is to
-- it: its child (parent), its parent (child), what blocks it (blocks),
-- what it blocks (blocking), or one it relates to (relates). from_repo's
-- report counts it as waiting until that repo comes.
CREATE TABLE import_pending (
  import_id  uuid NOT NULL REFERENCES imports ON DELETE CASCADE,
  kind       text NOT NULL CHECK (kind IN ('parent', 'child', 'blocks', 'blocking', 'relates')),
  issue_id   uuid NOT NULL REFERENCES issues ON DELETE CASCADE,
  from_repo  uuid NOT NULL REFERENCES import_repos ON DELETE CASCADE,
  source     text NOT NULL, -- the other's repo there, in lower case
  number     bigint NOT NULL,
  rank       int NOT NULL DEFAULT 0,
  PRIMARY KEY (import_id, kind, issue_id, source, number)
);
CREATE INDEX import_pending_source ON import_pending (import_id, source);
ALTER TABLE import_pending ENABLE ROW LEVEL SECURITY;

-- What each project there became here, and which repo of the import made
-- it: that repo's report counts what is the project's own.
CREATE TABLE import_projects (
  import_id  uuid NOT NULL REFERENCES imports ON DELETE CASCADE,
  source_id  text NOT NULL,
  project_id uuid NOT NULL REFERENCES projects ON DELETE CASCADE,
  made_by    uuid REFERENCES import_repos ON DELETE SET NULL,
  PRIMARY KEY (import_id, source_id)
);
ALTER TABLE import_projects ENABLE ROW LEVEL SECURITY;

-- The items an import wrote, and when a listing last had each: one that
-- no listing has since goes.
CREATE TABLE import_project_items (
  project_id uuid NOT NULL REFERENCES projects ON DELETE CASCADE,
  source_id  text NOT NULL,
  item_id    uuid NOT NULL REFERENCES project_items ON DELETE CASCADE,
  seen_at    timestamptz NOT NULL,
  PRIMARY KEY (project_id, source_id)
);
CREATE INDEX import_project_items_item ON import_project_items (item_id);
ALTER TABLE import_project_items ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- Adds delta's numbers to a tally's. A key not in delta stays as it is.
CREATE FUNCTION hagane_import_add(t jsonb, delta jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
  SELECT t || coalesce((SELECT jsonb_object_agg(d.k, coalesce((t->>d.k)::bigint, 0) + d.v::bigint)
    FROM jsonb_each_text(delta) d(k, v)), '{}')
$$;

-- An id here for a thing there, the same each time: a project's field,
-- option, iteration or item, from the row it belongs to and the source's
-- id.
CREATE FUNCTION hagane_import_uuid(under uuid, what text, source text) RETURNS uuid
LANGUAGE sql IMMUTABLE AS $$
  SELECT md5(under::text || '/' || what || '/' || source)::uuid
$$;

-- s on one line of at most n characters, trimmed, as names are kept.
CREATE FUNCTION hagane_import_line(s text, n int) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
  SELECT btrim(left(btrim(regexp_replace(coalesce(s, ''), '[[:cntrl:]]', ' ', 'g')), n))
$$;

-- What a view names a field by: an own field's id here for "field:" and
-- its id there, else the issue's column as it is; NULL for "".
CREATE FUNCTION hagane_import_field_ref(pid uuid, v text) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN v LIKE 'field:%' THEN hagane_import_uuid(pid, 'field', substr(v, 7))::text ELSE nullif(v, '') END
$$;

-- The issue a reference names, as the import may link it: {repo, number,
-- pull}, the repo "" for r's own. why is '' when it is here and the one
-- who started the import may read it; 'waiting' when its repo is of the
-- same import and hasn't come yet; else not_here, for one that isn't
-- here and for one the starter can't read alike. Nothing of an issue that
-- can't be linked is given.
CREATE FUNCTION hagane_import_find(r import_repos, ref jsonb) RETURNS TABLE (issue_id uuid, why text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  i     imports;
  src   text := lower(coalesce(ref->>'repo', ''));
  num   bigint := (ref->>'number')::bigint;
  rid   uuid;
  x     import_repos;
  hit   issues;
  perms text[];
BEGIN
  SELECT * INTO i FROM imports WHERE id = r.import_id;
  IF src = '' OR src = lower(r.source) THEN
    rid := r.repo_id;
  ELSE
    SELECT * INTO x FROM import_repos y WHERE y.import_id = r.import_id AND lower(y.source) = src AND y.state <> 'cancelled' LIMIT 1;
    IF FOUND THEN
      rid := x.repo_id;
      IF rid IS NULL OR NOT EXISTS (SELECT 1 FROM import_items t WHERE t.import_repo_id = x.id AND t.kind = 'issue' AND t.number = num) THEN
        RETURN QUERY SELECT NULL::uuid, CASE WHEN x.state = 'failed' THEN 'not_here' ELSE 'waiting' END;
        RETURN;
      END IF;
    ELSE
      -- Brought by an earlier import from the same host.
      SELECT y.repo_id INTO rid FROM import_repos y JOIN imports j ON j.id = y.import_id JOIN repos p ON p.id = y.repo_id AND p.deleted_at IS NULL
      WHERE j.enterprise_id = i.enterprise_id AND j.host = i.host AND lower(y.source) = src AND y.state IN ('importing', 'imported', 'finished')
      ORDER BY y.updated_at DESC LIMIT 1;
    END IF;
  END IF;
  SELECT * INTO hit FROM issues s WHERE s.repo_id = rid AND s.number = num AND s.deleted_at IS NULL;
  IF NOT FOUND OR (hit.kind = 'pull') IS DISTINCT FROM coalesce((ref->>'pull')::boolean, false) THEN
    RETURN QUERY SELECT NULL::uuid, 'not_here'::text;
    RETURN;
  END IF;
  perms := CASE WHEN i.created_by IS NULL THEN '{}'::text[] ELSE hagane_effective_repo_perms(i.created_by, NULL, rid) END;
  IF NOT (CASE WHEN hit.kind = 'pull' THEN 'repo.pulls.read' ELSE 'repo.issues.read' END = ANY(perms))
     OR (hit.confidential AND NOT 'repo.issues.confidential.read' = ANY(perms)) THEN
    -- Said as one that isn't here: the report tells nothing of what the
    -- import's starter can't read, not even that it is there.
    RETURN QUERY SELECT NULL::uuid, 'not_here'::text;
    RETURN;
  END IF;
  RETURN QUERY SELECT hit.id, ''::text;
END $$;

-- Writes one relation between two issues that are here: kind as in
-- import_pending, from a's side. rank is a sub-issue's place. '' when it is
-- written, or why not (other_owner, limit).
CREATE FUNCTION hagane_import_relate(kind_ text, a uuid, b uuid, rank_ int, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c text;
BEGIN
  BEGIN
    CASE kind_
    WHEN 'parent' THEN
      UPDATE issues SET parent_id = a WHERE id = b AND parent_id IS DISTINCT FROM a;
      UPDATE issues SET sub_issue_rank = rank_ WHERE id = b AND parent_id = a AND rank_ > 0 AND sub_issue_rank IS DISTINCT FROM rank_::float8;
    WHEN 'child' THEN
      UPDATE issues SET parent_id = b WHERE id = a AND parent_id IS DISTINCT FROM b;
    WHEN 'blocks' THEN
      INSERT INTO issue_links (source_id, target_id, kind, created_at) VALUES (b, a, 'blocks', now_at) ON CONFLICT DO NOTHING;
    WHEN 'blocking' THEN
      INSERT INTO issue_links (source_id, target_id, kind, created_at) VALUES (a, b, 'blocks', now_at) ON CONFLICT DO NOTHING;
    ELSE
      INSERT INTO issue_links (source_id, target_id, kind, created_at) VALUES (least(a, b), greatest(a, b), 'relates_to', now_at) ON CONFLICT DO NOTHING;
    END CASE;
  EXCEPTION WHEN check_violation THEN
    GET STACKED DIAGNOSTICS c = CONSTRAINT_NAME;
    RETURN CASE WHEN c IN ('issues_parent_owner', 'issue_links_owner') THEN 'other_owner' ELSE 'limit' END;
  END;
  RETURN '';
END $$;

-- A tally's key for a relation of kind.
CREATE FUNCTION hagane_import_relation_key(kind_ text) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN kind_ IN ('parent', 'child') THEN 'sub_issues' ELSE 'issue_links' END
$$;

-- Stores the plans of a page of issues: [{number, plan}], plan being
-- {type: {name, color, description}, values: [{field, name, kind, text,
-- number, date, option: {name, color, description}}], sub_issues,
-- blocked_by}.
CREATE FUNCTION hagane_import_stage(irid uuid, held uuid, rows_ jsonb) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  INSERT INTO import_plans (import_repo_id, number, plan)
  SELECT irid, (v->>'number')::bigint, v->'plan' FROM jsonb_array_elements(rows_) v
  ON CONFLICT (import_repo_id, number) DO UPDATE SET plan = excluded.plan WHERE import_plans.plan IS DISTINCT FROM excluded.plan;
  RETURN true;
END $$;

-- The owner's types and fields for what the repo's issues have, matched
-- by name: one the owner hasn't is made, while there is room, and a
-- select gets the options it lacks. fields_ is the source's own list of
-- its fields ([{id, name, kind, description, options}]), for what the
-- values don't say. Starts the phase's tally afresh.
CREATE FUNCTION hagane_import_kinds(irid uuid, held uuid, fields_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r     import_repos := hagane_import_held(irid, held);
  org   uuid;
  x     record;
  f     issue_fields;
  t     jsonb := '{}';
  opts  jsonb;
  more  jsonb;
  c     text;
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  SELECT p.org_id INTO org FROM repos p WHERE p.id = r.repo_id;
  -- One repo of the import at a time makes the owner's.
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_import_kinds:' || org::text, 0));
  FOR x IN SELECT DISTINCT ON (lower(btrim(p.plan#>>'{type,name}'))) hagane_import_line(p.plan#>>'{type,name}', 50) AS name,
      coalesce(p.plan#>>'{type,color}', 'gray') AS color, left(coalesce(p.plan#>>'{type,description}', ''), 255) AS description
    FROM import_plans p WHERE p.import_repo_id = irid AND btrim(coalesce(p.plan#>>'{type,name}', '')) <> ''
    ORDER BY lower(btrim(p.plan#>>'{type,name}')), p.number
  LOOP
    t := hagane_import_add(t, '{"issue_types.source": 1}');
    IF EXISTS (SELECT 1 FROM issue_types y WHERE y.org_id = org AND lower(y.name) = lower(x.name)) THEN
      t := hagane_import_add(t, '{"issue_types.arrived": 1}');
      CONTINUE;
    END IF;
    BEGIN
      INSERT INTO issue_types (org_id, name, description, color, position, created_at, updated_at)
      VALUES (org, x.name, x.description, CASE WHEN x.color IN ('gray', 'blue', 'green', 'yellow', 'orange', 'red', 'pink', 'purple') THEN x.color ELSE 'gray' END,
        coalesce((SELECT max(y.position) + 1 FROM issue_types y WHERE y.org_id = org), 0), now_at, now_at);
      t := hagane_import_add(t, '{"issue_types.arrived": 1}');
    EXCEPTION WHEN check_violation OR unique_violation THEN
      t := hagane_import_add(t, '{"left.issue_type.room": 1}');
    END;
  END LOOP;
  -- Fields, by name and kind, with the options the values name and those
  -- the source lists.
  FOR x IN SELECT lower(btrim(v->>'name')) AS key, min(hagane_import_line(v->>'name', 50)) AS name, min(v->>'kind') AS kind, count(DISTINCT v->>'kind') AS kinds,
      min(v->>'field') AS source,
      coalesce(jsonb_agg(DISTINCT v->'option') FILTER (WHERE v ? 'option' AND v->'option' <> 'null'), '[]') AS options
    FROM import_plans p, jsonb_array_elements(coalesce(p.plan->'values', '[]')) v
    WHERE p.import_repo_id = irid AND btrim(coalesce(v->>'name', '')) <> ''
    GROUP BY lower(btrim(v->>'name'))
  LOOP
    t := hagane_import_add(t, '{"issue_fields.source": 1}');
    IF x.kinds > 1 OR x.kind NOT IN ('text', 'number', 'date', 'single_select') THEN
      t := hagane_import_add(t, '{"left.issue_field.kind": 1}');
      CONTINUE;
    END IF;
    -- What options it should have: the source's list, then the values'.
    SELECT coalesce(jsonb_agg(o ORDER BY n), '[]') INTO opts FROM (
      SELECT DISTINCT ON (lower(btrim(o->>'name'))) o, n FROM (
        SELECT o, n FROM jsonb_array_elements(coalesce((SELECT d->'options' FROM jsonb_array_elements(fields_) d
          WHERE d->>'id' = x.source OR lower(btrim(d->>'name')) = x.key LIMIT 1), '[]')) WITH ORDINALITY AS a(o, n)
        UNION ALL SELECT o, 1000 + n FROM jsonb_array_elements(x.options) WITH ORDINALITY AS b(o, n)) u
      WHERE btrim(coalesce(o->>'name', '')) <> ''
      ORDER BY lower(btrim(o->>'name')), n) w;
    SELECT * INTO f FROM issue_fields y WHERE y.org_id = org AND lower(y.name) = lower(x.name);
    IF FOUND AND f.kind <> x.kind THEN
      t := hagane_import_add(t, '{"left.issue_field.kind": 1}');
      CONTINUE;
    END IF;
    -- Each option it lacks, in the form 00141 keeps them.
    SELECT coalesce(jsonb_agg(jsonb_build_object('id', gen_random_uuid(), 'name', hagane_import_line(o->>'name', 50),
        'color', CASE WHEN o->>'color' IN ('gray', 'blue', 'green', 'yellow', 'orange', 'red', 'pink', 'purple') THEN o->>'color' ELSE 'gray' END,
        'description', left(coalesce(o->>'description', ''), 255))), '[]') INTO more
    FROM jsonb_array_elements(opts) o
    WHERE x.kind = 'single_select' AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements(coalesce(f.options, '[]')) e
      WHERE lower(e->>'name') = lower(btrim(o->>'name')));
    IF f.id IS NULL THEN
      IF x.kind = 'single_select' AND jsonb_array_length(more) = 0 THEN
        t := hagane_import_add(t, '{"left.issue_field.kind": 1}');
        CONTINUE;
      END IF;
      BEGIN
        INSERT INTO issue_fields (org_id, name, description, kind, options, position, created_at, updated_at)
        VALUES (org, x.name, left(coalesce((SELECT d->>'description' FROM jsonb_array_elements(fields_) d WHERE d->>'id' = x.source LIMIT 1), ''), 255),
          x.kind, (SELECT coalesce(jsonb_agg(m) FILTER (WHERE k <= 50), '[]') FROM jsonb_array_elements(more) WITH ORDINALITY AS a(m, k)),
          coalesce((SELECT max(y.position) + 1 FROM issue_fields y WHERE y.org_id = org), 0), now_at, now_at);
        t := hagane_import_add(t, jsonb_build_object('issue_fields.arrived', 1, 'left.issue_field.options', greatest(jsonb_array_length(more) - 50, 0)));
      EXCEPTION WHEN check_violation OR unique_violation THEN
        GET STACKED DIAGNOSTICS c = CONSTRAINT_NAME;
        t := hagane_import_add(t, jsonb_build_object(CASE WHEN c = 'issue_fields_limit' THEN 'left.issue_field.room' ELSE 'left.issue_field.kind' END, 1));
      END;
      CONTINUE;
    END IF;
    t := hagane_import_add(t, '{"issue_fields.arrived": 1}');
    IF jsonb_array_length(more) > 0 THEN
      UPDATE issue_fields SET options = options || (SELECT coalesce(jsonb_agg(m) FILTER (WHERE k <= 50 - jsonb_array_length(f.options)), '[]')
          FROM jsonb_array_elements(more) WITH ORDINALITY AS a(m, k)), updated_at = now_at
      WHERE id = f.id;
      t := hagane_import_add(t, jsonb_build_object('left.issue_field.options', greatest(jsonb_array_length(f.options) + jsonb_array_length(more) - 50, 0)));
    END IF;
  END LOOP;
  UPDATE import_repos SET tally = t, cursor = 'values', updated_at = now_at WHERE id = irid;
  RETURN true;
END $$;

-- Gives the next lim issues after number after_ their type and values, as
-- their plans say, and says the last done: 0 once all are, -1 once the
-- lease is lost. A value whose field the owner hasn't, of another kind, or
-- with an option it hasn't, is counted.
CREATE FUNCTION hagane_import_values(irid uuid, held uuid, after_ bigint, lim int, now_at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r     import_repos := hagane_import_held(irid, held);
  org   uuid;
  x     record;
  v     jsonb;
  f     issue_fields;
  tid   uuid;
  oid_  uuid;
  kept  uuid[];
  t     jsonb := '{}';
  last_ bigint := 0;
  why   text;
BEGIN
  IF r.id IS NULL THEN RETURN -1; END IF;
  SELECT p.org_id INTO org FROM repos p WHERE p.id = r.repo_id;
  FOR x IN SELECT p.number, p.plan, i.id AS issue FROM import_plans p
      JOIN import_items m ON m.import_repo_id = irid AND m.kind = 'issue' AND m.number = p.number
      JOIN issues i ON i.id = m.row_id AND i.kind = 'issue' AND i.deleted_at IS NULL
    WHERE p.import_repo_id = irid AND p.number > after_ ORDER BY p.number LIMIT lim
  LOOP
    last_ := x.number;
    tid := (SELECT y.id FROM issue_types y WHERE y.org_id = org AND lower(y.name) = lower(btrim(x.plan#>>'{type,name}')));
    IF btrim(coalesce(x.plan#>>'{type,name}', '')) <> '' AND tid IS NULL THEN
      t := hagane_import_add(t, '{"left.issue_type.room": 1}');
    END IF;
    UPDATE issues SET type_id = tid WHERE id = x.issue AND type_id IS DISTINCT FROM tid;
    kept := '{}';
    FOR v IN SELECT e FROM jsonb_array_elements(coalesce(x.plan->'values', '[]')) e LOOP
      t := hagane_import_add(t, '{"field_values.source": 1}');
      why := '';
      f := NULL;
      IF btrim(coalesce(v->>'name', '')) = '' THEN
        why := 'unnamed';
      ELSE
        SELECT * INTO f FROM issue_fields y WHERE y.org_id = org AND lower(y.name) = lower(btrim(v->>'name'));
        IF NOT FOUND THEN
          why := 'no_field';
        ELSIF f.kind <> v->>'kind' THEN
          why := 'kind';
        END IF;
      END IF;
      oid_ := NULL;
      IF why = '' AND f.kind = 'single_select' THEN
        oid_ := (SELECT (o->>'id')::uuid FROM jsonb_array_elements(f.options) o WHERE lower(o->>'name') = lower(btrim(v#>>'{option,name}')) LIMIT 1);
        IF oid_ IS NULL THEN why := 'option'; END IF;
      END IF;
      IF why = '' THEN
        BEGIN
          INSERT INTO issue_field_values AS w (issue_id, field_id, repo_id, text_value, number_value, date_value, option_id, updated_at)
          VALUES (x.issue, f.id, r.repo_id, CASE WHEN f.kind = 'text' THEN left(v->>'text', 1024) END,
            CASE WHEN f.kind = 'number' THEN (v->>'number')::float8 END, CASE WHEN f.kind = 'date' THEN (v->>'date')::date END, oid_, now_at)
          ON CONFLICT (issue_id, field_id) DO UPDATE SET text_value = excluded.text_value, number_value = excluded.number_value,
            date_value = excluded.date_value, option_id = excluded.option_id, updated_at = excluded.updated_at
          WHERE (w.text_value, w.number_value, w.date_value, w.option_id) IS DISTINCT FROM
            (excluded.text_value, excluded.number_value, excluded.date_value, excluded.option_id);
          kept := kept || f.id;
          t := hagane_import_add(t, '{"field_values.arrived": 1}');
        EXCEPTION WHEN check_violation OR foreign_key_violation OR invalid_datetime_format OR datetime_field_overflow
            OR invalid_text_representation OR numeric_value_out_of_range THEN
          why := 'kind';
        END;
      END IF;
      IF why <> '' THEN
        t := hagane_import_add(t, jsonb_build_object('left.field_value.' || why, 1));
      END IF;
    END LOOP;
    DELETE FROM issue_field_values WHERE issue_id = x.issue AND NOT field_id = ANY(kept);
  END LOOP;
  UPDATE import_repos SET tally = hagane_import_add(tally, t), cursor = CASE WHEN last_ = 0 THEN 'relations:0' ELSE 'values:' || last_ END,
    attempts = 1, last_error = '', updated_at = now_at
  WHERE id = irid;
  RETURN last_;
END $$;

-- The next issues after number after_ whose relations to read: those the
-- source says have sub-issues or blockers, and those that have some here
-- from an import, which may have gone there.
CREATE FUNCTION hagane_import_related(irid uuid, held uuid, after_ bigint, lim int)
RETURNS TABLE (number bigint, children boolean, blockers boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  IF r.id IS NULL THEN RETURN; END IF;
  RETURN QUERY SELECT s.n, s.c, s.b FROM (
    SELECT p.number AS n,
      coalesce((p.plan->>'sub_issues')::int, 0) > 0 OR EXISTS (SELECT 1 FROM issues y WHERE y.parent_id = m.row_id AND y.imported_at IS NOT NULL) AS c,
      coalesce((p.plan->>'blocked_by')::int, 0) > 0 OR EXISTS (SELECT 1 FROM issue_links l WHERE l.target_id = m.row_id AND l.kind = 'blocks' AND l.created_by IS NULL) AS b
    FROM import_plans p JOIN import_items m ON m.import_repo_id = irid AND m.kind = 'issue' AND m.number = p.number
    WHERE p.import_repo_id = irid AND p.number > after_) s
  WHERE s.c OR s.b
  ORDER BY s.n LIMIT lim;
END $$;

-- Writes a page of relations, and the cursor after it: [{number, children,
-- parent, blocked_by, blocking, related}], each a list of {repo, number}
-- (parent one of them) or null when the source didn't say. What the
-- source said is all: one written by an import before that it no longer
-- has goes. A relation to an issue that can't be linked is counted.
CREATE FUNCTION hagane_import_relations(irid uuid, held uuid, rows_ jsonb, cursor_ text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r      import_repos := hagane_import_held(irid, held);
  x      jsonb;
  ref    jsonb;
  me     uuid;
  other  uuid;
  why    text;
  kind_  text;
  list_  text;
  k      int;
  kept   uuid[];
  t      jsonb := '{}';
  kk     text;
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_import_pending:' || r.import_id::text, 0));
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT s.issue_id INTO me FROM hagane_import_find(r, jsonb_build_object('number', x->'number')) s;
    CONTINUE WHEN me IS NULL;
    FOREACH list_ IN ARRAY ARRAY['children', 'parent', 'blocked_by', 'blocking', 'related'] LOOP
      CONTINUE WHEN NOT x ? list_ OR x->list_ = 'null';
      kind_ := CASE list_ WHEN 'children' THEN 'parent' WHEN 'parent' THEN 'child' WHEN 'blocked_by' THEN 'blocks' WHEN 'blocking' THEN 'blocking' ELSE 'relates' END;
      kk := hagane_import_relation_key(kind_);
      DELETE FROM import_pending WHERE import_id = r.import_id AND kind = kind_ AND issue_id = me;
      kept := '{}';
      k := 0;
      FOR ref IN SELECT e FROM jsonb_array_elements(CASE WHEN jsonb_typeof(x->list_) = 'array' THEN x->list_ ELSE jsonb_build_array(x->list_) END) e LOOP
        k := k + 1;
        t := hagane_import_add(t, jsonb_build_object(kk || '.source', 1));
        SELECT s.issue_id, s.why INTO other, why FROM hagane_import_find(r, ref) s;
        IF why = 'waiting' THEN
          INSERT INTO import_pending (import_id, kind, issue_id, from_repo, source, number, rank)
          VALUES (r.import_id, kind_, me, irid, lower(ref->>'repo'), (ref->>'number')::bigint, k) ON CONFLICT DO NOTHING;
          t := hagane_import_add(t, jsonb_build_object(kk || '.waiting', 1));
          CONTINUE;
        END IF;
        IF why = '' THEN
          why := hagane_import_relate(kind_, me, other, k, now_at);
        END IF;
        IF why = '' THEN
          kept := kept || other;
          t := hagane_import_add(t, jsonb_build_object(kk || '.arrived', 1));
        ELSE
          t := hagane_import_add(t, jsonb_build_object('left.' || CASE WHEN kk = 'sub_issues' THEN 'sub_issue' ELSE 'issue_link' END || '.' || why, 1));
        END IF;
      END LOOP;
      -- What an import made before and the source has no more.
      CASE kind_
      WHEN 'parent' THEN
        UPDATE issues SET parent_id = NULL WHERE parent_id = me AND imported_at IS NOT NULL AND NOT id = ANY(kept);
      WHEN 'child' THEN
        UPDATE issues SET parent_id = NULL WHERE id = me AND parent_id IS NOT NULL AND NOT parent_id = ANY(kept)
          AND EXISTS (SELECT 1 FROM issues p WHERE p.id = issues.parent_id AND p.imported_at IS NOT NULL);
      WHEN 'blocks' THEN
        DELETE FROM issue_links l USING issues s WHERE l.target_id = me AND l.kind = 'blocks' AND l.created_by IS NULL
          AND s.id = l.source_id AND s.imported_at IS NOT NULL AND NOT l.source_id = ANY(kept);
      WHEN 'blocking' THEN
        DELETE FROM issue_links l USING issues s WHERE l.source_id = me AND l.kind = 'blocks' AND l.created_by IS NULL
          AND s.id = l.target_id AND s.imported_at IS NOT NULL AND NOT l.target_id = ANY(kept);
      ELSE
        DELETE FROM issue_links l USING issues s WHERE me IN (l.source_id, l.target_id) AND l.kind = 'relates_to' AND l.created_by IS NULL
          AND s.id = CASE WHEN l.source_id = me THEN l.target_id ELSE l.source_id END AND s.imported_at IS NOT NULL
          AND NOT s.id = ANY(kept);
      END CASE;
    END LOOP;
  END LOOP;
  UPDATE import_repos SET tally = hagane_import_add(tally, t), cursor = cursor_, attempts = 1, last_error = '', updated_at = now_at WHERE id = irid;
  RETURN true;
END $$;

-- Writes the relations that waited for this repo, and counts each in the
-- report of the repo it came from. How many.
CREATE FUNCTION hagane_import_resolve(irid uuid, held uuid, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r     import_repos := hagane_import_held(irid, held);
  p     import_pending;
  other uuid;
  why   text;
  kk    text;
  n     int := 0;
  d     jsonb;
BEGIN
  IF r.id IS NULL THEN RETURN -1; END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_import_pending:' || r.import_id::text, 0));
  FOR p IN SELECT * FROM import_pending x WHERE x.import_id = r.import_id AND x.source = lower(r.source) ORDER BY x.issue_id, x.kind, x.rank LOOP
    SELECT s.issue_id, s.why INTO other, why FROM hagane_import_find(r, jsonb_build_object('number', p.number)) s;
    IF why = '' THEN
      why := hagane_import_relate(p.kind, p.issue_id, other, p.rank, now_at);
    END IF;
    kk := hagane_import_relation_key(p.kind);
    d := CASE WHEN why = '' THEN jsonb_build_object(kk || '.arrived', 1, kk || '.waiting', -1)
      ELSE jsonb_build_object(kk || '.waiting', -1, 'left.' || CASE WHEN kk = 'sub_issues' THEN 'sub_issue' ELSE 'issue_link' END || '.' || why, 1) END;
    UPDATE import_repos SET tally = hagane_import_add(tally, d),
      report = CASE WHEN report ? kk THEN jsonb_set(report, ARRAY[kk], (report->kk) || jsonb_build_object(
        'arrived', coalesce((report#>>ARRAY[kk, 'arrived'])::int, 0) + CASE WHEN why = '' THEN 1 ELSE 0 END,
        'waiting', greatest(coalesce((report#>>ARRAY[kk, 'waiting'])::int, 0) - 1, 0))) ELSE report END
    WHERE id = p.from_repo;
    DELETE FROM import_pending x WHERE x.import_id = p.import_id AND x.kind = p.kind AND x.issue_id = p.issue_id AND x.source = p.source AND x.number = p.number;
    n := n + 1;
  END LOOP;
  UPDATE import_repos SET cursor = 'projects', attempts = 1, last_error = '', updated_at = now_at WHERE id = irid;
  RETURN n;
END $$;

-- A project there, as it is here: made the first time, in the import's
-- org, private and with no base role, its admins the org's owners and
-- whoever started the import; then its fields, views and workflows as the
-- source has them. p is {id, title, description, closed, created_at,
-- updated_at, fields: [{id, name, kind, options: [{id, name, color,
-- description}], iteration: {duration, start, spans: [{id, title, start,
-- duration}]}}], views: [{number, name, layout, filter, group_by, column,
-- sort_by, sort_desc, fields}], workflows: [{kind, enabled, field, option,
-- options}]}. Gives {id, made, left_out: {what: n}}; NULL once the lease
-- is lost.
CREATE FUNCTION hagane_import_project(irid uuid, held uuid, p jsonb, now_at timestamptz) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r     import_repos := hagane_import_held(irid, held);
  i     imports;
  m     import_projects;
  pid   uuid;
  fid   uuid;
  x     jsonb;
  k     int := 0;
  left_ jsonb := '{}';
  c     text;
  name_ text;
BEGIN
  IF r.id IS NULL THEN RETURN NULL; END IF;
  SELECT * INTO i FROM imports WHERE id = r.import_id;
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_import_project:' || i.id::text || '/' || (p->>'id'), 0));
  SELECT * INTO m FROM import_projects y WHERE y.import_id = i.id AND y.source_id = p->>'id';
  pid := m.project_id;
  name_ := coalesce(nullif(hagane_import_line(p->>'title', 256), ''), 'Imported project');
  IF pid IS NULL THEN
    INSERT INTO projects (org_id, title, short_description, public, base_role, closed_at, creator_id, created_at, updated_at)
    VALUES (i.org_id, name_, left(coalesce(p->>'description', ''), 256), false, 'none',
      CASE WHEN (p->>'closed')::boolean THEN (p->>'updated_at')::timestamptz END,
      (SELECT w.id FROM principals w WHERE w.id = i.created_by AND w.deleted_at IS NULL),
      (p->>'created_at')::timestamptz, (p->>'updated_at')::timestamptz)
    RETURNING id INTO pid;
    -- What every new project has goes: the source's come in its place.
    DELETE FROM project_views WHERE project_id = pid;
    DELETE FROM project_fields WHERE project_id = pid;
    INSERT INTO import_projects (import_id, source_id, project_id, made_by) VALUES (i.id, p->>'id', pid, irid);
    m.made_by := irid;
  ELSE
    UPDATE projects SET title = name_, short_description = left(coalesce(p->>'description', ''), 256),
      closed_at = CASE WHEN (p->>'closed')::boolean THEN coalesce(closed_at, (p->>'updated_at')::timestamptz) END
    WHERE id = pid AND (title, short_description, closed_at IS NULL) IS DISTINCT FROM
      (name_, left(coalesce(p->>'description', ''), 256), NOT (p->>'closed')::boolean);
  END IF;
  FOR x IN SELECT e FROM jsonb_array_elements(coalesce(p->'fields', '[]')) e LOOP
    k := k + 1;
    fid := hagane_import_uuid(pid, 'field', x->>'id');
    BEGIN
      INSERT INTO project_fields AS w (id, project_id, name, kind, options, iteration, position, created_at, updated_at)
      VALUES (fid, pid, hagane_import_line(x->>'name', 50), x->>'kind',
        (SELECT coalesce(jsonb_agg(jsonb_build_object('id', hagane_import_uuid(fid, 'option', o->>'id'), 'name', hagane_import_line(o->>'name', 50),
            'color', CASE WHEN o->>'color' IN ('gray', 'blue', 'green', 'yellow', 'orange', 'red', 'pink', 'purple') THEN o->>'color' ELSE 'gray' END,
            'description', left(coalesce(o->>'description', ''), 255)) ORDER BY n), '[]')
          FROM jsonb_array_elements(CASE WHEN x->>'kind' = 'single_select' THEN coalesce(x->'options', '[]') ELSE '[]' END) WITH ORDINALITY AS a(o, n)),
        CASE WHEN x->>'kind' = 'iteration' THEN jsonb_build_object('duration', (x#>>'{iteration,duration}')::int, 'start_date', x#>>'{iteration,start}',
          'iterations', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', hagane_import_uuid(fid, 'span', s->>'id'), 'title', coalesce(nullif(hagane_import_line(s->>'title', 100), ''), 'Iteration'),
            'start_date', s->>'start', 'duration', (s->>'duration')::int) ORDER BY n), '[]')
            FROM jsonb_array_elements(coalesce(x#>'{iteration,spans}', '[]')) WITH ORDINALITY AS b(s, n))) END,
        k, now_at, now_at)
      ON CONFLICT (id) DO UPDATE SET name = excluded.name, options = excluded.options, iteration = excluded.iteration, position = excluded.position,
        updated_at = excluded.updated_at
      WHERE (w.name, w.options, w.iteration, w.position) IS DISTINCT FROM (excluded.name, excluded.options, excluded.iteration, excluded.position);
    EXCEPTION WHEN check_violation OR unique_violation OR invalid_text_representation THEN
      GET STACKED DIAGNOSTICS c = CONSTRAINT_NAME;
      left_ := hagane_import_add(left_, jsonb_build_object(CASE c WHEN 'project_fields_limit' THEN 'project_field.room'
        WHEN 'project_fields_reserved' THEN 'project_field.taken' WHEN 'project_fields_name' THEN 'project_field.taken' ELSE 'project_field.no_kind' END, 1));
    END;
  END LOOP;
  k := 0;
  FOR x IN SELECT e FROM jsonb_array_elements(coalesce(p->'views', '[]')) e LOOP
    k := k + 1;
    BEGIN
      INSERT INTO project_views AS w (project_id, number, name, layout, filter, group_by, column_field, sort_by, sort_desc, fields, position, created_at, updated_at)
      VALUES (pid, (x->>'number')::int, coalesce(nullif(hagane_import_line(x->>'name', 100), ''), 'View ' || (x->>'number')), x->>'layout',
        left(coalesce(x->>'filter', ''), 1024), hagane_import_field_ref(pid, x->>'group_by'), hagane_import_field_ref(pid, x->>'column'),
        hagane_import_field_ref(pid, x->>'sort_by'), coalesce((x->>'sort_desc')::boolean, false),
        ARRAY(SELECT hagane_import_field_ref(pid, e) FROM jsonb_array_elements_text(coalesce(x->'fields', '[]')) WITH ORDINALITY AS a(e, n)
          WHERE n <= 100 AND e <> '' ORDER BY n),
        k, now_at, now_at)
      ON CONFLICT (project_id, number) DO UPDATE SET name = excluded.name, layout = excluded.layout, filter = excluded.filter, group_by = excluded.group_by,
        column_field = excluded.column_field, sort_by = excluded.sort_by, sort_desc = excluded.sort_desc, fields = excluded.fields,
        position = excluded.position, updated_at = excluded.updated_at
      WHERE (w.name, w.layout, w.filter, w.group_by, w.column_field, w.sort_by, w.sort_desc, w.fields, w.position) IS DISTINCT FROM
        (excluded.name, excluded.layout, excluded.filter, excluded.group_by, excluded.column_field, excluded.sort_by, excluded.sort_desc, excluded.fields, excluded.position);
    EXCEPTION WHEN check_violation THEN
      left_ := hagane_import_add(left_, '{"project_view.room": 1}');
    END;
  END LOOP;
  FOR x IN SELECT e FROM jsonb_array_elements(coalesce(p->'workflows', '[]')) e LOOP
    fid := CASE WHEN coalesce(x->>'field', '') <> '' THEN hagane_import_uuid(pid, 'field', x->>'field') END;
    IF fid IS NOT NULL AND NOT EXISTS (SELECT 1 FROM project_fields y WHERE y.id = fid AND y.project_id = pid AND y.kind = 'single_select') THEN
      fid := NULL;
    END IF;
    UPDATE project_workflows w SET enabled = (x->>'enabled')::boolean, field_id = coalesce(fid, w.field_id),
      option_id = CASE WHEN fid IS NOT NULL AND coalesce(x->>'option', '') <> '' THEN hagane_import_uuid(fid, 'option', x->>'option')
        WHEN fid IS NOT NULL THEN NULL ELSE w.option_id END,
      option_ids = CASE WHEN fid IS NOT NULL THEN ARRAY(SELECT hagane_import_uuid(fid, 'option', o) FROM jsonb_array_elements_text(coalesce(x->'options', '[]')) o
        LIMIT 50) ELSE w.option_ids END,
      updated_at = now_at
    WHERE w.project_id = pid AND w.kind = x->>'kind' AND w.kind IN ('item_added', 'item_closed', 'pull_merged', 'item_reopened', 'status_closes');
  END LOOP;
  -- An option a workflow names that the field hasn't isn't kept.
  UPDATE project_workflows w SET option_id = NULL WHERE w.project_id = pid AND w.option_id IS NOT NULL AND NOT EXISTS (
    SELECT 1 FROM project_fields y, jsonb_array_elements(y.options) o WHERE y.id = w.field_id AND o->>'id' = w.option_id::text);
  UPDATE project_workflows w SET option_ids = ARRAY(SELECT u FROM unnest(w.option_ids) u WHERE EXISTS (
    SELECT 1 FROM project_fields y, jsonb_array_elements(y.options) o WHERE y.id = w.field_id AND o->>'id' = u::text))
  WHERE w.project_id = pid AND cardinality(w.option_ids) > 0;
  RETURN jsonb_build_object('id', pid, 'made', m.made_by IS NOT DISTINCT FROM irid, 'left_out', left_);
END $$;

-- Writes a page of a project's items: [{id, kind (issue, pull, draft or
-- hidden), repo, number, title, body, archived, created_at, updated_at,
-- values: [{field, text, number, date, option, span}]}], an item's values
-- being all it has of the project's own fields. An issue that can't be
-- linked, and one that can't be read there, are counted, and nothing of
-- them is kept. Gives the counts: the repo's own items, and, for the
-- repo that made the project, the rest but those of the import's other
-- repos, which count them themselves. NULL once the lease is lost.
CREATE FUNCTION hagane_import_project_items(irid uuid, held uuid, pid uuid, made boolean, rows_ jsonb, now_at timestamptz) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r      import_repos := hagane_import_held(irid, held);
  x      jsonb;
  v      jsonb;
  iid    uuid;
  item   uuid;
  why    text;
  own    boolean;
  counts boolean;
  fid    uuid;
  kept   uuid[];
  t      jsonb := '{}';
  arch   timestamptz;
BEGIN
  IF r.id IS NULL THEN RETURN NULL; END IF;
  FOR x IN SELECT e FROM jsonb_array_elements(rows_) e LOOP
    own := x->>'kind' IN ('issue', 'pull') AND lower(coalesce(x->>'repo', '')) IN ('', lower(r.source));
    counts := own OR (made AND (x->>'kind' NOT IN ('issue', 'pull') OR NOT EXISTS (SELECT 1 FROM import_repos y
      WHERE y.import_id = r.import_id AND y.id <> irid AND lower(y.source) = lower(x->>'repo') AND y.state NOT IN ('failed', 'cancelled'))));
    IF counts THEN t := hagane_import_add(t, '{"project_items.source": 1}'); END IF;
    item := hagane_import_uuid(pid, 'item', x->>'id');
    arch := CASE WHEN (x->>'archived')::boolean THEN (x->>'updated_at')::timestamptz END;
    IF x->>'kind' = 'hidden' THEN
      IF counts THEN t := hagane_import_add(t, '{"left.project_item.hidden": 1}'); END IF;
      CONTINUE;
    END IF;
    BEGIN
      IF x->>'kind' = 'draft' THEN
        INSERT INTO project_items AS w (id, project_id, draft_title, draft_body, rank, archived_at, created_at, updated_at)
        VALUES (item, pid, coalesce(nullif(hagane_import_line(x->>'title', 256), ''), 'Untitled'), nullif(left(coalesce(x->>'body', ''), 65536), ''),
          NULL, arch, (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz)
        ON CONFLICT (id) DO UPDATE SET draft_title = excluded.draft_title, draft_body = excluded.draft_body, archived_at = excluded.archived_at,
          updated_at = excluded.updated_at
        WHERE w.issue_id IS NULL AND (w.draft_title, w.draft_body, w.archived_at) IS DISTINCT FROM (excluded.draft_title, excluded.draft_body, excluded.archived_at);
      ELSE
        SELECT s.issue_id, s.why INTO iid, why FROM hagane_import_find(r, jsonb_build_object('repo', x->'repo', 'number', x->'number',
          'pull', x->>'kind' = 'pull')) s;
        IF why <> '' THEN
          IF counts AND why <> 'waiting' THEN t := hagane_import_add(t, jsonb_build_object('left.project_item.' || why, 1)); END IF;
          CONTINUE;
        END IF;
        -- One added here already is the same item.
        item := coalesce((SELECT y.id FROM project_items y WHERE y.project_id = pid AND y.issue_id = iid), item);
        IF EXISTS (SELECT 1 FROM project_items y WHERE y.id = item AND y.issue_id IS DISTINCT FROM iid AND y.issue_id IS NOT NULL) THEN
          DELETE FROM project_items WHERE id = item;
        END IF;
        INSERT INTO project_items AS w (id, project_id, issue_id, rank, archived_at, created_at, updated_at)
        VALUES (item, pid, iid, NULL, arch, (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz)
        ON CONFLICT (id) DO UPDATE SET issue_id = excluded.issue_id, draft_title = NULL, draft_body = NULL, archived_at = excluded.archived_at,
          updated_at = excluded.updated_at
        WHERE (w.issue_id, w.archived_at) IS DISTINCT FROM (excluded.issue_id, excluded.archived_at);
      END IF;
    EXCEPTION WHEN check_violation OR foreign_key_violation OR unique_violation THEN
      IF counts THEN t := hagane_import_add(t, '{"left.project_item.room": 1}'); END IF;
      CONTINUE;
    END;
    IF counts THEN t := hagane_import_add(t, '{"project_items.arrived": 1}'); END IF;
    INSERT INTO import_project_items (project_id, source_id, item_id, seen_at) VALUES (pid, x->>'id', item, now_at)
    ON CONFLICT (project_id, source_id) DO UPDATE SET item_id = excluded.item_id, seen_at = excluded.seen_at;
    kept := '{}';
    FOR v IN SELECT e FROM jsonb_array_elements(coalesce(x->'values', '[]')) e LOOP
      fid := hagane_import_uuid(pid, 'field', v->>'field');
      CONTINUE WHEN NOT EXISTS (SELECT 1 FROM project_fields y WHERE y.id = fid AND y.project_id = pid);
      BEGIN
        INSERT INTO project_item_values AS w (item_id, field_id, project_id, text_value, number_value, date_value, option_id, iteration_id, updated_at)
        VALUES (item, fid, pid, nullif(left(coalesce(v->>'text', ''), 1024), ''), (v->>'number')::float8, (v->>'date')::date,
          CASE WHEN coalesce(v->>'option', '') <> '' THEN hagane_import_uuid(fid, 'option', v->>'option') END,
          CASE WHEN coalesce(v->>'span', '') <> '' THEN hagane_import_uuid(fid, 'span', v->>'span') END, now_at)
        ON CONFLICT (item_id, field_id) DO UPDATE SET text_value = excluded.text_value, number_value = excluded.number_value,
          date_value = excluded.date_value, option_id = excluded.option_id, iteration_id = excluded.iteration_id, updated_at = excluded.updated_at
        WHERE (w.text_value, w.number_value, w.date_value, w.option_id, w.iteration_id) IS DISTINCT FROM
          (excluded.text_value, excluded.number_value, excluded.date_value, excluded.option_id, excluded.iteration_id);
        kept := kept || fid;
      EXCEPTION WHEN check_violation OR foreign_key_violation OR invalid_datetime_format OR datetime_field_overflow THEN
        NULL;
      END;
    END LOOP;
    DELETE FROM project_item_values WHERE item_id = item AND NOT field_id = ANY(kept);
  END LOOP;
  RETURN t;
END $$;

-- A project read whole since since: the items an import wrote that no
-- listing has had since go, and the repo's tally keeps counts as the
-- project's (key_), replacing what an earlier try counted.
CREATE FUNCTION hagane_import_project_done(irid uuid, held uuid, pid uuid, since timestamptz, key_ text, counts jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  DELETE FROM project_items it USING import_project_items m WHERE m.project_id = pid AND m.item_id = it.id AND m.seen_at < since;
  DELETE FROM import_project_items m WHERE m.project_id = pid AND m.seen_at < since;
  UPDATE import_repos SET tally = tally || jsonb_build_object('project:' || key_, counts), attempts = 1, last_error = '', updated_at = now_at WHERE id = irid;
  RETURN true;
END $$;

-- The phase's tally so far; NULL once the lease is lost.
CREATE FUNCTION hagane_import_tallied(irid uuid, held uuid) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN r.tally;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_import_add(jsonb, jsonb), hagane_import_uuid(uuid, text, text), hagane_import_line(text, int), hagane_import_field_ref(uuid, text), hagane_import_find(import_repos, jsonb),
  hagane_import_relate(text, uuid, uuid, int, timestamptz), hagane_import_relation_key(text) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_import_stage(uuid, uuid, jsonb), hagane_import_kinds(uuid, uuid, jsonb, timestamptz),
  hagane_import_values(uuid, uuid, bigint, int, timestamptz), hagane_import_related(uuid, uuid, bigint, int),
  hagane_import_relations(uuid, uuid, jsonb, text, timestamptz), hagane_import_resolve(uuid, uuid, timestamptz),
  hagane_import_project(uuid, uuid, jsonb, timestamptz), hagane_import_project_items(uuid, uuid, uuid, boolean, jsonb, timestamptz),
  hagane_import_project_done(uuid, uuid, uuid, timestamptz, text, jsonb, timestamptz), hagane_import_tallied(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_stage(uuid, uuid, jsonb), hagane_import_kinds(uuid, uuid, jsonb, timestamptz),
  hagane_import_values(uuid, uuid, bigint, int, timestamptz), hagane_import_related(uuid, uuid, bigint, int),
  hagane_import_relations(uuid, uuid, jsonb, text, timestamptz), hagane_import_resolve(uuid, uuid, timestamptz),
  hagane_import_project(uuid, uuid, jsonb, timestamptz), hagane_import_project_items(uuid, uuid, uuid, boolean, jsonb, timestamptz),
  hagane_import_project_done(uuid, uuid, uuid, timestamptz, text, jsonb, timestamptz), hagane_import_tallied(uuid, uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_import_tallied(uuid, uuid);
DROP FUNCTION hagane_import_project_done(uuid, uuid, uuid, timestamptz, text, jsonb, timestamptz);
DROP FUNCTION hagane_import_project_items(uuid, uuid, uuid, boolean, jsonb, timestamptz);
DROP FUNCTION hagane_import_project(uuid, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_import_resolve(uuid, uuid, timestamptz);
DROP FUNCTION hagane_import_relations(uuid, uuid, jsonb, text, timestamptz);
DROP FUNCTION hagane_import_related(uuid, uuid, bigint, int);
DROP FUNCTION hagane_import_values(uuid, uuid, bigint, int, timestamptz);
DROP FUNCTION hagane_import_kinds(uuid, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_import_stage(uuid, uuid, jsonb);
DROP FUNCTION hagane_import_relation_key(text);
DROP FUNCTION hagane_import_relate(text, uuid, uuid, int, timestamptz);
DROP FUNCTION hagane_import_find(import_repos, jsonb);
DROP FUNCTION hagane_import_field_ref(uuid, text);
DROP FUNCTION hagane_import_line(text, int);
DROP FUNCTION hagane_import_uuid(uuid, text, text);
DROP FUNCTION hagane_import_add(jsonb, jsonb);
DROP TABLE import_project_items;
DROP TABLE import_projects;
DROP TABLE import_pending;
DROP TABLE import_plans;
UPDATE import_repos SET phase = 'lfs' WHERE phase = 'planning';
ALTER TABLE import_repos DROP COLUMN tally, DROP CONSTRAINT import_repos_phase_check, ADD CONSTRAINT import_repos_phase_check
  CHECK (phase IN ('repo', 'git', 'labels', 'issues', 'comments', 'pulls', 'events', 'reactions', 'refs', 'lfs', 'scan'));
