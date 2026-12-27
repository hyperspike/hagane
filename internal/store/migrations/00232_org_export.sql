-- +goose Up
-- Org export, E1 (docs/design/org-export.md): the job, its parts, and the
-- readers that give each kind of record in the export's own shape
-- (docs/reference/export-format.md). An export is read as the worker, in
-- one repeatable-read transaction per unit, so these readers are the
-- worker's alone; the API reads only the job.

CREATE TABLE org_exports (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises(id) ON DELETE CASCADE,
  org_id        uuid NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
  requested_by  uuid NOT NULL REFERENCES principals(id),
  -- The opt-ins asked for: runs, artifacts, packages (E2).
  include       text[] NOT NULL DEFAULT '{}',
  state         text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'running', 'finished', 'failed', 'deleted')),
  -- What the export is made of, fixed when it starts: the units it writes
  -- in order ("org", then each repo by id), so a restart carries on.
  units         jsonb,
  error         text NOT NULL DEFAULT '',
  lease         uuid,
  leased_until  timestamptz,
  attempts      int NOT NULL DEFAULT 0,
  not_before    timestamptz NOT NULL,
  created_at    timestamptz NOT NULL,
  started_at    timestamptz,
  finished_at   timestamptz,
  expires_at    timestamptz,
  deleted_at    timestamptz,
  deleted_by    uuid REFERENCES principals(id),
  -- The parts' objects are gone from storage.
  swept_at      timestamptz
);
-- One export at a time per org.
CREATE UNIQUE INDEX org_exports_one ON org_exports (org_id) WHERE state IN ('queued', 'running');
CREATE INDEX org_exports_org ON org_exports (org_id, created_at DESC, id DESC);
CREATE INDEX org_exports_due ON org_exports (not_before) WHERE state IN ('queued', 'running');

-- A finished part: a tar in storage. last_unit is the index in units of
-- the last unit it holds; files and counts are what it holds, for the
-- manifest: counts is {"counts": {kind: n}, "missing": [...]}.
CREATE TABLE org_export_parts (
  export_id  uuid NOT NULL REFERENCES org_exports(id) ON DELETE CASCADE,
  n          int NOT NULL CHECK (n > 0),
  key        text NOT NULL,
  size       bigint NOT NULL,
  sha256     text NOT NULL,
  last_unit  int NOT NULL,
  files      jsonb NOT NULL,
  counts     jsonb NOT NULL,
  created_at timestamptz NOT NULL,
  PRIMARY KEY (export_id, n)
);

-- The blobs a finished part holds, so each is written once.
CREATE TABLE org_export_blobs (
  export_id uuid NOT NULL,
  sha256    text NOT NULL,
  n         int NOT NULL,
  PRIMARY KEY (export_id, sha256),
  FOREIGN KEY (export_id, n) REFERENCES org_export_parts(export_id, n) ON DELETE CASCADE
);

ALTER TABLE org_exports ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_export_parts ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_export_blobs ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
CREATE FUNCTION hagane_export_may(oid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM orgs WHERE id = oid AND enterprise_id = hagane_current_enterprise() AND deleted_at IS NULL)
    AND coalesce('org.export' = ANY(hagane_principal_org_perms(hagane_current_principal(), oid)), false)
$$;

