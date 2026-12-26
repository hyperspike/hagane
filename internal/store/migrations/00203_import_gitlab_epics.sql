-- +goose Up
-- GitLab's epics (docs/design/importers.md §8, planning.md §9): a group's,
-- so they come to one repo of the import, chosen for them (epics). There
-- they are issues of type Epic, numbered after the repo's issues and merge
-- requests, with their child epics and their issues as sub-issues. Their
-- numbers are kept with the rest, as epic's, which no reference in a text
-- or by an old number finds.
ALTER TABLE import_repos ADD COLUMN epics boolean NOT NULL DEFAULT false;
ALTER TABLE import_numbers ADD COLUMN epic boolean NOT NULL DEFAULT false, ADD CHECK (NOT (merge AND epic)),
  DROP CONSTRAINT import_numbers_pkey, ADD PRIMARY KEY (import_repo_id, merge, epic, iid);

DROP FUNCTION hagane_import_was(uuid, uuid, bigint);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_create_import(iid uuid, oid uuid, cid uuid, repos_ jsonb, now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_import_org(oid, 'org.imports.write') THEN
    RAISE EXCEPTION 'may not import into the org' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM 1 FROM import_connections c JOIN import_connection_orgs x ON x.connection_id = c.id AND x.org_id = oid
    WHERE c.id = cid AND c.enterprise_id = hagane_current_enterprise() FOR SHARE OF c;
  IF NOT FOUND THEN RETURN NULL; END IF;
  INSERT INTO imports (id, enterprise_id, org_id, connection_id, kind, host, created_by, created_at)
  SELECT iid, c.enterprise_id, oid, c.id, c.kind, c.host, hagane_current_principal(), now_at FROM import_connections c WHERE c.id = cid;
  INSERT INTO import_repos (import_id, position, source, name, visibility, epics, not_before, updated_at)
  SELECT iid, r.n, r.v->>'source', r.v->>'name', r.v->>'visibility', coalesce((r.v->>'epics')::boolean, false), now_at, now_at
  FROM jsonb_array_elements(repos_) WITH ORDINALITY AS r(v, n);
  RETURN iid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_import_number(irid uuid, held uuid, rows_ jsonb, done boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held); top bigint;
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  SELECT coalesce(max(n.number), 0) INTO top FROM import_numbers n WHERE n.import_repo_id = irid;
  INSERT INTO import_numbers (import_repo_id, merge, epic, iid, number)
  SELECT irid, x.merge, x.epic, x.iid, top + row_number() OVER (ORDER BY x.ord) FROM (
    SELECT (v->>'merge')::boolean AS merge, coalesce((v->>'epic')::boolean, false) AS epic, (v->>'iid')::bigint AS iid, min(ord) AS ord
    FROM jsonb_array_elements(rows_) WITH ORDINALITY AS a(v, ord) GROUP BY 1, 2, 3) x
  WHERE NOT EXISTS (SELECT 1 FROM import_numbers n WHERE n.import_repo_id = irid AND n.merge = x.merge AND n.epic = x.epic AND n.iid = x.iid);
  UPDATE import_repos SET numbered = numbered OR done, last_number = greatest(last_number, (SELECT max(n.number) FROM import_numbers n WHERE n.import_repo_id = irid)) WHERE id = irid;
  RETURN true;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_import_lookup(irid uuid, held uuid, sources text[], merges boolean[], iids bigint[])
RETURNS TABLE (ord bigint, own boolean, name text, number bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT a.ord, x.id = r.id, o.login || '/' || x.name, n.number
  FROM unnest(sources, merges, iids) WITH ORDINALITY AS a(source, merge, iid, ord)
  JOIN import_repos x ON x.import_id = r.import_id AND lower(x.source) = lower(a.source) AND x.state <> 'cancelled'
  JOIN imports i ON i.id = x.import_id JOIN orgs o ON o.id = i.org_id
  JOIN import_numbers n ON n.import_repo_id = x.id AND n.merge = a.merge AND NOT n.epic AND n.iid = a.iid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_import_was(irid uuid, held uuid, number_ bigint) RETURNS TABLE (merge boolean, iid bigint, epic boolean)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT n.merge, n.iid, n.epic FROM import_numbers n WHERE n.import_repo_id = r.id AND n.number = number_;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_imported_numbers(rid uuid, merge_ boolean, iids bigint[]) RETURNS TABLE (iid bigint, number bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT n.iid, n.number FROM import_numbers n JOIN import_repos r ON r.id = n.import_repo_id
  WHERE r.repo_id = rid AND r.state = 'finished' AND n.merge = merge_ AND NOT n.epic AND n.iid = ANY(iids);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_import_find(r import_repos, ref jsonb, change boolean) RETURNS TABLE (issue_id uuid, why text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  i    imports;
  src  text := lower(coalesce(ref->>'repo', ''));
  pull boolean := coalesce((ref->>'pull')::boolean, false);
  num  bigint := (ref->>'number')::bigint;
  y    import_repos;
  sib  boolean := false;
  row_ uuid;
  hit  issues;
BEGIN
  SELECT * INTO i FROM imports WHERE id = r.import_id;
  IF src = '' OR src = lower(r.source) THEN
    y := r;
  ELSE
    SELECT * INTO y FROM import_repos x WHERE x.import_id = r.import_id AND lower(x.source) = src AND x.state <> 'cancelled' LIMIT 1;
    IF FOUND THEN
      sib := true;
    ELSE
      SELECT x.* INTO y FROM import_repos x JOIN imports j ON j.id = x.import_id JOIN repos p ON p.id = x.repo_id AND p.deleted_at IS NULL
      WHERE j.org_id = i.org_id AND j.host = i.host AND lower(x.source) = src AND x.state IN ('importing', 'imported', 'finished')
      ORDER BY x.updated_at DESC LIMIT 1;
    END IF;
  END IF;
  IF y.id IS NOT NULL AND coalesce((ref->>'iid')::bigint, 0) > 0 THEN
    num := (SELECT n.number FROM import_numbers n WHERE n.import_repo_id = y.id AND n.merge = pull AND NOT n.epic AND n.iid = (ref->>'iid')::bigint);
  END IF;
  IF y.id IS NOT NULL AND num IS NOT NULL THEN
    row_ := (SELECT t.row_id FROM import_items t WHERE t.import_repo_id = y.id AND t.kind = 'issue' AND t.number = num);
  END IF;
  IF row_ IS NULL THEN
    -- A repo of the import that hasn't been through its planning yet
    -- writes what waits for it when it is (hagane_import_resolve).
    RETURN QUERY SELECT NULL::uuid, CASE WHEN sib AND y.state IN ('planning', 'planned', 'importing')
      AND (y.phase NOT IN ('planning', 'lfs', 'scan') OR (y.phase = 'planning' AND y.cursor NOT LIKE 'projects%')) THEN 'waiting' ELSE 'not_here' END;
    RETURN;
  END IF;
  SELECT * INTO hit FROM issues s WHERE s.id = row_ AND s.repo_id = y.repo_id AND s.deleted_at IS NULL;
  IF hit.id IS NULL OR (hit.kind = 'pull') IS DISTINCT FROM pull OR NOT hagane_import_may(r, hit.id, change) THEN
    -- Said as one that isn't here: the report tells nothing of what the
    -- import's starter can't read, not even that it is there.
    RETURN QUERY SELECT NULL::uuid, 'not_here'::text;
    RETURN;
  END IF;
  RETURN QUERY SELECT hit.id, ''::text;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Whether the repo takes its group's epics, for its plan too.
CREATE FUNCTION hagane_import_takes_epics(irid uuid, held uuid) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN coalesce((SELECT x.epics FROM import_repos x WHERE x.id = irid AND x.lease = held), false);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The numbers its epics have here, by their iids there.
CREATE FUNCTION hagane_import_epics(irid uuid, held uuid) RETURNS TABLE (iid bigint, number bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT n.iid, n.number FROM import_numbers n WHERE n.import_repo_id = r.id AND n.epic ORDER BY n.iid;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_import_was(uuid, uuid, bigint), hagane_import_takes_epics(uuid, uuid), hagane_import_epics(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_was(uuid, uuid, bigint), hagane_import_takes_epics(uuid, uuid), hagane_import_epics(uuid, uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_import_epics(uuid, uuid);
DROP FUNCTION hagane_import_takes_epics(uuid, uuid);
DROP FUNCTION hagane_import_was(uuid, uuid, bigint);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_create_import(iid uuid, oid uuid, cid uuid, repos_ jsonb, now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_import_org(oid, 'org.imports.write') THEN
    RAISE EXCEPTION 'may not import into the org' USING ERRCODE = 'insufficient_privilege';
  END IF;
  PERFORM 1 FROM import_connections c JOIN import_connection_orgs x ON x.connection_id = c.id AND x.org_id = oid
    WHERE c.id = cid AND c.enterprise_id = hagane_current_enterprise() FOR SHARE OF c;
  IF NOT FOUND THEN RETURN NULL; END IF;
  INSERT INTO imports (id, enterprise_id, org_id, connection_id, kind, host, created_by, created_at)
  SELECT iid, c.enterprise_id, oid, c.id, c.kind, c.host, hagane_current_principal(), now_at FROM import_connections c WHERE c.id = cid;
  INSERT INTO import_repos (import_id, position, source, name, visibility, not_before, updated_at)
  SELECT iid, r.n, r.v->>'source', r.v->>'name', r.v->>'visibility', now_at, now_at
  FROM jsonb_array_elements(repos_) WITH ORDINALITY AS r(v, n);
  RETURN iid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_import_number(irid uuid, held uuid, rows_ jsonb, done boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held); top bigint;
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  SELECT coalesce(max(n.number), 0) INTO top FROM import_numbers n WHERE n.import_repo_id = irid;
  INSERT INTO import_numbers (import_repo_id, merge, iid, number)
  SELECT irid, x.merge, x.iid, top + row_number() OVER (ORDER BY x.ord) FROM (
    SELECT (v->>'merge')::boolean AS merge, (v->>'iid')::bigint AS iid, min(ord) AS ord
    FROM jsonb_array_elements(rows_) WITH ORDINALITY AS a(v, ord) GROUP BY 1, 2) x
  WHERE NOT EXISTS (SELECT 1 FROM import_numbers n WHERE n.import_repo_id = irid AND n.merge = x.merge AND n.iid = x.iid);
  UPDATE import_repos SET numbered = numbered OR done, last_number = greatest(last_number, (SELECT max(n.number) FROM import_numbers n WHERE n.import_repo_id = irid)) WHERE id = irid;
  RETURN true;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_import_lookup(irid uuid, held uuid, sources text[], merges boolean[], iids bigint[])
RETURNS TABLE (ord bigint, own boolean, name text, number bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT a.ord, x.id = r.id, o.login || '/' || x.name, n.number
  FROM unnest(sources, merges, iids) WITH ORDINALITY AS a(source, merge, iid, ord)
  JOIN import_repos x ON x.import_id = r.import_id AND lower(x.source) = lower(a.source) AND x.state <> 'cancelled'
  JOIN imports i ON i.id = x.import_id JOIN orgs o ON o.id = i.org_id
  JOIN import_numbers n ON n.import_repo_id = x.id AND n.merge = a.merge AND n.iid = a.iid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_imported_numbers(rid uuid, merge_ boolean, iids bigint[]) RETURNS TABLE (iid bigint, number bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT n.iid, n.number FROM import_numbers n JOIN import_repos r ON r.id = n.import_repo_id
  WHERE r.repo_id = rid AND r.state = 'finished' AND n.merge = merge_ AND n.iid = ANY(iids);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_import_find(r import_repos, ref jsonb, change boolean) RETURNS TABLE (issue_id uuid, why text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  i    imports;
  src  text := lower(coalesce(ref->>'repo', ''));
  pull boolean := coalesce((ref->>'pull')::boolean, false);
  num  bigint := (ref->>'number')::bigint;
  y    import_repos;
  sib  boolean := false;
  row_ uuid;
  hit  issues;
BEGIN
  SELECT * INTO i FROM imports WHERE id = r.import_id;
  IF src = '' OR src = lower(r.source) THEN
    y := r;
  ELSE
    SELECT * INTO y FROM import_repos x WHERE x.import_id = r.import_id AND lower(x.source) = src AND x.state <> 'cancelled' LIMIT 1;
    IF FOUND THEN
      sib := true;
    ELSE
      SELECT x.* INTO y FROM import_repos x JOIN imports j ON j.id = x.import_id JOIN repos p ON p.id = x.repo_id AND p.deleted_at IS NULL
      WHERE j.org_id = i.org_id AND j.host = i.host AND lower(x.source) = src AND x.state IN ('importing', 'imported', 'finished')
      ORDER BY x.updated_at DESC LIMIT 1;
    END IF;
  END IF;
  IF y.id IS NOT NULL AND coalesce((ref->>'iid')::bigint, 0) > 0 THEN
    num := (SELECT n.number FROM import_numbers n WHERE n.import_repo_id = y.id AND n.merge = pull AND n.iid = (ref->>'iid')::bigint);
  END IF;
  IF y.id IS NOT NULL AND num IS NOT NULL THEN
    row_ := (SELECT t.row_id FROM import_items t WHERE t.import_repo_id = y.id AND t.kind = 'issue' AND t.number = num);
  END IF;
  IF row_ IS NULL THEN
    -- A repo of the import that hasn't been through its planning yet
    -- writes what waits for it when it is (hagane_import_resolve).
    RETURN QUERY SELECT NULL::uuid, CASE WHEN sib AND y.state IN ('planning', 'planned', 'importing')
      AND (y.phase NOT IN ('planning', 'lfs', 'scan') OR (y.phase = 'planning' AND y.cursor NOT LIKE 'projects%')) THEN 'waiting' ELSE 'not_here' END;
    RETURN;
  END IF;
  SELECT * INTO hit FROM issues s WHERE s.id = row_ AND s.repo_id = y.repo_id AND s.deleted_at IS NULL;
  IF hit.id IS NULL OR (hit.kind = 'pull') IS DISTINCT FROM pull OR NOT hagane_import_may(r, hit.id, change) THEN
    -- Said as one that isn't here: the report tells nothing of what the
    -- import's starter can't read, not even that it is there.
    RETURN QUERY SELECT NULL::uuid, 'not_here'::text;
    RETURN;
  END IF;
  RETURN QUERY SELECT hit.id, ''::text;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_import_was(irid uuid, held uuid, number_ bigint) RETURNS TABLE (merge boolean, iid bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT n.merge, n.iid FROM import_numbers n WHERE n.import_repo_id = r.id AND n.number = number_;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_import_was(uuid, uuid, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_was(uuid, uuid, bigint) TO hagane_app;
DELETE FROM import_numbers WHERE epic;
ALTER TABLE import_numbers DROP CONSTRAINT import_numbers_pkey, ADD PRIMARY KEY (import_repo_id, merge, iid), DROP COLUMN epic;
ALTER TABLE import_repos DROP COLUMN epics;
