-- +goose Up
-- Org export, E3 (docs/design/org-export.md): an export brought into an
-- empty org, here or on another Hagane. Its parts are uploaded, or named by
-- an export of this Hagane's; the worker checks every file against the
-- manifest, then writes the org unit by unit, each in one transaction, so
-- a stopped worker's successor goes on from the next. Repos arrive closed,
-- as an import's do, and open when the whole org has arrived.
--
-- People: an export from this enterprise names its own logins, so they are
-- the same people. From elsewhere, nobody is matched by login (that would
-- give one person's words to another, docs/design/importers.md §5): a
-- member whose identity provider and subject are this enterprise's is that
-- person, and the rest become import identities of the export's host, for
-- the enterprise's owners to map, as other imports' are.

-- An export says where it came from: the source id of who did what at
-- another forge, so importing it again finds the same import identity.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_was(i uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object('host', host, 'id', source_id, 'login', login, 'url', url) FROM import_identities WHERE id = i
$$;
-- +goose StatementEnd

CREATE TABLE org_imports (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises ON DELETE CASCADE,
  org_id        uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  requested_by  uuid REFERENCES principals,
  -- An export of this Hagane's, whose parts are read where they are.
  from_export   uuid REFERENCES org_exports ON DELETE SET NULL,
  -- uploading: parts are being sent; queued: all are here.
  state         text NOT NULL CHECK (state IN ('uploading', 'queued', 'running', 'finished', 'failed')),
  parts         int NOT NULL CHECK (parts BETWEEN 1 AND 100000),
  -- From the manifest, once the worker has checked it.
  manifest      jsonb,
  -- The export's logins are this enterprise's.
  same          boolean NOT NULL DEFAULT false,
  units         jsonb,
  units_done    int NOT NULL DEFAULT 0,
  counts        jsonb NOT NULL DEFAULT '{}',
  -- What has no home here, by kind: {kind: {count, why}}.
  left_out      jsonb NOT NULL DEFAULT '{}',
  error         text NOT NULL DEFAULT '' CHECK (length(error) <= 4096),
  lease         uuid,
  leased_until  timestamptz,
  attempts      int NOT NULL DEFAULT 0,
  not_before    timestamptz,
  created_at    timestamptz NOT NULL,
  started_at    timestamptz,
  finished_at   timestamptz
);
CREATE UNIQUE INDEX org_imports_one ON org_imports (org_id) WHERE state IN ('uploading', 'queued', 'running');
CREATE INDEX org_imports_due ON org_imports (not_before) WHERE state IN ('queued', 'running');

CREATE TABLE org_import_parts (
  import_id  uuid NOT NULL REFERENCES org_imports ON DELETE CASCADE,
  n          int NOT NULL,
  key        text NOT NULL,
  size       bigint NOT NULL,
  sha256     text NOT NULL,
  created_at timestamptz NOT NULL,
  PRIMARY KEY (import_id, n)
);

-- Who each login of the export is here: a person, an import identity, or
-- nobody (ghost).
CREATE TABLE org_import_people (
  import_id    uuid NOT NULL REFERENCES org_imports ON DELETE CASCADE,
  login        text NOT NULL,
  principal_id uuid REFERENCES principals ON DELETE SET NULL,
  identity_id  uuid REFERENCES import_identities ON DELETE SET NULL,
  how          text NOT NULL CHECK (how IN ('same', 'identity', 'unmapped', 'ghost')),
  PRIMARY KEY (import_id, login)
);

-- The export's ids, which link its records, and what each is here.
CREATE TABLE org_import_ids (
  import_id uuid NOT NULL REFERENCES org_imports ON DELETE CASCADE,
  kind      text NOT NULL,
  old       text NOT NULL,
  new       uuid NOT NULL,
  PRIMARY KEY (import_id, kind, old)
);

-- Each repo as it arrives.
CREATE TABLE org_import_repos (
  import_id  uuid NOT NULL REFERENCES org_imports ON DELETE CASCADE,
  name       text NOT NULL,
  repo_id    uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  gitdb_id   bigint,
  git_done   boolean NOT NULL DEFAULT false,
  generation bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (import_id, name)
);

-- Links between records of different repos, made once every repo is here.
CREATE TABLE org_import_pending (
  import_id uuid NOT NULL REFERENCES org_imports ON DELETE CASCADE,
  seq       bigserial,
  kind      text NOT NULL,
  j         jsonb NOT NULL,
  PRIMARY KEY (import_id, seq)
);

-- The audit log of the org the export was of: evidence, kept as it came,
-- apart from this org's own log, and never replayed.
CREATE TABLE org_imported_audit (
  import_id uuid NOT NULL REFERENCES org_imports ON DELETE CASCADE,
  org_id    uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  seq       bigint NOT NULL,
  record    jsonb NOT NULL,
  PRIMARY KEY (import_id, seq)
);
CREATE TABLE org_imported_audit_chains (
  import_id uuid PRIMARY KEY REFERENCES org_imports ON DELETE CASCADE,
  org_id    uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  chain     jsonb NOT NULL
);

ALTER TABLE org_imports ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_import_parts ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_import_people ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_import_ids ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_import_repos ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_import_pending ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_imported_audit ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_imported_audit_chains ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin

-- An array in a record, or none: a field may be JSON null.
CREATE FUNCTION hagane_org_import_arr(j jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$ SELECT CASE WHEN jsonb_typeof(j) = 'array' THEN j ELSE '[]'::jsonb END $$;

-- --- The API: owners of the org, as for exports (org.export) ---

-- An import into oid, which must have no repos yet: from an export of this
-- Hagane's (xid), or of parts parts to be uploaded. NULL when one is going.
CREATE FUNCTION hagane_org_import_create(oid uuid, xid uuid, parts_ int, now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE o orgs; x org_exports; id_ uuid; n int;
BEGIN
  IF NOT hagane_export_may(oid) THEN
    RAISE EXCEPTION 'not allowed' USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT * INTO o FROM orgs WHERE id = oid AND deleted_at IS NULL;
  IF EXISTS (SELECT 1 FROM repos WHERE org_id = oid AND deleted_at IS NULL) THEN
    RAISE EXCEPTION 'the org has repositories already' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  IF xid IS NOT NULL THEN
    SELECT * INTO x FROM org_exports WHERE id = xid AND enterprise_id = o.enterprise_id AND state = 'finished';
    IF NOT FOUND THEN
      RAISE EXCEPTION 'no finished export of this enterprise''s has that id' USING ERRCODE = 'no_data_found';
    END IF;
    -- An org's, and its owners' only: one can't bring in an org one can't
    -- export. A legal hold's export of direct conversations has no org.
    IF x.org_id IS NULL OR NOT hagane_export_may(x.org_id) THEN
      RAISE EXCEPTION 'not allowed' USING ERRCODE = 'insufficient_privilege';
    END IF;
    SELECT count(*) INTO n FROM org_export_parts WHERE export_id = xid;
  ELSE
    n := parts_;
  END IF;
  INSERT INTO org_imports (enterprise_id, org_id, requested_by, from_export, state, parts, created_at, not_before)
  VALUES (o.enterprise_id, oid, hagane_current_principal(), xid, CASE WHEN xid IS NULL THEN 'uploading' ELSE 'queued' END, n, now_at, now_at)
  ON CONFLICT (org_id) WHERE state IN ('uploading', 'queued', 'running') DO NOTHING
  RETURNING id INTO id_;
  IF id_ IS NOT NULL AND xid IS NOT NULL THEN
    INSERT INTO org_import_parts (import_id, n, key, size, sha256, created_at)
    SELECT id_, p.n, p.key, p.size, p.sha256, now_at FROM org_export_parts p WHERE p.export_id = xid;
  END IF;
  RETURN id_;
END $$;

-- A part uploaded, stored at key. When the last is here, the import starts.
CREATE FUNCTION hagane_org_import_part(oid uuid, iid uuid, n_ int, key_ text, size_ bigint, sum_ text, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; old text;
BEGIN
  IF NOT hagane_export_may(oid) THEN RETURN 'missing'; END IF;
  SELECT * INTO i FROM org_imports WHERE id = iid AND org_id = oid FOR UPDATE;
  IF NOT FOUND THEN RETURN 'missing'; END IF;
  IF i.state <> 'uploading' THEN RETURN 'not_uploading'; END IF;
  IF n_ < 1 OR n_ > i.parts THEN RETURN 'no_such_part'; END IF;
  SELECT key INTO old FROM org_import_parts WHERE import_id = iid AND n = n_;
  INSERT INTO org_import_parts (import_id, n, key, size, sha256, created_at) VALUES (iid, n_, key_, size_, sum_, now_at)
  ON CONFLICT (import_id, n) DO UPDATE SET key = excluded.key, size = excluded.size, sha256 = excluded.sha256, created_at = now_at;
  IF (SELECT count(*) FROM org_import_parts WHERE import_id = iid) = i.parts THEN
    UPDATE org_imports SET state = 'queued', not_before = now_at WHERE id = iid;
  END IF;
  RETURN coalesce(old, '');
END $$;

CREATE FUNCTION hagane_org_imports(oid uuid, iid uuid, lim int) RETURNS TABLE (id uuid, state text, from_export uuid, parts int,
  parts_here int, requested_by uuid, units int, units_done int, counts jsonb, left_out jsonb, people jsonb, error text,
  created_at timestamptz, started_at timestamptz, finished_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_export_may(oid) THEN RETURN; END IF;
  RETURN QUERY SELECT i.id, i.state, i.from_export, i.parts,
    (SELECT count(*)::int FROM org_import_parts p WHERE p.import_id = i.id), i.requested_by,
    coalesce(jsonb_array_length(i.units), 0), i.units_done, i.counts, i.left_out,
    (SELECT coalesce(jsonb_object_agg(how, c), '{}') FROM (SELECT how, count(*) AS c FROM org_import_people p WHERE p.import_id = i.id GROUP BY how) h),
    i.error, i.created_at, i.started_at, i.finished_at
  FROM org_imports i WHERE i.org_id = oid AND (iid IS NULL OR i.id = iid) ORDER BY i.created_at DESC, i.id LIMIT lim;
END $$;

-- --- The worker ---

CREATE FUNCTION hagane_org_import_claim(now_at timestamptz, lasts interval) RETURNS TABLE (id uuid, lease uuid, org_id uuid,
  enterprise_id uuid, org text, requested_by uuid, units jsonb, units_done int, attempts int, same boolean, manifest jsonb)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE l uuid := gen_random_uuid();
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY UPDATE org_imports i SET state = 'running', lease = l, leased_until = now_at + lasts, attempts = i.attempts + 1,
    started_at = coalesce(i.started_at, now_at)
  FROM (SELECT x.id FROM org_imports x WHERE x.state IN ('queued', 'running') AND x.not_before <= now_at
        AND (x.leased_until IS NULL OR x.leased_until < now_at) ORDER BY x.not_before, x.id LIMIT 1 FOR UPDATE SKIP LOCKED) d
  WHERE i.id = d.id
  RETURNING i.id, i.lease, i.org_id, i.enterprise_id, (SELECT o.login FROM orgs o WHERE o.id = i.org_id), i.requested_by, i.units,
    i.units_done, i.attempts, i.same, i.manifest;
END $$;

CREATE FUNCTION hagane_org_import_renew(iid uuid, held uuid, until_ timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_imports SET leased_until = until_ WHERE id = iid AND lease = held AND state = 'running';
  RETURN FOUND;
END $$;

CREATE FUNCTION hagane_org_import_parts(iid uuid) RETURNS TABLE (n int, key text, size bigint, sha256 text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT p.n, p.key, p.size, p.sha256 FROM org_import_parts p WHERE p.import_id = iid ORDER BY p.n;
END $$;

-- The manifest checked, and the units fixed, once. An export this Hagane
-- wrote for the enterprise has the same people, matched by login. An
-- uploaded one never does, whatever its manifest says: its people would be
-- whoever its maker named.
CREATE FUNCTION hagane_org_import_plan(iid uuid, held uuid, manifest_ jsonb, units_ jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u jsonb;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_imports i SET manifest = coalesce(i.manifest, manifest_), units = coalesce(i.units, units_),
    same = CASE WHEN i.units IS NULL THEN i.from_export IS NOT NULL AND (manifest_->>'enterprise') = i.enterprise_id::text ELSE i.same END
  WHERE i.id = iid AND i.lease = held AND i.state = 'running' RETURNING i.units INTO u;
  RETURN u;
END $$;

-- A unit done, under the lease, with what it counted and left out.
CREATE FUNCTION hagane_org_import_unit(iid uuid, held uuid, done_ int, counts_ jsonb, left_ jsonb) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE k text; v jsonb;
BEGIN
  PERFORM hagane_worker_only();
  PERFORM 1 FROM org_imports WHERE id = iid AND lease = held AND state = 'running' AND units_done = done_ - 1 FOR UPDATE;
  IF NOT FOUND THEN RETURN false; END IF;
  FOR k, v IN SELECT * FROM jsonb_each(counts_) LOOP
    UPDATE org_imports SET counts = jsonb_set(counts, ARRAY[k], to_jsonb(coalesce((counts->>k)::bigint, 0) + (v #>> '{}')::bigint)) WHERE id = iid;
  END LOOP;
  FOR k, v IN SELECT * FROM jsonb_each(left_) LOOP
    UPDATE org_imports SET left_out = jsonb_set(left_out, ARRAY[k], jsonb_build_object('count',
      coalesce((left_out->k->>'count')::bigint, 0) + (v->>'count')::bigint, 'why', v->>'why')) WHERE id = iid;
  END LOOP;
  UPDATE org_imports SET units_done = done_ WHERE id = iid;
  RETURN true;
END $$;

CREATE FUNCTION hagane_org_import_release(iid uuid, held uuid, err text, again_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_imports SET lease = NULL, leased_until = NULL, error = left(err, 4096),
    state = CASE WHEN again_at IS NULL THEN 'failed' ELSE state END, not_before = coalesce(again_at, not_before),
    finished_at = CASE WHEN again_at IS NULL THEN again_at END
  WHERE id = iid AND lease = held;
END $$;

-- --- People ---

-- Who a login of the export is here, decided once per import.
CREATE FUNCTION hagane_org_import_person(iid uuid, login_ text) RETURNS org_import_people
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; p org_import_people; pid uuid; wid uuid; host_ text;
BEGIN
  SELECT * INTO p FROM org_import_people WHERE import_id = iid AND login = login_;
  IF FOUND THEN RETURN p; END IF;
  SELECT * INTO i FROM org_imports WHERE id = iid;
  IF login_ = 'ghost' THEN
    INSERT INTO org_import_people VALUES (iid, login_, NULL, NULL, 'ghost') RETURNING * INTO p;
    RETURN p;
  END IF;
  IF i.same THEN
    SELECT id INTO pid FROM principals WHERE enterprise_id = i.enterprise_id AND lower(login) = lower(login_) AND purged_at IS NULL;
  END IF;
  IF pid IS NOT NULL THEN
    INSERT INTO org_import_people VALUES (iid, login_, pid, NULL, 'same') RETURNING * INTO p;
    RETURN p;
  END IF;
  host_ := coalesce(nullif(i.manifest->>'host', ''), 'hagane');
  INSERT INTO import_identities AS t (enterprise_id, host, source_id, login, url, created_at, updated_at)
  VALUES (i.enterprise_id, host_, login_, login_, host_ || '/' || login_, now(), now())
  ON CONFLICT (enterprise_id, host, source_id) DO UPDATE SET updated_at = t.updated_at
  RETURNING id INTO wid;
  SELECT mapped_to INTO pid FROM import_identities WHERE id = wid;
  INSERT INTO org_import_people VALUES (iid, login_, pid, wid, 'unmapped') RETURNING * INTO p;
  RETURN p;
END $$;

-- Members, matched by their identity provider's subject when the export
-- is from elsewhere.
CREATE FUNCTION hagane_org_import_members(iid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; pid uuid; rid uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    pid := NULL;
    IF NOT i.same THEN
      SELECT e.principal_id INTO pid FROM jsonb_array_elements(hagane_org_import_arr(x->'identities')) d
        JOIN identity_providers ip ON ip.enterprise_id = i.enterprise_id AND ip.slug = d->>'provider'
        JOIN external_identities e ON e.provider_id = ip.id AND e.subject = d->>'subject'
        JOIN principals p ON p.id = e.principal_id AND p.purged_at IS NULL LIMIT 1;
      IF pid IS NOT NULL THEN
        INSERT INTO org_import_people VALUES (iid, x->>'login', pid, NULL, 'identity') ON CONFLICT DO NOTHING;
      END IF;
    END IF;
    pid := (hagane_org_import_person(iid, x->>'login')).principal_id;
    IF pid IS NOT NULL AND NOT coalesce((x->>'outside')::boolean, false) AND NOT coalesce((x->>'gone')::boolean, false) THEN
      rid := hagane_org_import_role(iid, 'org', x->>'role');
      IF rid IS NOT NULL THEN
        INSERT INTO org_members (org_id, principal_id, role_id) VALUES (i.org_id, pid, rid) ON CONFLICT DO NOTHING;
      END IF;
    END IF;
  END LOOP;
END $$;

CREATE FUNCTION hagane_org_import_who(iid uuid, login_ text) RETURNS uuid
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN login_ IS NULL THEN NULL ELSE (hagane_org_import_person(iid, login_)).principal_id END
$$;

-- The import identity for one who did something: theirs at another forge,
-- when the record came from one, or their login's at the export's Hagane
-- when they aren't anyone here.
CREATE FUNCTION hagane_org_import_was(iid uuid, login_ text, was jsonb) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; p org_import_people; wid uuid;
BEGIN
  IF was IS NOT NULL AND coalesce(was->>'host', '') <> '' THEN
    SELECT * INTO i FROM org_imports WHERE id = iid;
    INSERT INTO import_identities AS t (enterprise_id, host, source_id, login, url, created_at, updated_at)
    VALUES (i.enterprise_id, was->>'host', coalesce(was->>'id', was->>'login'), was->>'login', coalesce(was->>'url', ''), now(), now())
    ON CONFLICT (enterprise_id, host, source_id) DO UPDATE SET updated_at = t.updated_at
    RETURNING id INTO wid;
    RETURN wid;
  END IF;
  IF login_ IS NULL THEN RETURN NULL; END IF;
  p := hagane_org_import_person(iid, login_);
  IF p.principal_id IS NOT NULL THEN RETURN NULL; END IF;
  RETURN p.identity_id;
END $$;

-- Someone a record must have: who it says, or else whoever brought the
-- import in, counted.
CREATE FUNCTION hagane_org_import_must(iid uuid, login_ text) RETURNS uuid
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(hagane_org_import_who(iid, login_), (SELECT requested_by FROM org_imports WHERE id = iid))
$$;

-- A role by level and name: built in, or the enterprise's, made from the
-- export's roles.jsonl when it isn't here.
CREATE FUNCTION hagane_org_import_role(iid uuid, level_ text, name_ text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT r.id FROM roles r JOIN org_imports i ON i.id = iid
  WHERE r.level = level_ AND r.name = name_ AND (r.enterprise_id IS NULL OR r.enterprise_id = i.enterprise_id)
  ORDER BY r.enterprise_id NULLS FIRST LIMIT 1
$$;

CREATE FUNCTION hagane_org_import_roles(iid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; rid uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v WHERE NOT coalesce((v->>'builtin')::boolean, false) LOOP
    IF hagane_org_import_role(iid, x->>'level', x->>'name') IS NULL THEN
      INSERT INTO roles (enterprise_id, level, name, description) VALUES (i.enterprise_id, x->>'level', x->>'name', coalesce(x->>'description', ''))
      RETURNING id INTO rid;
      INSERT INTO role_permissions (role_id, permission) SELECT rid, p FROM jsonb_array_elements_text(hagane_org_import_arr(x->'permissions')) p
        WHERE p IN (SELECT permission FROM role_permissions) ON CONFLICT DO NOTHING;
    END IF;
  END LOOP;
END $$;

-- Ids the export links by.
CREATE FUNCTION hagane_org_import_id(iid uuid, kind_ text, old_ text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT new FROM org_import_ids WHERE import_id = iid AND kind = kind_ AND old = old_
$$;

CREATE FUNCTION hagane_org_import_new(iid uuid, kind_ text, old_ text) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n uuid := gen_random_uuid();
BEGIN
  IF old_ IS NULL THEN RETURN n; END IF;
  INSERT INTO org_import_ids VALUES (iid, kind_, old_, n) ON CONFLICT (import_id, kind, old) DO UPDATE SET new = excluded.new;
  RETURN n;
END $$;

CREATE FUNCTION hagane_org_import_issue(rid uuid, number_ bigint) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id FROM issues WHERE repo_id = rid AND number = number_
$$;

-- --- The org ---

CREATE FUNCTION hagane_org_import_org(iid uuid, j jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; s jsonb := j->'settings'; x jsonb; tid uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  UPDATE orgs SET name = coalesce(j->>'name', name), email_content = coalesce(s->>'email_content', email_content),
    token_max_lifetime_days = (s->>'token_max_lifetime_days')::int,
    token_allowed_scopes = coalesce((SELECT array_agg(v) FROM jsonb_array_elements_text(hagane_org_import_arr(s->'token_allowed_scopes')) v), token_allowed_scopes),
    token_policy_workloads = coalesce((s->>'token_policy_workloads')::boolean, token_policy_workloads),
    token_require_approval = coalesce((s->>'token_require_approval')::boolean, token_require_approval),
    chat_enabled = coalesce((s->>'chat_enabled')::boolean, chat_enabled),
    chat_outside_direct = coalesce((s->>'chat_outside_direct')::boolean, chat_outside_direct),
    chat_retention_channel_days = (s->>'chat_retention_channel_days')::int,
    chat_retention_thread_days = (s->>'chat_retention_thread_days')::int
  WHERE id = i.org_id;
  -- The allowlist's entries, but not turned on: turning it on from an
  -- archive could shut out whoever is bringing it in. An owner turns it on.
  INSERT INTO ip_allowlist_entries (enterprise_id, org_id, cidr, description, created_at)
  SELECT i.enterprise_id, i.org_id, (e->>'cidr')::cidr, coalesce(e->>'description', ''), (e->>'created_at')::timestamptz
  FROM jsonb_array_elements(hagane_org_import_arr(j->'ip_allowlist')) e ON CONFLICT DO NOTHING;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(j->'issue_types')) v LOOP
    INSERT INTO issue_types (org_id, name, description, color, position, archived_at, created_at, updated_at)
    VALUES (i.org_id, x->>'name', coalesce(x->>'description', ''), x->>'color', (x->>'position')::int, (x->>'archived_at')::timestamptz, now(), now())
    ON CONFLICT DO NOTHING;
  END LOOP;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(j->'issue_fields')) v LOOP
    INSERT INTO issue_fields (org_id, name, description, kind, options, type_ids, position, archived_at, created_at, updated_at)
    VALUES (i.org_id, x->>'name', coalesce(x->>'description', ''), x->>'kind', hagane_org_import_arr(x->'options'),
      (SELECT coalesce(array_agg(t.id), '{}') FROM issue_types t WHERE t.org_id = i.org_id AND t.name IN (SELECT jsonb_array_elements_text(hagane_org_import_arr(x->'types')))),
      (x->>'position')::int, (x->>'archived_at')::timestamptz, now(), now())
    ON CONFLICT DO NOTHING;
  END LOOP;
END $$;

CREATE FUNCTION hagane_org_import_teams(iid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; m jsonb; tid uuid; pid uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    INSERT INTO teams (enterprise_id, org_id, slug, name, description, created_at, updated_at)
    VALUES (i.enterprise_id, i.org_id, x->>'slug', x->>'name', coalesce(x->>'description', ''), (x->>'created_at')::timestamptz, (x->>'created_at')::timestamptz)
    RETURNING id INTO tid;
    FOR m IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(x->'members')) v LOOP
      pid := hagane_org_import_who(iid, m->>'login');
      IF pid IS NOT NULL THEN
        INSERT INTO team_members (team_id, principal_id, role) VALUES (tid, pid, coalesce(m->>'role', 'member')) ON CONFLICT DO NOTHING;
      END IF;
    END LOOP;
  END LOOP;
  -- Parents once every team is here; the repos' grants come with the repos.
  UPDATE teams t SET parent_id = p.id
  FROM jsonb_array_elements(hagane_org_import_arr(recs)) v JOIN teams p ON p.org_id = i.org_id AND p.slug = v->>'parent' AND p.deleted_at IS NULL
  WHERE t.org_id = i.org_id AND t.slug = v->>'slug' AND t.deleted_at IS NULL;
  INSERT INTO org_import_pending (import_id, kind, j) SELECT iid, 'team_repos', v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v
  WHERE jsonb_array_length(hagane_org_import_arr(v->'repos')) > 0;
END $$;

-- --- A repo ---

-- The repo, made closed, as an import's are; or the one made before.
CREATE FUNCTION hagane_org_import_repo(iid uuid, j jsonb) RETURNS TABLE (repo_id uuid, gitdb_id bigint, git_done boolean, gitdb_org text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; rid uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  SELECT r.repo_id INTO rid FROM org_import_repos r WHERE r.import_id = iid AND r.name = j->>'name';
  IF rid IS NULL THEN
    rid := gen_random_uuid();
    INSERT INTO repos (id, enterprise_id, org_id, name, description, visibility, default_branch, object_format, topics, properties,
      is_template, created_at, updated_at, importing)
    VALUES (rid, i.enterprise_id, i.org_id, j->>'name', coalesce(j->>'description', ''), j->>'visibility', j->>'default_branch',
      coalesce(j->>'object_format', 'sha1'), coalesce((SELECT array_agg(t) FROM jsonb_array_elements_text(hagane_org_import_arr(j->'topics')) t), '{}'),
      coalesce(j->'properties', '{}'), coalesce((j->>'template')::boolean, false), (j->>'created_at')::timestamptz, (j->>'created_at')::timestamptz, true);
    INSERT INTO org_import_repos (import_id, name, repo_id) VALUES (iid, j->>'name', rid);
  END IF;
  RETURN QUERY SELECT r.repo_id, r.gitdb_id, r.git_done, (SELECT o.gitdb_org FROM orgs o WHERE o.id = i.org_id)
  FROM org_import_repos r WHERE r.import_id = iid AND r.name = j->>'name';
END $$;

CREATE FUNCTION hagane_org_import_made(iid uuid, rid uuid, gid bigint) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE repos SET gitdb_id = gid WHERE id = rid AND importing AND gitdb_id IS NULL;
  UPDATE org_import_repos SET gitdb_id = gid WHERE import_id = iid AND repo_id = rid;
END $$;

CREATE FUNCTION hagane_org_import_git(iid uuid, rid uuid, gen bigint) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_import_repos SET git_done = true, generation = gen WHERE import_id = iid AND repo_id = rid;
END $$;

-- The repo's own settings, once its records are in: who it's granted to.
CREATE FUNCTION hagane_org_import_grants(iid uuid, rid uuid, j jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE g jsonb; pid uuid; rl uuid;
BEGIN
  PERFORM hagane_worker_only();
  FOR g IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(j->'grants')) v LOOP
    pid := hagane_org_import_who(iid, g->>'login');
    rl := hagane_org_import_role(iid, 'repo', g->>'role');
    IF pid IS NOT NULL AND rl IS NOT NULL THEN
      INSERT INTO repo_grants (repo_id, principal_id, role_id) VALUES (rid, pid, rl) ON CONFLICT DO NOTHING;
    END IF;
  END LOOP;
  INSERT INTO issue_numbers (repo_id, last) VALUES (rid, coalesce((j->>'last_number')::bigint, 0))
  ON CONFLICT (repo_id) DO UPDATE SET last = greatest(issue_numbers.last, excluded.last);
  UPDATE repos SET archived = coalesce((j->>'archived')::boolean, false) WHERE id = rid;
END $$;

CREATE FUNCTION hagane_org_import_labels(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO labels (repo_id, name, color, description, exclusive, archived_at, created_at, updated_at)
  SELECT rid, x->>'name', x->>'color', coalesce(x->>'description', ''), coalesce((x->>'exclusive')::boolean, false),
    (x->>'archived_at')::timestamptz, (x->>'created_at')::timestamptz, (x->>'created_at')::timestamptz
  FROM jsonb_array_elements(recs) x ON CONFLICT DO NOTHING;
END $$;

CREATE FUNCTION hagane_org_import_milestones(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO milestones (repo_id, title, description, due_on, state, closed_at, created_at, updated_at)
  SELECT rid, x->>'title', coalesce(x->>'description', ''), (x->>'due_on')::date, coalesce(x->>'state', 'open'),
    (x->>'closed_at')::timestamptz, (x->>'created_at')::timestamptz, (x->>'created_at')::timestamptz
  FROM jsonb_array_elements(recs) x ON CONFLICT DO NOTHING;
END $$;

CREATE FUNCTION hagane_org_import_issues(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; p jsonb; id_ uuid; oid uuid; a text; pid uuid; q jsonb;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    id_ := gen_random_uuid();
    INSERT INTO issues (id, repo_id, number, kind, title, body, state, state_reason, author_id, on_behalf_of, import_author_id,
      milestone_id, locked_at, lock_reason, created_at, updated_at, closed_at, closed_by, import_closed_by, confidential, imported_at,
      type_id, sub_issue_rank)
    VALUES (id_, rid, (x->>'number')::bigint, x->>'kind', x->>'title', coalesce(x->>'body', ''), x->>'state', x->>'state_reason',
      hagane_org_import_who(iid, x->>'author'), hagane_org_import_who(iid, x->>'on_behalf_of'),
      hagane_org_import_was(iid, x->>'author', x->'author_was'),
      (SELECT m.id FROM milestones m WHERE m.repo_id = rid AND m.title = x->>'milestone'),
      (x->>'locked_at')::timestamptz, x->>'lock_reason',
      (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz, (x->>'closed_at')::timestamptz,
      hagane_org_import_who(iid, x->>'closed_by'), hagane_org_import_was(iid, x->>'closed_by', x->'closed_by_was'),
      coalesce((x->>'confidential')::boolean, false), (x->>'imported_at')::timestamptz,
      (SELECT t.id FROM issue_types t WHERE t.org_id = i.org_id AND t.name = x->>'type'), (x->>'sub_issue_rank')::double precision);
    INSERT INTO issue_labels (issue_id, label_id)
    SELECT id_, l.id FROM labels l WHERE l.repo_id = rid AND l.name IN (SELECT jsonb_array_elements_text(hagane_org_import_arr(x->'labels')));
    FOR a IN SELECT jsonb_array_elements_text(hagane_org_import_arr(x->'assignees')) LOOP
      pid := hagane_org_import_who(iid, a);
      IF pid IS NOT NULL THEN
        INSERT INTO issue_assignees (issue_id, principal_id) VALUES (id_, pid) ON CONFLICT DO NOTHING;
      ELSIF hagane_org_import_was(iid, a, NULL) IS NOT NULL THEN
        INSERT INTO import_assignees (issue_id, identity_id) VALUES (id_, hagane_org_import_was(iid, a, NULL)) ON CONFLICT DO NOTHING;
      END IF;
    END LOOP;
    INSERT INTO issue_field_values (issue_id, field_id, repo_id, text_value, number_value, date_value, option_id, updated_at)
    SELECT id_, f.id, rid, v.value->>'text', (v.value->>'number')::numeric, (v.value->>'date')::date,
      (SELECT (o->>'id')::uuid FROM jsonb_array_elements(f.options) o WHERE o->>'name' = v.value->>'option'), (x->>'updated_at')::timestamptz
    FROM jsonb_each(coalesce(x->'fields', '{}')) v JOIN issue_fields f ON f.org_id = i.org_id AND f.name = v.key;
    p := x->'pull';
    IF p IS NOT NULL THEN
      INSERT INTO pulls (issue_id, repo_id, head_ref, base_ref, head_sha, base_sha, draft, merged_at, merged_by, import_merged_by,
        merge_commit_sha, merge_method, cross_repo, imported, import_head_repo)
      VALUES (id_, rid, p->>'head_ref', p->>'base_ref', p->>'head_sha', p->>'base_sha', coalesce((p->>'draft')::boolean, false),
        (p->>'merged_at')::timestamptz, hagane_org_import_who(iid, p->>'merged_by'), hagane_org_import_was(iid, p->>'merged_by', p->'merged_by_was'),
        p->>'merge_commit_sha', p->>'merge_method', coalesce((p->>'cross_repo')::boolean, false),
        true, CASE WHEN coalesce((p->>'cross_repo')::boolean, false) THEN coalesce(p->>'head_repo', '') ELSE '' END);
      FOR q IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(p->'review_requests')) v LOOP
        pid := hagane_org_import_who(iid, q->>'login');
        IF pid IS NOT NULL THEN
          INSERT INTO pull_review_requests (issue_id, principal_id, requested_by, at)
          VALUES (id_, pid, hagane_org_import_who(iid, q->>'by'), (q->>'at')::timestamptz) ON CONFLICT DO NOTHING;
        END IF;
      END LOOP;
      INSERT INTO pull_review_team_requests (issue_id, team_id, requested_by, at)
      SELECT id_, t.id, hagane_org_import_who(iid, tq->>'by'), (tq->>'at')::timestamptz
      FROM jsonb_array_elements(hagane_org_import_arr(p->'team_review_requests')) tq JOIN teams t ON t.org_id = i.org_id AND t.slug = tq->>'team' AND t.deleted_at IS NULL
      ON CONFLICT DO NOTHING;
    END IF;
    IF jsonb_array_length(hagane_org_import_arr(x->'links')) > 0 THEN
      INSERT INTO org_import_pending (import_id, kind, j) VALUES (iid, 'links', jsonb_build_object('issue', id_, 'links', x->'links'));
    END IF;
  END LOOP;
  -- Parents within the repo, now that each issue is here.
  UPDATE issues c SET parent_id = pi.id
  FROM jsonb_array_elements(hagane_org_import_arr(recs)) v JOIN issues pi ON pi.repo_id = rid AND pi.number = (v->>'parent')::bigint
  WHERE c.repo_id = rid AND c.number = (v->>'number')::bigint AND v ? 'parent';
END $$;

CREATE FUNCTION hagane_org_import_comments(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    INSERT INTO issue_comments (id, issue_id, repo_id, author_id, on_behalf_of, import_author_id, body, confidential, created_at, updated_at, edited_at)
    VALUES (hagane_org_import_new(iid, 'comment', x->>'id'), hagane_org_import_issue(rid, (x->>'issue')::bigint), rid,
      hagane_org_import_who(iid, x->>'author'), hagane_org_import_who(iid, x->>'on_behalf_of'), hagane_org_import_was(iid, x->>'author', x->'author_was'),
      x->>'body', coalesce((x->>'confidential')::boolean, false), (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz,
      (x->>'edited_at')::timestamptz);
  END LOOP;
END $$;

CREATE FUNCTION hagane_org_import_events(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    INSERT INTO issue_events (issue_id, repo_id, kind, data, actor_id, on_behalf_of, import_actor_id, at)
    VALUES (hagane_org_import_issue(rid, (x->>'issue')::bigint), rid, x->>'kind', coalesce(x->'data', '{}'),
      hagane_org_import_who(iid, x->>'actor'), hagane_org_import_who(iid, x->>'on_behalf_of'),
      hagane_org_import_was(iid, x->>'actor', x->'actor_was'), (x->>'at')::timestamptz);
  END LOOP;
END $$;

-- References: those to the org's other repos wait until those are here.
CREATE FUNCTION hagane_org_import_refs(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO org_import_pending (import_id, kind, j)
  SELECT iid, 'refs', x || jsonb_build_object('source', hagane_org_import_issue(rid, (x->>'issue')::bigint),
    'comment', hagane_org_import_id(iid, 'comment', x->>'comment'), 'review', hagane_org_import_id(iid, 'review', x->>'review'),
    'review_comment', hagane_org_import_id(iid, 'review_comment', x->>'review_comment'))
  FROM jsonb_array_elements(recs) x;
END $$;

CREATE FUNCTION hagane_org_import_reactions(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; pid uuid; wid uuid;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    pid := hagane_org_import_who(iid, x->>'by');
    wid := CASE WHEN pid IS NULL THEN hagane_org_import_was(iid, x->>'by', x->'by_was') END;
    CONTINUE WHEN pid IS NULL AND wid IS NULL;
    INSERT INTO reactions (repo_id, issue_id, comment_id, principal_id, import_identity_id, content, created_at)
    VALUES (rid, hagane_org_import_issue(rid, (x->>'issue')::bigint), hagane_org_import_id(iid, 'comment', x->>'comment'),
      pid, wid, x->>'content', (x->>'at')::timestamptz)
    ON CONFLICT DO NOTHING;
  END LOOP;
END $$;

CREATE FUNCTION hagane_org_import_reviews(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    INSERT INTO pull_reviews (id, issue_id, repo_id, author_id, on_behalf_of, import_author_id, state, body, commit_sha, submitted_at,
      dismissed_at, dismissed_by, import_dismissed_by, dismiss_message, imported)
    VALUES (hagane_org_import_new(iid, 'review', x->>'id'), hagane_org_import_issue(rid, (x->>'pull')::bigint), rid,
      hagane_org_import_who(iid, x->>'author'), hagane_org_import_who(iid, x->>'on_behalf_of'), hagane_org_import_was(iid, x->>'author', x->'author_was'),
      x->>'state', coalesce(x->>'body', ''), coalesce(x->>'commit_sha', ''), (x->>'submitted_at')::timestamptz,
      (x->>'dismissed_at')::timestamptz, hagane_org_import_who(iid, x->>'dismissed_by'),
      hagane_org_import_was(iid, x->>'dismissed_by', x->'dismissed_by_was'), coalesce(x->>'dismiss_message', ''), true);
  END LOOP;
END $$;

CREATE FUNCTION hagane_org_import_review_comments(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    INSERT INTO pull_review_comments (id, issue_id, repo_id, review_id, in_reply_to, author_id, on_behalf_of, import_author_id, path, line,
      start_line, side, commit_sha, diff_hunk, body, created_at, updated_at, edited_at, resolved_at, resolved_by, import_resolved_by,
      applied_sha, applied_by, pending)
    VALUES (hagane_org_import_new(iid, 'review_comment', x->>'id'), hagane_org_import_issue(rid, (x->>'pull')::bigint), rid,
      hagane_org_import_id(iid, 'review', x->>'review'), hagane_org_import_id(iid, 'review_comment', x->>'in_reply_to'),
      hagane_org_import_who(iid, x->>'author'), hagane_org_import_who(iid, x->>'on_behalf_of'), hagane_org_import_was(iid, x->>'author', x->'author_was'),
      x->>'path', (x->>'line')::int, (x->>'start_line')::int, x->>'side', x->>'commit_sha', coalesce(x->>'diff_hunk', ''), x->>'body',
      (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz, (x->>'edited_at')::timestamptz,
      (x->>'resolved_at')::timestamptz, hagane_org_import_who(iid, x->>'resolved_by'), hagane_org_import_was(iid, x->>'resolved_by', x->'resolved_by_was'),
      coalesce(x->>'applied_sha', ''), hagane_org_import_who(iid, x->>'applied_by'), false);
  END LOOP;
END $$;

CREATE FUNCTION hagane_org_import_releases(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO releases (repo_id, tag, target, title, body, draft, prerelease, latest, commit_sha, author_id, created_at, updated_at, published_at)
  SELECT rid, x->>'tag', coalesce(x->>'target', ''), coalesce(x->>'title', ''), coalesce(x->>'body', ''), coalesce((x->>'draft')::boolean, false),
    coalesce((x->>'prerelease')::boolean, false), coalesce((x->>'latest')::boolean, false), x->>'commit_sha',
    hagane_org_import_must(iid, x->>'author'), (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz, (x->>'published_at')::timestamptz
  FROM jsonb_array_elements(recs) x;
END $$;

-- Files: each record with blob_key, where the worker put its bytes.
CREATE FUNCTION hagane_org_import_assets(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO release_assets (release_id, repo_id, uploader_id, name, size, sha256, blob_key, created_at)
  SELECT r.id, rid, hagane_org_import_must(iid, x->>'uploader'), x->>'name', (x->>'size')::bigint, x->>'sha256', x->>'blob_key',
    (x->>'created_at')::timestamptz
  FROM jsonb_array_elements(recs) x JOIN releases r ON r.repo_id = rid AND r.tag = x->>'release'
  WHERE x ? 'blob_key';
END $$;

CREATE FUNCTION hagane_org_import_attachments(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; aid uuid;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v WHERE v ? 'blob_key' LOOP
    aid := hagane_org_import_new(iid, 'attachment', x->>'id');
    INSERT INTO attachments (id, repo_id, uploader_id, name, content_type, size, blob_key, created_at)
    VALUES (aid, rid, hagane_org_import_must(iid, x->>'uploader'), x->>'name', x->>'content_type', (x->>'size')::bigint, x->>'blob_key',
      (x->>'created_at')::timestamptz);
    INSERT INTO attachment_links (attachment_id, issue_id, comment_id, review_id, line_id)
    SELECT aid, hagane_org_import_issue(rid, (l->>'issue')::bigint), hagane_org_import_id(iid, 'comment', l->>'comment'),
      hagane_org_import_id(iid, 'review', l->>'review'), hagane_org_import_id(iid, 'review_comment', l->>'review_comment')
    FROM jsonb_array_elements(hagane_org_import_arr(x->'links')) l;
  END LOOP;
END $$;

-- LFS: an object the enterprise has already is linked, not stored twice.
CREATE FUNCTION hagane_org_import_lfs(iid uuid, rid uuid, recs jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; obj uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v WHERE v ? 'blob_key' LOOP
    INSERT INTO lfs_objects (enterprise_id, oid, size, blob_key, created_at)
    VALUES (i.enterprise_id, x->>'oid', (x->>'size')::bigint, x->>'blob_key', (x->>'created_at')::timestamptz)
    ON CONFLICT DO NOTHING;
    SELECT o.id INTO obj FROM lfs_objects o WHERE o.enterprise_id = i.enterprise_id AND o.oid = x->>'oid';
    INSERT INTO lfs_links (repo_id, object_id, pull_number, inherited, added_by, created_at)
    VALUES (rid, obj, (x->>'pull')::bigint, coalesce((x->>'inherited')::boolean, false), hagane_org_import_who(iid, x->>'added_by'),
      (x->>'created_at')::timestamptz)
    ON CONFLICT DO NOTHING;
  END LOOP;
END $$;

-- Whether a file's bytes are needed: an LFS object the enterprise has is not.
CREATE FUNCTION hagane_org_import_has_lfs(iid uuid, oid_ text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM lfs_objects o JOIN org_imports i ON i.enterprise_id = o.enterprise_id WHERE i.id = iid AND o.oid = oid_)
$$;

-- --- Settings: the org's (rid NULL) and each repo's ---

-- What a writer leaves out, as the worker adds it to left_out.
CREATE FUNCTION hagane_org_import_left(kind_ text, n bigint, why text) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN n > 0 THEN jsonb_build_object(kind_, jsonb_build_object('count', n, 'why', why)) ELSE '{}'::jsonb END
$$;

-- A JSON array of strings as text[], in order; JSON null as none.
CREATE FUNCTION hagane_org_import_texts(j jsonb) RETURNS text[]
LANGUAGE sql IMMUTABLE AS $$
  SELECT coalesce(array_agg(v ORDER BY o), '{}') FROM jsonb_array_elements_text(hagane_org_import_arr(j)) WITH ORDINALITY AS t(v, o)
$$;

-- Every id in j given a new one, recorded as kind_'s: a project's options,
-- whose ids its values and views name.
CREATE FUNCTION hagane_org_import_fresh(iid uuid, kind_ text, j jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t text; u text;
BEGIN
  IF j IS NULL THEN RETURN NULL; END IF;
  t := j::text;
  FOR u IN SELECT DISTINCT m[1] FROM regexp_matches(t, '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})', 'g') m LOOP
    t := replace(t, u, hagane_org_import_new(iid, kind_, u)::text);
  END LOOP;
  RETURN t::jsonb;
END $$;

-- The ids in j of kinds as they are here; others as they were.
CREATE FUNCTION hagane_org_import_map(iid uuid, kinds text[], j jsonb) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE t text; r record;
BEGIN
  IF j IS NULL THEN RETURN NULL; END IF;
  t := j::text;
  FOR r IN SELECT DISTINCT m[1] AS old, x.new FROM regexp_matches(t, '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})', 'g') m
      JOIN org_import_ids x ON x.import_id = iid AND x.kind = ANY(kinds) AND x.old = m[1] LOOP
    t := replace(t, r.old, r.new::text);
  END LOOP;
  RETURN t::jsonb;
END $$;

-- The org's avatar, as its bytes came.
CREATE FUNCTION hagane_org_import_avatar(iid uuid, img bytea) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO avatars (org_id, enterprise_id, hash, image)
  SELECT i.org_id, i.enterprise_id, encode(sha256(img), 'hex'), img FROM org_imports i WHERE i.id = iid
  ON CONFLICT (org_id) DO UPDATE SET hash = excluded.hash, image = excluded.image, updated_at = now();
END $$;

CREATE FUNCTION hagane_org_import_variables(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO actions_variables (enterprise_id, org_id, repo_id, name, value, created_at, updated_at, updated_by)
  SELECT i.enterprise_id, i.org_id, rid, x->>'name', coalesce(x->>'value', ''), (x->>'created_at')::timestamptz,
    (x->>'updated_at')::timestamptz, hagane_org_import_who(iid, x->>'updated_by')
  FROM org_imports i, jsonb_array_elements(hagane_org_import_arr(recs)) x WHERE i.id = iid
  ON CONFLICT DO NOTHING;
  RETURN '{}';
END $$;

-- Webhooks: no secret leaves its Hagane, so one that had one comes over
-- inactive, with none that opens, until an owner gives it a new one.
CREATE FUNCTION hagane_org_import_webhooks(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; had boolean; n bigint := 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    had := coalesce((x->>'has_secret')::boolean, false);
    INSERT INTO webhooks (enterprise_id, org_id, repo_id, url, secret, events, active, format, confidential, created_by, created_at, updated_at)
    VALUES (i.enterprise_id, CASE WHEN rid IS NULL THEN i.org_id END, rid, x->>'url', 'hgs1:', hagane_org_import_texts(x->'events'),
      coalesce((x->>'active')::boolean, true) AND NOT had, coalesce(x->>'format', 'hagane'), coalesce((x->>'confidential')::boolean, false),
      hagane_org_import_who(iid, x->>'created_by'), (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz);
    IF had THEN n := n + 1; END IF;
  END LOOP;
  RETURN hagane_org_import_left('webhooks', n, 'a webhook''s secret never leaves Hagane: it came over inactive; give it a new secret, then turn it on');
END $$;

CREATE FUNCTION hagane_org_import_rulesets(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    INSERT INTO rulesets (enterprise_id, org_id, repo_id, name, target, enforcement, ref_include, ref_exclude, repo_include, repo_exclude,
      prop_include, prop_exclude, rules, bypass, created_by, created_at, updated_at)
    VALUES (i.enterprise_id, CASE WHEN rid IS NULL THEN i.org_id END, rid, x->>'name', x->>'target', x->>'enforcement',
      hagane_org_import_texts(x->'ref_include'), hagane_org_import_texts(x->'ref_exclude'),
      hagane_org_import_texts(x->'repo_include'), hagane_org_import_texts(x->'repo_exclude'),
      hagane_org_import_arr(x->'property_include'), hagane_org_import_arr(x->'property_exclude'),
      hagane_org_import_arr(x->'rules'), hagane_org_import_arr(x->'bypass'),
      hagane_org_import_who(iid, x->>'created_by'), (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz);
  END LOOP;
  RETURN '{}';
END $$;

-- A repo's environments, with their reviewers and variables. Their
-- secrets are named only, and counted.
CREATE FUNCTION hagane_org_import_environments(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; eid uuid; n bigint := 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    INSERT INTO environments (enterprise_id, repo_id, name, prevent_self_review, ref_patterns, created_at, updated_at, updated_by)
    VALUES (i.enterprise_id, rid, x->>'name', coalesce((x->>'prevent_self_review')::boolean, false), hagane_org_import_texts(x->'ref_patterns'),
      (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz, hagane_org_import_who(iid, x->>'updated_by'))
    RETURNING id INTO eid;
    INSERT INTO environment_reviewers (environment_id, principal_id, team_id)
    SELECT eid, p, t FROM (
      SELECT hagane_org_import_who(iid, v->>'login') AS p,
        (SELECT tm.id FROM teams tm WHERE tm.org_id = i.org_id AND tm.slug = v->>'team' AND tm.deleted_at IS NULL) AS t
      FROM jsonb_array_elements(hagane_org_import_arr(x->'reviewers')) v) r
    WHERE num_nonnulls(p, t) = 1 ON CONFLICT DO NOTHING;
    INSERT INTO environment_inputs (environment_id, kind, name, value, created_at, updated_at, updated_by)
    SELECT eid, 'variable', v->>'name', coalesce(v->>'value', ''), (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz,
      hagane_org_import_who(iid, x->>'updated_by')
    FROM jsonb_array_elements(hagane_org_import_arr(x->'variables')) v;
    n := n + jsonb_array_length(hagane_org_import_arr(x->'secrets'));
  END LOOP;
  RETURN hagane_org_import_left('secrets', n, 'a secret''s value never leaves Hagane; set it again');
END $$;

-- Commit statuses and check runs, in the order they were made.
CREATE FUNCTION hagane_org_import_statuses(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) WITH ORDINALITY AS t(v, o) ORDER BY o LOOP
    INSERT INTO commit_statuses (repo_id, sha, context, state, description, target_url, creator_id, on_behalf_of, created_at)
    VALUES (rid, x->>'sha', x->>'context', x->>'state', coalesce(x->>'description', ''), coalesce(x->>'target_url', ''),
      hagane_org_import_who(iid, x->>'creator'), hagane_org_import_who(iid, x->>'on_behalf_of'), (x->>'created_at')::timestamptz);
  END LOOP;
  RETURN '{}';
END $$;

CREATE FUNCTION hagane_org_import_checks(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) WITH ORDINALITY AS t(v, o) ORDER BY o LOOP
    INSERT INTO check_runs (repo_id, head_sha, name, status, conclusion, title, summary, text, details_url, external_id, started_at,
      completed_at, creator_id, on_behalf_of, created_at, updated_at)
    VALUES (rid, x->>'head_sha', x->>'name', x->>'status', coalesce(x->>'conclusion', ''), coalesce(x->>'title', ''),
      coalesce(x->>'summary', ''), coalesce(x->>'text', ''), coalesce(x->>'details_url', ''), coalesce(x->>'external_id', ''),
      (x->>'started_at')::timestamptz, (x->>'completed_at')::timestamptz, hagane_org_import_who(iid, x->>'creator'),
      hagane_org_import_who(iid, x->>'on_behalf_of'), (x->>'created_at')::timestamptz,
      coalesce((x->>'completed_at')::timestamptz, (x->>'started_at')::timestamptz, (x->>'created_at')::timestamptz));
  END LOOP;
  RETURN '{}';
END $$;

-- Workflows turned off. Schedules are the default branch's, read from its
-- workflow files at its tip on the next push to it, which this can't know.
CREATE FUNCTION hagane_org_import_workflows(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO workflow_settings (repo_id, workflow, disabled_at, disabled_by)
  SELECT rid, x->>'workflow', (x->>'disabled_at')::timestamptz, hagane_org_import_who(iid, x->>'disabled_by')
  FROM jsonb_array_elements(hagane_org_import_arr(recs)) x WHERE x ? 'disabled_at'
  ON CONFLICT DO NOTHING;
  SELECT coalesce(sum(jsonb_array_length(hagane_org_import_arr(x->'schedules'))), 0) INTO n FROM jsonb_array_elements(hagane_org_import_arr(recs)) x;
  RETURN hagane_org_import_left('schedules', n, 'a schedule is read from the default branch''s workflows when it is next pushed to');
END $$;

CREATE FUNCTION hagane_org_import_trusted(iid uuid, rid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO actions_trust (repo_id, principal_id, granted_by, created_at)
  SELECT rid, p, hagane_org_import_who(iid, x->>'by'), (x->>'at')::timestamptz
  FROM jsonb_array_elements(hagane_org_import_arr(recs)) x, hagane_org_import_who(iid, x->>'login') p
  WHERE p IS NOT NULL ON CONFLICT DO NOTHING;
  RETURN '{}';
END $$;

-- --- Projects ---

-- A project, numbered as it was, with its fields (each option given a new
-- id), people, teams and repos; its workflows wait for its items, which
-- would otherwise set their values (hagane_org_import_project_workflows).
CREATE FUNCTION hagane_org_import_project(iid uuid, j jsonb) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; pid uuid; f jsonb; c jsonb; at_ timestamptz := (j->>'created_at')::timestamptz; p uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  pid := hagane_org_import_new(iid, 'project', j->>'number');
  INSERT INTO projects (id, org_id, number, title, short_description, public, base_role, closed_at, creator_id, created_at, updated_at)
  VALUES (pid, i.org_id, (j->>'number')::bigint, j->>'title', coalesce(j->>'short_description', ''), coalesce((j->>'public')::boolean, false),
    coalesce(j->>'base_role', 'read'), (j->>'closed_at')::timestamptz, hagane_org_import_who(iid, j->>'creator'), at_,
    (j->>'updated_at')::timestamptz);
  -- Its number as it was, which the insert's trigger gave the next of.
  UPDATE projects SET number = (j->>'number')::bigint WHERE id = pid;
  UPDATE project_numbers SET last = greatest(last, (j->>'number')::bigint) WHERE org_id = i.org_id;
  -- What a new project starts with, in place of the export's.
  DELETE FROM project_views WHERE project_id = pid;
  DELETE FROM project_workflows WHERE project_id = pid;
  DELETE FROM project_collaborators WHERE project_id = pid;
  DELETE FROM project_fields WHERE project_id = pid;
  FOR f IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(j->'fields')) v LOOP
    INSERT INTO project_fields (id, project_id, name, kind, options, iteration, position, created_at, updated_at)
    VALUES (hagane_org_import_new(iid, 'project_field', f->>'id'), pid, f->>'name', f->>'kind',
      coalesce(hagane_org_import_fresh(iid, 'project_option', hagane_org_import_arr(f->'options')), '[]'),
      hagane_org_import_fresh(iid, 'project_option', f->'iteration'), coalesce((f->>'position')::int, 0), at_, at_);
  END LOOP;
  FOR c IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(j->'collaborators')) v LOOP
    p := hagane_org_import_who(iid, c->>'login');
    IF p IS NOT NULL THEN
      INSERT INTO project_collaborators (project_id, principal_id, role, created_at) VALUES (pid, p, c->>'role', at_) ON CONFLICT DO NOTHING;
    END IF;
  END LOOP;
  INSERT INTO project_teams (project_id, team_id, role, created_at)
  SELECT pid, t.id, x->>'role', at_ FROM jsonb_array_elements(hagane_org_import_arr(j->'teams')) x
  JOIN teams t ON t.org_id = i.org_id AND t.slug = x->>'team' AND t.deleted_at IS NULL ON CONFLICT DO NOTHING;
  INSERT INTO project_repos (project_id, repo_id, linked_at)
  SELECT pid, r.repo_id, at_ FROM jsonb_array_elements_text(hagane_org_import_arr(j->'repos')) n
  JOIN org_import_repos r ON r.import_id = iid AND r.name = n ON CONFLICT DO NOTHING;
  RETURN pid;
END $$;

-- A project's items, with their values, by the new fields' and options' ids.
CREATE FUNCTION hagane_org_import_project_items(iid uuid, pid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; t uuid; it uuid; n bigint := 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    t := NULL;
    IF x ? 'issue' THEN
      t := hagane_org_import_target(iid, i.manifest->>'org', split_part(x->>'issue', '#', 1), nullif(split_part(x->>'issue', '#', 2), '')::bigint);
      IF t IS NULL THEN
        n := n + 1;
        CONTINUE;
      END IF;
    END IF;
    it := hagane_org_import_new(iid, 'project_item', x->>'id');
    INSERT INTO project_items (id, project_id, issue_id, draft_title, draft_body, rank, archived_at, creator_id, created_at, updated_at)
    VALUES (it, pid, t, CASE WHEN t IS NULL THEN x->>'draft_title' END, CASE WHEN t IS NULL THEN x->>'draft_body' END, (x->>'rank')::numeric,
      (x->>'archived_at')::timestamptz, hagane_org_import_who(iid, x->>'creator'), (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz);
    INSERT INTO project_item_values (item_id, field_id, project_id, text_value, number_value, date_value, option_id, iteration_id, updated_at)
    SELECT it, f, pid, v.value->>'text', (v.value->>'number')::double precision, (v.value->>'date')::date,
      hagane_org_import_id(iid, 'project_option', v.value->>'option'), hagane_org_import_id(iid, 'project_option', v.value->>'iteration'),
      (x->>'updated_at')::timestamptz
    FROM jsonb_each(coalesce(x->'values', '{}')) v, hagane_org_import_id(iid, 'project_field', v.key) f WHERE f IS NOT NULL;
  END LOOP;
  RETURN hagane_org_import_left('project_items', n, 'its issue isn''t in the export');
END $$;

CREATE FUNCTION hagane_org_import_project_views(iid uuid, pid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; vid uuid;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT hagane_org_import_map(iid, ARRAY['project_field', 'project_option', 'project_item'], v)
      FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    INSERT INTO project_views (project_id, number, name, layout, filter, group_by, column_field, columns_field, sort_by, sort_desc, slice_by,
      fields, column_limits, hidden_columns, position, created_at, updated_at)
    VALUES (pid, (x->>'number')::int, x->>'name', x->>'layout', coalesce(x->>'filter', ''), x->>'group_by', x->>'column_field',
      (x->>'columns_field')::uuid, x->>'sort_by', coalesce((x->>'sort_desc')::boolean, false), x->>'slice_by',
      hagane_org_import_texts(x->'fields'), coalesce(x->'column_limits', '{}'), hagane_org_import_texts(x->'hidden_columns'),
      coalesce((x->>'position')::int, 0), (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz)
    RETURNING id INTO vid;
    INSERT INTO project_view_ranks (view_id, item_id, project_id, rank)
    SELECT vid, it.id, pid, (k.value #>> '{}')::numeric FROM jsonb_each(coalesce(x->'ranks', '{}')) k
    JOIN project_items it ON it.project_id = pid AND it.id::text = k.key;
  END LOOP;
  RETURN '{}';
END $$;

-- A project's workflows, once its items are in.
CREATE FUNCTION hagane_org_import_project_workflows(iid uuid, j jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pid uuid := hagane_org_import_id(iid, 'project', j->>'number'); w jsonb;
BEGIN
  PERFORM hagane_worker_only();
  FOR w IN SELECT hagane_org_import_map(iid, ARRAY['project_field', 'project_option'], v)
      FROM jsonb_array_elements(hagane_org_import_arr(j->'workflows')) v LOOP
    INSERT INTO project_workflows (project_id, kind, enabled, field_id, option_id, option_ids, repo_id, filter, terms, updated_at)
    VALUES (pid, w->>'kind', coalesce((w->>'enabled')::boolean, false),
      (SELECT f.id FROM project_fields f WHERE f.project_id = pid AND f.id::text = w->>'field'),
      (w->>'option')::uuid, hagane_org_import_texts(w->'options')::uuid[],
      (SELECT r.repo_id FROM org_import_repos r WHERE r.import_id = iid AND r.name = w->>'repo'),
      coalesce(w->>'filter', ''), hagane_org_import_arr(w->'terms'), (j->>'updated_at')::timestamptz)
    ON CONFLICT DO NOTHING;
  END LOOP;
END $$;

-- --- Chat ---

-- Channels and threads, with their members. A thread is its issue's, here;
-- an agent task's isn't brought in, as its task isn't.
CREATE FUNCTION hagane_org_import_conversations(iid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; x jsonb; cid uuid; rid uuid; tasks bigint := 0; lost bigint := 0;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v LOOP
    IF x->>'kind' = 'task' THEN
      tasks := tasks + 1;
      CONTINUE;
    END IF;
    SELECT r.repo_id INTO rid FROM org_import_repos r WHERE r.import_id = iid AND r.name = x->>'repo';
    IF x->>'kind' = 'thread' THEN
      cid := hagane_org_import_issue(rid, (x->>'issue')::bigint);
      IF cid IS NULL THEN
        lost := lost + 1;
        CONTINUE;
      END IF;
      INSERT INTO org_import_ids VALUES (iid, 'conversation', x->>'id', cid) ON CONFLICT (import_id, kind, old) DO UPDATE SET new = excluded.new;
    ELSIF x->>'kind' = 'channel' THEN
      cid := hagane_org_import_new(iid, 'conversation', x->>'id');
    ELSE
      lost := lost + 1;
      CONTINUE;
    END IF;
    INSERT INTO conversations (id, kind, enterprise_id, org_id, repo_id, issue_id, team_id, name, topic, private, created_at, archived_at, created_by)
    VALUES (cid, x->>'kind', i.enterprise_id, i.org_id, rid, CASE WHEN x->>'kind' = 'thread' THEN cid END,
      (SELECT t.id FROM teams t WHERE t.org_id = i.org_id AND t.slug = x->>'team' AND t.deleted_at IS NULL),
      coalesce(x->>'name', ''), coalesce(x->>'topic', ''), coalesce((x->>'private')::boolean, false), (x->>'created_at')::timestamptz,
      (x->>'archived_at')::timestamptz, hagane_org_import_who(iid, x->>'created_by'));
    INSERT INTO conversation_members (conversation_id, principal_id, role, joined_at, added_by)
    SELECT cid, p, coalesce(m->>'role', 'member'), (m->>'joined_at')::timestamptz, hagane_org_import_who(iid, m->>'added_by')
    FROM jsonb_array_elements(hagane_org_import_arr(x->'members')) m, hagane_org_import_who(iid, m->>'login') p
    WHERE p IS NOT NULL ON CONFLICT DO NOTHING;
  END LOOP;
  RETURN hagane_org_import_left('task_conversations', tasks, 'an agent task''s conversation goes with its task, which isn''t brought in')
    || hagane_org_import_left('conversations', lost, 'what it was about isn''t in the export');
END $$;

-- The conversation the export's old is here, or NULL.
CREATE FUNCTION hagane_org_import_conversation(iid uuid, old uuid) RETURNS uuid
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN hagane_org_import_id(iid, 'conversation', old::text);
END $$;

-- A conversation's messages, in order, with their edits and reactions;
-- the export's conversation id is old. No one is told of them again.
CREATE FUNCTION hagane_org_import_messages(iid uuid, old uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE cid uuid := hagane_org_import_id(iid, 'conversation', old::text); x jsonb; mid uuid; n bigint;
BEGIN
  PERFORM hagane_worker_only();
  IF cid IS NULL THEN
    RETURN hagane_org_import_left('messages', jsonb_array_length(hagane_org_import_arr(recs)), 'its conversation isn''t brought in');
  END IF;
  SELECT last_pos INTO n FROM conversations WHERE id = cid FOR UPDATE;
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) WITH ORDINALITY AS t(v, o) ORDER BY o LOOP
    n := n + 1;
    mid := hagane_org_import_new(iid, 'message', x->>'id');
    INSERT INTO chat_messages (id, conversation_id, author_id, on_behalf_of, body, reply_to, pos, created_at, edited_at, notice, notice_data)
    VALUES (mid, cid, hagane_org_import_who(iid, x->>'author'), hagane_org_import_who(iid, x->>'on_behalf_of'), x->>'body',
      hagane_org_import_id(iid, 'message', x->>'reply_to'), n, (x->>'created_at')::timestamptz, (x->>'edited_at')::timestamptz,
      coalesce((x->>'notice')::boolean, false), x->'notice_data');
    DELETE FROM chat_notify_queue WHERE message_id = mid;
    INSERT INTO chat_message_edits (message_id, body, replaced_at)
    SELECT mid, e->>'body', (e->>'replaced_at')::timestamptz FROM jsonb_array_elements(hagane_org_import_arr(x->'edits')) e;
    INSERT INTO chat_reactions (message_id, principal_id, content, created_at)
    SELECT mid, p, r->>'content', (r->>'at')::timestamptz
    FROM jsonb_array_elements(hagane_org_import_arr(x->'reactions')) r, hagane_org_import_who(iid, r->>'by') p
    WHERE p IS NOT NULL ON CONFLICT DO NOTHING;
  END LOOP;
  UPDATE conversations SET last_pos = n WHERE id = cid;
  RETURN '{}';
END $$;

-- Files in conversations: each record with blob_key, where the worker put
-- its bytes, linked to its messages.
CREATE FUNCTION hagane_org_import_chat_attachments(iid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE x jsonb; cid uuid; aid uuid;
BEGIN
  PERFORM hagane_worker_only();
  FOR x IN SELECT v FROM jsonb_array_elements(hagane_org_import_arr(recs)) v WHERE v ? 'blob_key' LOOP
    cid := hagane_org_import_id(iid, 'conversation', x->>'conversation');
    CONTINUE WHEN cid IS NULL;
    aid := hagane_org_import_new(iid, 'attachment', x->>'id');
    INSERT INTO attachments (id, conversation_id, uploader_id, name, content_type, size, blob_key, created_at)
    VALUES (aid, cid, hagane_org_import_must(iid, x->>'uploader'), x->>'name', x->>'content_type', (x->>'size')::bigint, x->>'blob_key',
      (x->>'created_at')::timestamptz);
    INSERT INTO attachment_links (attachment_id, chat_message_id)
    SELECT aid, m FROM jsonb_array_elements_text(hagane_org_import_arr(x->'messages')) o, hagane_org_import_id(iid, 'message', o) m
    WHERE m IS NOT NULL ON CONFLICT DO NOTHING;
  END LOOP;
  RETURN '{}';
END $$;

-- --- Security and the audit log ---

CREATE FUNCTION hagane_org_import_findings(iid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO security_findings (id, enterprise_id, org_id, rule_id, severity, group_key, mode, principal_id, run, source_ip, first_at,
    last_at, count, evidence, response, state, decided_by, decided_at, note, raised_at)
  SELECT hagane_org_import_new(iid, 'finding', x->>'id'), i.enterprise_id, i.org_id, x->>'rule', x->>'severity', coalesce(x->>'group_key', ''),
    x->>'mode', hagane_org_import_who(iid, x->>'who'), coalesce(x->>'run', ''), coalesce(x->>'source_ip', ''),
    (x->>'first_at')::timestamptz, (x->>'last_at')::timestamptz, coalesce((x->>'count')::bigint, 1), coalesce(x->'evidence', '{}'),
    coalesce(x->>'response', ''), coalesce(x->>'state', 'open'), hagane_org_import_who(iid, x->>'decided_by'), (x->>'decided_at')::timestamptz,
    coalesce(x->>'note', ''), (x->>'raised_at')::timestamptz
  FROM org_imports i, jsonb_array_elements(hagane_org_import_arr(recs)) WITH ORDINALITY AS t(x, o) WHERE i.id = iid ORDER BY o;
  RETURN '{}';
END $$;

-- The export's audit log, kept as evidence beside this org's own, which it
-- never joins.
CREATE FUNCTION hagane_org_import_audit(iid uuid, recs jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO org_imported_audit (import_id, org_id, seq, record)
  SELECT iid, i.org_id, (x->>'seq')::bigint, x FROM org_imports i, jsonb_array_elements(hagane_org_import_arr(recs)) x WHERE i.id = iid
  ON CONFLICT DO NOTHING;
  RETURN '{}';
END $$;

CREATE FUNCTION hagane_org_import_audit_chain(iid uuid, j jsonb) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO org_imported_audit_chains (import_id, org_id, chain)
  SELECT iid, i.org_id, j FROM org_imports i WHERE i.id = iid
  ON CONFLICT (import_id) DO UPDATE SET chain = excluded.chain;
END $$;

-- --- The end ---

-- What waited for every repo: links and references between them, teams'
-- grants, attachments' links in text; then every repo opens.
CREATE FUNCTION hagane_org_import_finish(iid uuid, held uuid, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i org_imports; w org_import_pending; l jsonb; r jsonb; src text; t uuid; rid uuid; rl uuid; a record;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO i FROM org_imports WHERE id = iid AND lease = held AND state = 'running' FOR UPDATE;
  IF NOT FOUND THEN RETURN false; END IF;
  src := i.manifest->>'org';
  -- An issue named as <org>/<repo>#<n>: the export's own org is this one.
  FOR w IN SELECT * FROM org_import_pending WHERE import_id = iid ORDER BY seq LOOP
    IF w.kind = 'links' THEN
      FOR l IN SELECT v FROM jsonb_array_elements(w.j->'links') v LOOP
        t := hagane_org_import_target(iid, src, l->>'repo', (l->>'number')::bigint);
        CONTINUE WHEN t IS NULL;
        INSERT INTO issue_links (source_id, target_id, kind, created_at, created_by)
        VALUES ((w.j->>'issue')::uuid, t, l->>'kind', (l->>'at')::timestamptz, hagane_org_import_who(iid, l->>'by')) ON CONFLICT DO NOTHING;
      END LOOP;
    ELSIF w.kind = 'refs' THEN
      t := hagane_org_import_target(iid, src, split_part(w.j->>'target', '#', 1), split_part(w.j->>'target', '#', 2)::bigint);
      CONTINUE WHEN t IS NULL OR w.j->>'source' IS NULL;
      INSERT INTO issue_refs (source_issue, source_comment, source_review, source_line, target_issue, actor_id, import_actor_id, closes, at)
      VALUES ((w.j->>'source')::uuid, (w.j->>'comment')::uuid, (w.j->>'review')::uuid, (w.j->>'review_comment')::uuid, t,
        hagane_org_import_who(iid, w.j->>'actor'), hagane_org_import_was(iid, w.j->>'actor', w.j->'actor_was'),
        coalesce((w.j->>'closes')::boolean, false), (w.j->>'at')::timestamptz);
    ELSIF w.kind = 'team_repos' THEN
      FOR r IN SELECT v FROM jsonb_array_elements(w.j->'repos') v LOOP
        SELECT x.repo_id INTO rid FROM org_import_repos x WHERE x.import_id = iid AND x.name = r->>'repo';
        rl := hagane_org_import_role(iid, 'repo', r->>'role');
        CONTINUE WHEN rid IS NULL OR rl IS NULL;
        INSERT INTO team_repo_grants (team_id, repo_id, role_id)
        SELECT tm.id, rid, rl FROM teams tm WHERE tm.org_id = i.org_id AND tm.slug = w.j->>'slug' AND tm.deleted_at IS NULL ON CONFLICT DO NOTHING;
      END LOOP;
    END IF;
  END LOOP;
  DELETE FROM org_import_pending WHERE import_id = iid;
  -- Attachments are linked from text by id, which is new here.
  FOR a IN SELECT old, new FROM org_import_ids WHERE import_id = iid AND kind = 'attachment' LOOP
    UPDATE issues SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE issue_comments SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE pull_reviews SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE pull_review_comments SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE repo_id IN (SELECT repo_id FROM org_import_repos WHERE import_id = iid) AND strpos(body, a.old) > 0;
    UPDATE chat_messages SET body = replace(body, '/attachments/' || a.old, '/attachments/' || a.new)
    WHERE conversation_id IN (SELECT new FROM org_import_ids WHERE import_id = iid AND kind = 'conversation') AND strpos(body, a.old) > 0;
    UPDATE chat_message_edits e SET body = replace(e.body, '/attachments/' || a.old, '/attachments/' || a.new)
    FROM org_import_ids m WHERE m.import_id = iid AND m.kind = 'message' AND e.message_id = m.new AND strpos(e.body, a.old) > 0;
  END LOOP;
  -- A message's text changed tells no one.
  DELETE FROM chat_notify_queue WHERE message_id IN (SELECT new FROM org_import_ids WHERE import_id = iid AND kind = 'message');
  UPDATE repos p SET importing = false, import_generation = x.generation, updated_at = now_at, version = p.version + 1
  FROM org_import_repos x WHERE x.import_id = iid AND p.id = x.repo_id AND p.importing;
  UPDATE org_imports SET state = 'finished', finished_at = now_at, lease = NULL, leased_until = NULL, error = '' WHERE id = iid;
  RETURN true;
END $$;

CREATE FUNCTION hagane_org_import_target(iid uuid, src text, repo text, number_ bigint) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE
    WHEN split_part(repo, '/', 1) = src THEN
      (SELECT s.id FROM issues s JOIN org_import_repos x ON x.repo_id = s.repo_id
       WHERE x.import_id = iid AND x.name = split_part(repo, '/', 2) AND s.number = number_)
    ELSE
      -- Another org's: this Hagane's, when the export is from here; never a
      -- confidential issue, which the import's requester may not read.
      (SELECT s.id FROM issues s JOIN repos r ON r.id = s.repo_id JOIN orgs o ON o.id = r.org_id
       JOIN org_imports i ON i.id = iid
       WHERE i.same AND o.enterprise_id = i.enterprise_id AND o.login = split_part(repo, '/', 1) AND r.name = split_part(repo, '/', 2)
         AND r.deleted_at IS NULL AND s.number = number_ AND NOT s.confidential)
  END
$$;

-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_org_import_create(uuid, uuid, int, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_create(uuid, uuid, int, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_part(uuid, uuid, int, text, bigint, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_part(uuid, uuid, int, text, bigint, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_imports(uuid, uuid, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_imports(uuid, uuid, int) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_claim(timestamptz, interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_claim(timestamptz, interval) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_renew(uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_renew(uuid, uuid, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_parts(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_parts(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_plan(uuid, uuid, jsonb, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_plan(uuid, uuid, jsonb, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_unit(uuid, uuid, int, jsonb, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_unit(uuid, uuid, int, jsonb, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_release(uuid, uuid, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_release(uuid, uuid, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_person(uuid, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_who(uuid, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_was(uuid, text, jsonb) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_must(uuid, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_role(uuid, text, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_id(uuid, text, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_new(uuid, text, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_issue(uuid, bigint) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_target(uuid, text, text, bigint) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_has_lfs(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_has_lfs(uuid, text) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_members(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_members(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_roles(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_roles(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_org(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_org(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_teams(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_teams(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_repo(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_repo(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_made(uuid, uuid, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_made(uuid, uuid, bigint) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_git(uuid, uuid, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_git(uuid, uuid, bigint) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_grants(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_grants(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_labels(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_labels(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_milestones(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_milestones(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_issues(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_issues(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_comments(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_comments(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_events(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_events(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_refs(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_refs(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_reactions(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_reactions(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_reviews(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_reviews(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_review_comments(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_review_comments(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_releases(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_releases(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_assets(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_assets(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_attachments(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_attachments(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_lfs(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_lfs(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_left(text, bigint, text) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_texts(jsonb) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_fresh(uuid, text, jsonb) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_map(uuid, text[], jsonb) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_org_import_avatar(uuid, bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_avatar(uuid, bytea) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_variables(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_variables(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_webhooks(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_webhooks(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_rulesets(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_rulesets(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_environments(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_environments(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_statuses(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_statuses(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_checks(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_checks(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_workflows(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_workflows(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_trusted(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_trusted(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_project(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_project(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_project_items(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_project_items(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_project_views(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_project_views(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_project_workflows(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_project_workflows(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_conversations(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_conversations(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_conversation(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_conversation(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_messages(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_messages(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_chat_attachments(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_chat_attachments(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_findings(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_findings(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_audit(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_audit(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_audit_chain(uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_audit_chain(uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_org_import_finish(uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_import_finish(uuid, uuid, timestamptz) TO hagane_app;

-- A repo's webhooks, rulesets and runners have no org_id: 00233's readers
-- found none of them.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_webhooks(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('url', w.url, 'events', to_jsonb(w.events), 'active', w.active,
    'format', w.format, 'confidential', w.confidential, 'has_secret', w.secret <> '',
    'created_by', hagane_export_who(w.created_by), 'created_at', w.created_at, 'updated_at', w.updated_at))
  FROM webhooks w WHERE CASE WHEN rid IS NULL THEN w.org_id = oid AND w.repo_id IS NULL ELSE w.repo_id = rid END ORDER BY w.created_at, w.url;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_rulesets(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('name', r.name, 'target', r.target, 'enforcement', r.enforcement,
    'ref_include', to_jsonb(r.ref_include), 'ref_exclude', to_jsonb(r.ref_exclude),
    'repo_include', to_jsonb(r.repo_include), 'repo_exclude', to_jsonb(r.repo_exclude),
    'property_include', r.prop_include, 'property_exclude', r.prop_exclude, 'rules', r.rules, 'bypass', r.bypass,
    'created_by', hagane_export_who(r.created_by), 'created_at', r.created_at, 'updated_at', r.updated_at))
  FROM rulesets r WHERE CASE WHEN rid IS NULL THEN r.org_id = oid AND r.repo_id IS NULL ELSE r.repo_id = rid END AND r.deleted_at IS NULL ORDER BY r.created_at, r.name;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_runners(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('name', r.name, 'class', r.class, 'labels', to_jsonb(r.labels),
    'version', r.version, 'ephemeral', r.ephemeral, 'registered_by', hagane_export_who(r.registered_by),
    'created_at', r.created_at, 'last_seen_at', r.last_seen_at))
  FROM runners r WHERE CASE WHEN rid IS NULL THEN r.org_id = oid AND r.repo_id IS NULL ELSE r.repo_id = rid END AND r.deleted_at IS NULL ORDER BY r.created_at, r.id;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_webhooks(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('url', w.url, 'events', to_jsonb(w.events), 'active', w.active,
    'format', w.format, 'confidential', w.confidential, 'has_secret', w.secret <> '',
    'created_by', hagane_export_who(w.created_by), 'created_at', w.created_at, 'updated_at', w.updated_at))
  FROM webhooks w WHERE w.org_id = oid AND w.repo_id IS NOT DISTINCT FROM rid ORDER BY w.created_at, w.url;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_rulesets(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('name', r.name, 'target', r.target, 'enforcement', r.enforcement,
    'ref_include', to_jsonb(r.ref_include), 'ref_exclude', to_jsonb(r.ref_exclude),
    'repo_include', to_jsonb(r.repo_include), 'repo_exclude', to_jsonb(r.repo_exclude),
    'property_include', r.prop_include, 'property_exclude', r.prop_exclude, 'rules', r.rules, 'bypass', r.bypass,
    'created_by', hagane_export_who(r.created_by), 'created_at', r.created_at, 'updated_at', r.updated_at))
  FROM rulesets r WHERE r.org_id = oid AND r.repo_id IS NOT DISTINCT FROM rid AND r.deleted_at IS NULL ORDER BY r.created_at, r.name;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_runners(oid uuid, rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('name', r.name, 'class', r.class, 'labels', to_jsonb(r.labels),
    'version', r.version, 'ephemeral', r.ephemeral, 'registered_by', hagane_export_who(r.registered_by),
    'created_at', r.created_at, 'last_seen_at', r.last_seen_at))
  FROM runners r WHERE r.org_id = oid AND r.repo_id IS NOT DISTINCT FROM rid AND r.deleted_at IS NULL ORDER BY r.created_at, r.id;
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_org_import_finish(uuid, uuid, timestamptz);
DROP FUNCTION hagane_org_import_target(uuid, text, text, bigint);
DROP FUNCTION hagane_org_import_audit_chain(uuid, jsonb);
DROP FUNCTION hagane_org_import_audit(uuid, jsonb);
DROP FUNCTION hagane_org_import_findings(uuid, jsonb);
DROP FUNCTION hagane_org_import_chat_attachments(uuid, jsonb);
DROP FUNCTION hagane_org_import_messages(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_conversation(uuid, uuid);
DROP FUNCTION hagane_org_import_conversations(uuid, jsonb);
DROP FUNCTION hagane_org_import_project_workflows(uuid, jsonb);
DROP FUNCTION hagane_org_import_project_views(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_project_items(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_project(uuid, jsonb);
DROP FUNCTION hagane_org_import_trusted(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_workflows(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_checks(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_statuses(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_environments(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_rulesets(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_webhooks(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_variables(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_avatar(uuid, bytea);
DROP FUNCTION hagane_org_import_map(uuid, text[], jsonb);
DROP FUNCTION hagane_org_import_fresh(uuid, text, jsonb);
DROP FUNCTION hagane_org_import_texts(jsonb);
DROP FUNCTION hagane_org_import_left(text, bigint, text);
DROP FUNCTION hagane_org_import_has_lfs(uuid, text);
DROP FUNCTION hagane_org_import_lfs(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_attachments(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_assets(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_releases(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_review_comments(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_reviews(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_reactions(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_refs(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_events(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_comments(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_issues(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_milestones(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_labels(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_grants(uuid, uuid, jsonb);
DROP FUNCTION hagane_org_import_git(uuid, uuid, bigint);
DROP FUNCTION hagane_org_import_made(uuid, uuid, bigint);
DROP FUNCTION hagane_org_import_repo(uuid, jsonb);
DROP FUNCTION hagane_org_import_teams(uuid, jsonb);
DROP FUNCTION hagane_org_import_org(uuid, jsonb);
DROP FUNCTION hagane_org_import_issue(uuid, bigint);
DROP FUNCTION hagane_org_import_new(uuid, text, text);
DROP FUNCTION hagane_org_import_id(uuid, text, text);
DROP FUNCTION hagane_org_import_roles(uuid, jsonb);
DROP FUNCTION hagane_org_import_role(uuid, text, text);
DROP FUNCTION hagane_org_import_must(uuid, text);
DROP FUNCTION hagane_org_import_was(uuid, text, jsonb);
DROP FUNCTION hagane_org_import_who(uuid, text);
DROP FUNCTION hagane_org_import_members(uuid, jsonb);
DROP FUNCTION hagane_org_import_person(uuid, text);
DROP FUNCTION hagane_org_import_release(uuid, uuid, text, timestamptz);
DROP FUNCTION hagane_org_import_unit(uuid, uuid, int, jsonb, jsonb);
DROP FUNCTION hagane_org_import_plan(uuid, uuid, jsonb, jsonb);
DROP FUNCTION hagane_org_import_parts(uuid);
DROP FUNCTION hagane_org_import_renew(uuid, uuid, timestamptz);
DROP FUNCTION hagane_org_import_claim(timestamptz, interval);
DROP FUNCTION hagane_org_imports(uuid, uuid, int);
DROP FUNCTION hagane_org_import_part(uuid, uuid, int, text, bigint, text, timestamptz);
DROP FUNCTION hagane_org_import_create(uuid, uuid, int, timestamptz);
DROP FUNCTION hagane_org_import_arr(jsonb);
DROP TABLE org_imported_audit_chains;
DROP TABLE org_imported_audit;
DROP TABLE org_import_pending;
DROP TABLE org_import_repos;
DROP TABLE org_import_ids;
DROP TABLE org_import_people;
DROP TABLE org_import_parts;
DROP TABLE org_imports;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_export_was(i uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object('host', host, 'login', login, 'url', url) FROM import_identities WHERE id = i
$$;
-- +goose StatementEnd