-- Queues an export; NULL when one is already queued or running.
CREATE FUNCTION hagane_create_export(oid uuid, include_ text[], now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE eid uuid;
BEGIN
  IF NOT hagane_export_may(oid) THEN
    RAISE EXCEPTION 'not allowed' USING ERRCODE = 'insufficient_privilege';
  END IF;
  INSERT INTO org_exports (enterprise_id, org_id, requested_by, include, not_before, created_at)
  SELECT o.enterprise_id, o.id, hagane_current_principal(), include_, now_at, now_at FROM orgs o WHERE o.id = oid
  ON CONFLICT (org_id) WHERE state IN ('queued', 'running') DO NOTHING
  RETURNING id INTO eid;
  RETURN eid;
END $$;

CREATE FUNCTION hagane_exports(oid uuid, xid uuid, before_at timestamptz, before_id uuid, lim int)
RETURNS TABLE (id uuid, state text, include text[], requested_by uuid, created_at timestamptz, started_at timestamptz,
  finished_at timestamptz, expires_at timestamptz, deleted_at timestamptz, error text, units int, units_done int,
  parts int, bytes bigint, counts jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT x.id, x.state, x.include, x.requested_by, x.created_at, x.started_at, x.finished_at, x.expires_at, x.deleted_at, x.error,
    coalesce(jsonb_array_length(x.units), 0), coalesce(p.last_unit + 1, 0), coalesce(p.parts, 0), coalesce(p.bytes, 0),
    coalesce(p.counts, '{}')
  FROM org_exports x
  LEFT JOIN LATERAL (
    SELECT count(*)::int AS parts, sum(pt.size)::bigint AS bytes, max(pt.last_unit) AS last_unit,
      (SELECT jsonb_object_agg(k, s) FROM (SELECT c.key AS k, sum(c.value::bigint) AS s FROM org_export_parts pp,
        jsonb_each_text(pp.counts->'counts') c WHERE pp.export_id = x.id GROUP BY c.key) t) AS counts
    FROM org_export_parts pt WHERE pt.export_id = x.id
  ) p ON true
  WHERE x.org_id = oid AND (xid IS NULL OR x.id = xid) AND hagane_export_may(oid)
    AND (before_at IS NULL OR (x.created_at, x.id) < (before_at, before_id))
  ORDER BY x.created_at DESC, x.id DESC LIMIT lim
$$;

-- A finished export's part, while it's kept.
CREATE FUNCTION hagane_export_part(oid uuid, xid uuid, n_ int) RETURNS TABLE (key text, size bigint, sha256 text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.key, p.size, p.sha256 FROM org_export_parts p JOIN org_exports x ON x.id = p.export_id
  WHERE x.org_id = oid AND x.id = xid AND p.n = n_ AND x.state = 'finished' AND hagane_export_may(oid)
$$;

-- A finished export's parts, in order.
CREATE FUNCTION hagane_export_parts(oid uuid, xid uuid) RETURNS TABLE (n int, size bigint, sha256 text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.n, p.size, p.sha256 FROM org_export_parts p JOIN org_exports x ON x.id = p.export_id
  WHERE x.org_id = oid AND x.id = xid AND x.state = 'finished' AND hagane_export_may(oid) ORDER BY p.n
$$;

-- Deletes an export: a running one stops, and its parts go from storage.
CREATE FUNCTION hagane_delete_export(oid uuid, xid uuid, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_export_may(oid) THEN
    RETURN false;
  END IF;
  UPDATE org_exports SET state = 'deleted', deleted_at = now_at, deleted_by = hagane_current_principal(), lease = NULL, leased_until = NULL
  WHERE org_id = oid AND id = xid AND state <> 'deleted';
  RETURN FOUND;
END $$;

-- The worker's.

CREATE FUNCTION hagane_export_claim(now_at timestamptz, lasts interval)
RETURNS TABLE (id uuid, lease uuid, org_id uuid, org text, enterprise_id uuid, include text[], units jsonb, attempts int, created_at timestamptz)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY WITH due AS (
    SELECT x.id FROM org_exports x JOIN orgs o ON o.id = x.org_id
    WHERE x.state IN ('queued', 'running') AND o.deleted_at IS NULL AND x.not_before <= now_at
      AND (x.leased_until IS NULL OR x.leased_until < now_at)
    ORDER BY x.not_before LIMIT 1 FOR UPDATE OF x SKIP LOCKED
  )
  UPDATE org_exports x SET lease = gen_random_uuid(), leased_until = now_at + lasts, attempts = x.attempts + 1,
    state = 'running', started_at = coalesce(x.started_at, now_at)
  FROM due, orgs o WHERE x.id = due.id AND o.id = x.org_id
  RETURNING x.id, x.lease, x.org_id, o.login, x.enterprise_id, x.include, x.units, x.attempts, x.created_at;
END $$;

CREATE FUNCTION hagane_export_renew(xid uuid, held uuid, until_ timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_exports SET leased_until = until_ WHERE id = xid AND lease = held AND state = 'running';
  RETURN FOUND;
END $$;

-- Fixes the units on the first try; later tries keep them.
CREATE FUNCTION hagane_export_units(xid uuid, held uuid, units_ jsonb) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE u jsonb;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_exports SET units = coalesce(units, units_) WHERE id = xid AND lease = held AND state = 'running' RETURNING units INTO u;
  RETURN u;
END $$;

-- The parts finished so far, in order.
CREATE FUNCTION hagane_export_parts_done(xid uuid)
RETURNS TABLE (n int, key text, size bigint, sha256 text, last_unit int, files jsonb, counts jsonb)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT p.n, p.key, p.size, p.sha256, p.last_unit, p.files, p.counts FROM org_export_parts p WHERE p.export_id = xid ORDER BY p.n;
END $$;

-- Whether the export already holds the blob.
CREATE FUNCTION hagane_export_has_blob(xid uuid, sum text) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN EXISTS (SELECT 1 FROM org_export_blobs WHERE export_id = xid AND sha256 = sum);
END $$;

-- Records a part written to storage, with the blobs in it.
CREATE FUNCTION hagane_export_part_done(xid uuid, held uuid, n_ int, key_ text, size_ bigint, sha_ text, last_ int,
  files_ jsonb, counts_ jsonb, blobs text[], now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  PERFORM 1 FROM org_exports WHERE id = xid AND lease = held AND state = 'running' FOR UPDATE;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  INSERT INTO org_export_parts (export_id, n, key, size, sha256, last_unit, files, counts, created_at)
  VALUES (xid, n_, key_, size_, sha_, last_, files_, counts_, now_at);
  INSERT INTO org_export_blobs (export_id, sha256, n) SELECT xid, b, n_ FROM unnest(blobs) b ON CONFLICT DO NOTHING;
  UPDATE org_exports SET attempts = 0 WHERE id = xid;
  RETURN true;
END $$;

CREATE FUNCTION hagane_export_finish(xid uuid, held uuid, now_at timestamptz, keep interval) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_exports SET state = 'finished', finished_at = now_at, expires_at = now_at + keep, error = '', lease = NULL, leased_until = NULL
  WHERE id = xid AND lease = held AND state = 'running';
  RETURN FOUND;
END $$;

-- A try that failed: again at again_at, or never (failed) when it's NULL.
CREATE FUNCTION hagane_export_release(xid uuid, held uuid, err text, again_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_exports SET error = err, lease = NULL, leased_until = NULL,
    state = CASE WHEN again_at IS NULL THEN 'failed' ELSE state END, not_before = coalesce(again_at, not_before),
    finished_at = CASE WHEN again_at IS NULL THEN now() ELSE finished_at END
  WHERE id = xid AND lease = held AND state = 'running';
  RETURN FOUND;
END $$;

-- Exports whose parts are to go from storage: deleted, expired, or failed
-- (a failed one's parts are no export), with their objects' keys. Parts
-- of one that's still running are left to its worker to find gone.
CREATE FUNCTION hagane_export_sweep(now_at timestamptz, lim int) RETURNS TABLE (id uuid, keys text[])
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_exports x SET state = 'deleted', deleted_at = now_at WHERE x.state = 'finished' AND x.expires_at <= now_at;
  RETURN QUERY SELECT x.id, coalesce((SELECT array_agg(p.key ORDER BY p.n) FROM org_export_parts p WHERE p.export_id = x.id), '{}')
  FROM org_exports x WHERE x.state IN ('deleted', 'failed') AND x.swept_at IS NULL ORDER BY x.created_at LIMIT lim;
END $$;

CREATE FUNCTION hagane_export_swept(xid uuid, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE org_exports SET swept_at = now_at WHERE id = xid;
  DELETE FROM org_export_blobs WHERE export_id = xid;
END $$;

-- The readers. Each gives records in a stable order; people by login.

-- Who did something: a login, ghost for an account since deleted.
CREATE FUNCTION hagane_export_who(p uuid) RETURNS text
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN p IS NULL THEN NULL ELSE coalesce((SELECT login FROM principals WHERE id = p AND purged_at IS NULL), 'ghost') END
$$;

-- Who did it on the forge it was imported from.
CREATE FUNCTION hagane_export_was(i uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object('host', host, 'login', login, 'url', url) FROM import_identities WHERE id = i
$$;

CREATE FUNCTION hagane_export_org(oid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT jsonb_build_object(
    'login', o.login, 'name', o.name, 'created_at', o.created_at,
    'settings', jsonb_build_object('ip_allowlist', o.ip_allowlist, 'email_content', o.email_content,
      'token_max_lifetime_days', o.token_max_lifetime_days, 'token_allowed_scopes', o.token_allowed_scopes,
      'token_policy_workloads', o.token_policy_workloads, 'token_require_approval', o.token_require_approval,
      'chat_enabled', o.chat_enabled, 'chat_outside_direct', o.chat_outside_direct,
      'chat_retention_channel_days', o.chat_retention_channel_days, 'chat_retention_thread_days', o.chat_retention_thread_days),
    'ip_allowlist', coalesce((SELECT jsonb_agg(jsonb_build_object('cidr', e.cidr, 'description', e.description, 'created_at', e.created_at) ORDER BY e.created_at, e.cidr)
      FROM ip_allowlist_entries e WHERE e.org_id = o.id), '[]'),
    'issue_types', coalesce((SELECT jsonb_agg(jsonb_build_object('name', t.name, 'description', t.description, 'color', t.color,
      'position', t.position, 'archived_at', t.archived_at) ORDER BY t.position, t.name) FROM issue_types t WHERE t.org_id = o.id), '[]'),
    'issue_fields', coalesce((SELECT jsonb_agg(jsonb_build_object('name', f.name, 'description', f.description, 'kind', f.kind,
      'options', f.options, 'types', (SELECT coalesce(jsonb_agg(t.name ORDER BY t.name), '[]') FROM issue_types t WHERE t.id = ANY(f.type_ids)),
      'position', f.position, 'archived_at', f.archived_at) ORDER BY f.position, f.name) FROM issue_fields f WHERE f.org_id = o.id), '[]'))
  FROM orgs o WHERE o.id = oid);
END $$;

-- The roles anyone in the org holds, with what each permits.
CREATE FUNCTION hagane_export_roles(oid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY WITH used AS (
    SELECT role_id FROM org_members WHERE org_id = oid
    UNION SELECT g.role_id FROM repo_grants g JOIN repos r ON r.id = g.repo_id WHERE r.org_id = oid AND r.deleted_at IS NULL
    UNION SELECT g.role_id FROM team_repo_grants g JOIN repos r ON r.id = g.repo_id WHERE r.org_id = oid AND r.deleted_at IS NULL
  )
  SELECT jsonb_build_object('level', rl.level, 'name', rl.name, 'description', rl.description, 'builtin', rl.enterprise_id IS NULL,
    'permissions', coalesce((SELECT jsonb_agg(p.permission ORDER BY p.permission) FROM role_permissions p WHERE p.role_id = rl.id), '[]'))
  FROM roles rl WHERE rl.id IN (SELECT role_id FROM used) ORDER BY rl.level, rl.name;
END $$;

-- Members, and outside collaborators: those granted a repo of the org's
-- without being members.
CREATE FUNCTION hagane_export_members(oid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY WITH people AS (
    SELECT principal_id FROM org_members WHERE org_id = oid
    UNION SELECT g.principal_id FROM repo_grants g JOIN repos r ON r.id = g.repo_id WHERE r.org_id = oid AND r.deleted_at IS NULL
  )
  SELECT jsonb_build_object('login', p.login, 'kind', p.kind, 'name', p.display_name, 'created_at', p.created_at,
    'role', (SELECT rl.name FROM org_members m JOIN roles rl ON rl.id = m.role_id WHERE m.org_id = oid AND m.principal_id = p.id),
    'outside', NOT EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = oid AND m.principal_id = p.id),
    'gone', p.deleted_at IS NOT NULL,
    'identities', coalesce((SELECT jsonb_agg(jsonb_build_object('provider', ip.slug, 'subject', e.subject, 'email', e.email)
      ORDER BY ip.slug, e.subject) FROM external_identities e JOIN identity_providers ip ON ip.id = e.provider_id
      WHERE e.principal_id = p.id), '[]'))
  FROM principals p WHERE p.id IN (SELECT principal_id FROM people) AND p.purged_at IS NULL ORDER BY lower(p.login);
END $$;

CREATE FUNCTION hagane_export_teams(oid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_build_object('slug', t.slug, 'name', t.name, 'description', t.description,
    'parent', (SELECT pt.slug FROM teams pt WHERE pt.id = t.parent_id), 'created_at', t.created_at,
    'members', coalesce((SELECT jsonb_agg(jsonb_build_object('login', p.login, 'role', m.role) ORDER BY lower(p.login))
      FROM team_members m JOIN principals p ON p.id = m.principal_id WHERE m.team_id = t.id AND p.purged_at IS NULL), '[]'),
    'repos', coalesce((SELECT jsonb_agg(jsonb_build_object('repo', r.name, 'role', rl.name) ORDER BY lower(r.name))
      FROM team_repo_grants g JOIN repos r ON r.id = g.repo_id JOIN roles rl ON rl.id = g.role_id
      WHERE g.team_id = t.id AND r.deleted_at IS NULL), '[]'))
  FROM teams t WHERE t.org_id = oid AND t.deleted_at IS NULL ORDER BY lower(t.slug);
END $$;

-- The org's live repos, oldest first, imports that haven't opened left out.
CREATE FUNCTION hagane_export_repos(oid uuid) RETURNS TABLE (id uuid, gitdb_id bigint, name text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT r.id, r.gitdb_id, r.name FROM repos r
  WHERE r.org_id = oid AND r.deleted_at IS NULL AND NOT r.importing ORDER BY r.created_at, r.id;
END $$;

CREATE FUNCTION hagane_export_repo(rid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT jsonb_build_object('name', r.name, 'description', r.description, 'visibility', r.visibility,
    'default_branch', r.default_branch, 'object_format', r.object_format, 'archived', r.archived, 'template', r.is_template,
    'topics', to_jsonb(r.topics), 'properties', r.properties, 'created_at', r.created_at,
    'fork_of', (SELECT o.login || '/' || f.name FROM repos f JOIN orgs o ON o.id = f.org_id WHERE f.id = r.fork_of),
    'last_number', coalesce((SELECT n.last FROM issue_numbers n WHERE n.repo_id = r.id), 0),
    'grants', coalesce((SELECT jsonb_agg(jsonb_build_object('login', p.login, 'role', rl.name) ORDER BY lower(p.login))
      FROM repo_grants g JOIN principals p ON p.id = g.principal_id JOIN roles rl ON rl.id = g.role_id
      WHERE g.repo_id = r.id AND p.purged_at IS NULL), '[]'))
  FROM repos r WHERE r.id = rid);
END $$;

CREATE FUNCTION hagane_export_labels(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_build_object('name', l.name, 'color', l.color, 'description', l.description, 'exclusive', l.exclusive,
    'archived_at', l.archived_at, 'created_at', l.created_at)
  FROM labels l WHERE l.repo_id = rid ORDER BY l.created_at, l.name;
END $$;

CREATE FUNCTION hagane_export_milestones(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_build_object('title', m.title, 'description', m.description, 'state', m.state, 'due_on', m.due_on,
    'closed_at', m.closed_at, 'created_at', m.created_at)
  FROM milestones m WHERE m.repo_id = rid ORDER BY m.created_at, m.title;
END $$;

-- Issues and pull requests, by number; deleted ones left out (their
-- numbers stay used: last_number).
CREATE FUNCTION hagane_export_issues(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('number', i.number, 'kind', i.kind, 'title', i.title, 'body', i.body,
    'state', i.state, 'state_reason', nullif(i.state_reason, ''), 'confidential', i.confidential,
    'author', hagane_export_who(i.author_id), 'author_was', hagane_export_was(i.import_author_id),
    'on_behalf_of', hagane_export_who(i.on_behalf_of),
    'created_at', i.created_at, 'updated_at', i.updated_at, 'closed_at', i.closed_at,
    'closed_by', hagane_export_who(i.closed_by), 'closed_by_was', hagane_export_was(i.import_closed_by), 'imported_at', i.imported_at,
    'locked_at', i.locked_at, 'lock_reason', nullif(i.lock_reason, ''),
    'milestone', (SELECT m.title FROM milestones m WHERE m.id = i.milestone_id),
    'type', (SELECT t.name FROM issue_types t WHERE t.id = i.type_id),
    'parent', (SELECT pi.number FROM issues pi WHERE pi.id = i.parent_id AND pi.repo_id = i.repo_id), 'sub_issue_rank', i.sub_issue_rank,
    'labels', (SELECT jsonb_agg(l.name ORDER BY l.name) FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = i.id),
    'assignees', (SELECT jsonb_agg(hagane_export_who(a.principal_id) ORDER BY 1) FROM issue_assignees a WHERE a.issue_id = i.id),
    'fields', (SELECT jsonb_object_agg(f.name, jsonb_strip_nulls(jsonb_build_object('text', v.text_value, 'number', v.number_value,
        'date', v.date_value, 'option', (SELECT o->>'name' FROM jsonb_array_elements(f.options) o WHERE o->>'id' = v.option_id::text))))
      FROM issue_field_values v JOIN issue_fields f ON f.id = v.field_id WHERE v.issue_id = i.id),
    'links', (SELECT jsonb_agg(jsonb_build_object('kind', k.kind, 'repo', o.login || '/' || tr.name, 'number', t.number,
        'by', hagane_export_who(k.created_by), 'at', k.created_at) ORDER BY k.created_at, t.number)
      FROM issue_links k JOIN issues t ON t.id = k.target_id JOIN repos tr ON tr.id = t.repo_id JOIN orgs o ON o.id = tr.org_id
      WHERE k.source_id = i.id AND t.deleted_at IS NULL),
    'pull', (SELECT jsonb_strip_nulls(jsonb_build_object('head_ref', p.head_ref, 'base_ref', p.base_ref, 'head_sha', p.head_sha,
        'base_sha', p.base_sha, 'draft', p.draft, 'cross_repo', p.cross_repo,
        'head_repo', coalesce((SELECT ho.login || '/' || hr.name FROM repos hr JOIN orgs ho ON ho.id = hr.org_id WHERE hr.id = p.head_repo_id),
          nullif(p.import_head_repo, '')),
        'merged_at', p.merged_at, 'merged_by', hagane_export_who(p.merged_by), 'merged_by_was', hagane_export_was(p.import_merged_by),
        'merge_commit_sha', nullif(p.merge_commit_sha, ''), 'merge_method', nullif(p.merge_method, ''),
        'review_requests', (SELECT jsonb_agg(jsonb_build_object('login', hagane_export_who(q.principal_id),
            'by', hagane_export_who(q.requested_by), 'at', q.at) ORDER BY q.at, 1) FROM pull_review_requests q WHERE q.issue_id = i.id),
        'team_review_requests', (SELECT jsonb_agg(jsonb_build_object('team', t.slug, 'by', hagane_export_who(q.requested_by), 'at', q.at)
            ORDER BY q.at, t.slug) FROM pull_review_team_requests q JOIN teams t ON t.id = q.team_id WHERE q.issue_id = i.id)))
      FROM pulls p WHERE p.issue_id = i.id)))
  FROM issues i WHERE i.repo_id = rid AND i.deleted_at IS NULL ORDER BY i.number;
END $$;

CREATE FUNCTION hagane_export_comments(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('id', c.id, 'issue', i.number, 'body', c.body, 'confidential', c.confidential,
    'author', hagane_export_who(c.author_id), 'author_was', hagane_export_was(c.import_author_id), 'on_behalf_of', hagane_export_who(c.on_behalf_of),
    'created_at', c.created_at, 'updated_at', c.updated_at, 'edited_at', c.edited_at))
  FROM issue_comments c JOIN issues i ON i.id = c.issue_id
  WHERE c.repo_id = rid AND c.deleted_at IS NULL AND i.deleted_at IS NULL ORDER BY i.number, c.pos, c.id;
END $$;

CREATE FUNCTION hagane_export_events(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('issue', i.number, 'kind', e.kind, 'data', e.data,
    'actor', hagane_export_who(e.actor_id), 'actor_was', hagane_export_was(e.import_actor_id), 'on_behalf_of', hagane_export_who(e.on_behalf_of),
    'at', e.at))
  FROM issue_events e JOIN issues i ON i.id = e.issue_id
  WHERE e.repo_id = rid AND i.deleted_at IS NULL ORDER BY i.number, e.pos, e.id;
END $$;

-- Mentions of an issue or pull request from a text in this repo.
CREATE FUNCTION hagane_export_refs(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('issue', si.number, 'comment', f.source_comment, 'review', f.source_review,
    'review_comment', f.source_line, 'target', o.login || '/' || tr.name || '#' || ti.number, 'closes', f.closes,
    'actor', hagane_export_who(f.actor_id), 'actor_was', hagane_export_was(f.import_actor_id), 'at', f.at))
  FROM issue_refs f JOIN issues si ON si.id = f.source_issue JOIN issues ti ON ti.id = f.target_issue
  JOIN repos tr ON tr.id = ti.repo_id JOIN orgs o ON o.id = tr.org_id
  WHERE si.repo_id = rid AND si.deleted_at IS NULL AND ti.deleted_at IS NULL ORDER BY si.number, f.pos, f.id;
END $$;

CREATE FUNCTION hagane_export_reactions(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('issue', i.number, 'comment', x.comment_id, 'content', x.content,
    'by', hagane_export_who(x.principal_id), 'by_was', hagane_export_was(x.import_identity_id), 'at', x.created_at))
  FROM reactions x JOIN issues i ON i.id = x.issue_id
  LEFT JOIN issue_comments c ON c.id = x.comment_id
  WHERE x.repo_id = rid AND i.deleted_at IS NULL AND (x.comment_id IS NULL OR c.deleted_at IS NULL)
  ORDER BY i.number, x.created_at, x.id;
END $$;

-- Submitted reviews; drafts are their authors' own.
CREATE FUNCTION hagane_export_reviews(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('id', v.id, 'pull', i.number, 'state', v.state, 'body', v.body,
    'commit_sha', nullif(v.commit_sha, ''), 'author', hagane_export_who(v.author_id), 'author_was', hagane_export_was(v.import_author_id),
    'on_behalf_of', hagane_export_who(v.on_behalf_of), 'submitted_at', v.submitted_at,
    'dismissed_at', v.dismissed_at, 'dismissed_by', hagane_export_who(v.dismissed_by),
    'dismissed_by_was', hagane_export_was(v.import_dismissed_by), 'dismiss_message', nullif(v.dismiss_message, '')))
  FROM pull_reviews v JOIN issues i ON i.id = v.issue_id
  WHERE v.repo_id = rid AND v.state <> 'pending' AND i.deleted_at IS NULL ORDER BY i.number, v.pos, v.id;
END $$;

CREATE FUNCTION hagane_export_review_comments(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('id', c.id, 'pull', i.number, 'review', c.review_id, 'in_reply_to', c.in_reply_to,
    'path', c.path, 'line', c.line, 'start_line', c.start_line, 'side', c.side, 'commit_sha', c.commit_sha, 'diff_hunk', nullif(c.diff_hunk, ''),
    'body', c.body, 'author', hagane_export_who(c.author_id), 'author_was', hagane_export_was(c.import_author_id),
    'on_behalf_of', hagane_export_who(c.on_behalf_of), 'created_at', c.created_at, 'updated_at', c.updated_at, 'edited_at', c.edited_at,
    'resolved_at', c.resolved_at, 'resolved_by', hagane_export_who(c.resolved_by), 'resolved_by_was', hagane_export_was(c.import_resolved_by),
    'applied_sha', nullif(c.applied_sha, ''), 'applied_by', hagane_export_who(c.applied_by)))
  FROM pull_review_comments c JOIN issues i ON i.id = c.issue_id
  LEFT JOIN pull_reviews v ON v.id = c.review_id
  WHERE c.repo_id = rid AND NOT c.pending AND c.deleted_at IS NULL AND i.deleted_at IS NULL
    AND (v.id IS NULL OR v.state <> 'pending')
  ORDER BY i.number, c.pos, c.id;
END $$;

CREATE FUNCTION hagane_export_releases(rid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('tag', r.tag, 'target', r.target, 'title', r.title, 'body', r.body,
    'draft', r.draft, 'prerelease', r.prerelease, 'latest', r.latest, 'commit_sha', nullif(r.commit_sha, ''),
    'author', hagane_export_who(r.author_id), 'created_at', r.created_at, 'updated_at', r.updated_at, 'published_at', r.published_at))
  FROM releases r WHERE r.repo_id = rid ORDER BY r.created_at, r.tag;
END $$;

-- Files: each record with the blob it names. sha256 is empty where Hagane
-- doesn't keep it (an attachment's), and the worker fills it in.
CREATE FUNCTION hagane_export_files(rid uuid) RETURNS TABLE (kind text, j jsonb, blob_key text, size bigint, sha256 text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT 'assets'::text, jsonb_build_object('release', r.tag, 'name', a.name, 'size', a.size, 'sha256', a.sha256,
      'uploader', hagane_export_who(a.uploader_id), 'created_at', a.created_at), a.blob_key, a.size, a.sha256
  FROM release_assets a JOIN releases r ON r.id = a.release_id WHERE a.repo_id = rid
  UNION ALL
  SELECT 'attachments', jsonb_strip_nulls(jsonb_build_object('id', t.id, 'name', t.name, 'content_type', t.content_type, 'size', t.size,
      'uploader', hagane_export_who(t.uploader_id), 'created_at', t.created_at,
      'links', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('issue', i.number, 'comment', l.comment_id, 'review', l.review_id,
          'review_comment', l.line_id)) ORDER BY i.number, l.comment_id) FROM attachment_links l JOIN issues i ON i.id = l.issue_id
        WHERE l.attachment_id = t.id AND i.deleted_at IS NULL))), t.blob_key, t.size, ''
  FROM attachments t WHERE t.repo_id = rid AND t.conversation_id IS NULL AND t.unlinked_at IS NULL
    AND EXISTS (SELECT 1 FROM attachment_links l WHERE l.attachment_id = t.id AND l.issue_id IS NOT NULL)
  UNION ALL
  SELECT 'lfs', jsonb_build_object('oid', o.oid, 'size', o.size, 'pull', l.pull_number, 'inherited', l.inherited,
      'added_by', hagane_export_who(l.added_by), 'created_at', l.created_at), o.blob_key, o.size, o.oid
  FROM lfs_links l JOIN lfs_objects o ON o.id = l.object_id WHERE l.repo_id = rid
  ORDER BY 1, 2;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_export_may(uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_create_export(uuid, text[], timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_create_export(uuid, text[], timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_exports(uuid, uuid, timestamptz, uuid, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_exports(uuid, uuid, timestamptz, uuid, int) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_part(uuid, uuid, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_part(uuid, uuid, int) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_parts(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_parts(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_delete_export(uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_delete_export(uuid, uuid, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_claim(timestamptz, interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_claim(timestamptz, interval) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_renew(uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_renew(uuid, uuid, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_units(uuid, uuid, jsonb) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_units(uuid, uuid, jsonb) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_parts_done(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_parts_done(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_has_blob(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_has_blob(uuid, text) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_part_done(uuid, uuid, int, text, bigint, text, int, jsonb, jsonb, text[], timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_part_done(uuid, uuid, int, text, bigint, text, int, jsonb, jsonb, text[], timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_finish(uuid, uuid, timestamptz, interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_finish(uuid, uuid, timestamptz, interval) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_release(uuid, uuid, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_release(uuid, uuid, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_sweep(timestamptz, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_sweep(timestamptz, int) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_swept(uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_swept(uuid, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_who(uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_export_was(uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_export_org(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_org(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_roles(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_roles(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_members(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_members(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_teams(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_teams(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_repos(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_repos(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_repo(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_repo(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_labels(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_labels(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_milestones(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_milestones(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_issues(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_issues(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_comments(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_comments(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_events(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_events(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_refs(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_refs(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_reactions(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_reactions(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_reviews(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_reviews(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_review_comments(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_review_comments(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_releases(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_releases(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_files(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_files(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_export_files(uuid);
DROP FUNCTION hagane_export_releases(uuid);
DROP FUNCTION hagane_export_review_comments(uuid);
DROP FUNCTION hagane_export_reviews(uuid);
DROP FUNCTION hagane_export_reactions(uuid);
DROP FUNCTION hagane_export_refs(uuid);
DROP FUNCTION hagane_export_events(uuid);
DROP FUNCTION hagane_export_comments(uuid);
DROP FUNCTION hagane_export_issues(uuid);
DROP FUNCTION hagane_export_milestones(uuid);
DROP FUNCTION hagane_export_labels(uuid);
DROP FUNCTION hagane_export_repo(uuid);
DROP FUNCTION hagane_export_repos(uuid);
DROP FUNCTION hagane_export_teams(uuid);
DROP FUNCTION hagane_export_members(uuid);
DROP FUNCTION hagane_export_roles(uuid);
DROP FUNCTION hagane_export_org(uuid);
DROP FUNCTION hagane_export_was(uuid);
DROP FUNCTION hagane_export_who(uuid);
DROP FUNCTION hagane_export_swept(uuid, timestamptz);
DROP FUNCTION hagane_export_sweep(timestamptz, int);
DROP FUNCTION hagane_export_release(uuid, uuid, text, timestamptz);
DROP FUNCTION hagane_export_finish(uuid, uuid, timestamptz, interval);
DROP FUNCTION hagane_export_part_done(uuid, uuid, int, text, bigint, text, int, jsonb, jsonb, text[], timestamptz);
DROP FUNCTION hagane_export_has_blob(uuid, text);
DROP FUNCTION hagane_export_parts_done(uuid);
DROP FUNCTION hagane_export_units(uuid, uuid, jsonb);
DROP FUNCTION hagane_export_renew(uuid, uuid, timestamptz);
DROP FUNCTION hagane_export_claim(timestamptz, interval);
DROP FUNCTION hagane_delete_export(uuid, uuid, timestamptz);
DROP FUNCTION hagane_export_parts(uuid, uuid);
DROP FUNCTION hagane_export_part(uuid, uuid, int);
DROP FUNCTION hagane_exports(uuid, uuid, timestamptz, uuid, int);
DROP FUNCTION hagane_create_export(uuid, text[], timestamptz);
DROP FUNCTION hagane_export_may(uuid);
DROP TABLE org_export_blobs;
DROP TABLE org_export_parts;
DROP TABLE org_exports;
