-- +goose Up
-- The export of direct conversations for a legal hold (E4,
-- docs/design/org-export.md): an enterprise's, not an org's, asked for by
-- those who place holds (enterprise.holds.write), with a reason, of the
-- direct conversations the hold keeps. It is an org export's job, with the
-- same parts, lease, retries, keeping and sweeping; kind 'direct' has no org.

ALTER TABLE org_exports ALTER COLUMN org_id DROP NOT NULL;
ALTER TABLE org_exports
  ADD COLUMN kind text NOT NULL DEFAULT 'org' CHECK (kind IN ('org', 'direct')),
  ADD COLUMN hold_id uuid REFERENCES legal_holds(id),
  ADD COLUMN reason text NOT NULL DEFAULT '' CHECK (length(reason) <= 1000),
  -- Whose direct conversations: the principals the hold keeps.
  ADD COLUMN custodians uuid[] NOT NULL DEFAULT '{}',
  ADD CONSTRAINT org_exports_kind CHECK ((kind = 'org') = (org_id IS NOT NULL)),
  ADD CONSTRAINT org_exports_direct CHECK (kind = 'org' OR (hold_id IS NOT NULL AND reason <> ''
    AND cardinality(custodians) BETWEEN 1 AND 100));
-- One export of direct conversations at a time per enterprise.
CREATE UNIQUE INDEX org_exports_one_direct ON org_exports (enterprise_id) WHERE kind = 'direct' AND state IN ('queued', 'running');
CREATE INDEX org_exports_hold ON org_exports (hold_id, created_at DESC, id DESC) WHERE hold_id IS NOT NULL;

-- +goose StatementBegin
CREATE FUNCTION hagane_hold_export_may(eid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT eid = hagane_current_enterprise()
    AND coalesce('enterprise.holds.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)), false)
$$;

-- Queues an export of the direct conversations hold hid keeps. A user hold
-- keeps its user's: custodians is empty, or that login. An enterprise hold
-- keeps everyone's: custodians names whose (1 to 100). An org or repo hold
-- keeps no direct conversation. problem is '' or forbidden, no_hold,
-- released, scope, custodians, unknown:<login>, not_held:<login> or busy.
CREATE FUNCTION hagane_create_hold_export(eid uuid, hid uuid, why text, logins text[], now_at timestamptz,
  OUT export_id uuid, OUT problem text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  h legal_holds;
  l text;
  pid uuid;
  ids uuid[] := '{}';
BEGIN
  problem := '';
  IF NOT hagane_hold_export_may(eid) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  SELECT * INTO h FROM legal_holds WHERE id = hid AND enterprise_id = eid;
  IF NOT FOUND THEN
    problem := 'no_hold';
    RETURN;
  ELSIF h.released_at IS NOT NULL THEN
    problem := 'released';
    RETURN;
  ELSIF h.scope NOT IN ('enterprise', 'user') THEN
    problem := 'scope';
    RETURN;
  END IF;
  IF h.scope = 'user' AND cardinality(coalesce(logins, '{}')) = 0 THEN
    ids := ARRAY[h.principal_id];
  END IF;
  FOREACH l IN ARRAY coalesce(logins, '{}') LOOP
    SELECT p.id INTO pid FROM principals p WHERE p.enterprise_id = eid AND lower(p.login) = lower(l) AND p.kind = 'user';
    IF pid IS NULL THEN
      problem := 'unknown:' || l;
      RETURN;
    ELSIF h.scope = 'user' AND pid IS DISTINCT FROM h.principal_id THEN
      problem := 'not_held:' || l;
      RETURN;
    END IF;
    IF NOT pid = ANY(ids) THEN
      ids := ids || pid;
    END IF;
  END LOOP;
  IF cardinality(ids) NOT BETWEEN 1 AND 100 THEN
    problem := 'custodians';
    RETURN;
  END IF;
  INSERT INTO org_exports (enterprise_id, kind, hold_id, reason, custodians, requested_by, not_before, created_at)
  VALUES (eid, 'direct', hid, why, ids, hagane_current_principal(), now_at, now_at)
  ON CONFLICT (enterprise_id) WHERE kind = 'direct' AND state IN ('queued', 'running') DO NOTHING
  RETURNING id INTO export_id;
  IF export_id IS NULL THEN
    problem := 'busy';
  END IF;
END $$;

-- The hold's exports, newest first, for those who read holds.
CREATE FUNCTION hagane_hold_exports(eid uuid, hid uuid, xid uuid, lim int)
RETURNS TABLE (id uuid, state text, reason text, custodians text[], requested_by uuid, created_at timestamptz, started_at timestamptz,
  finished_at timestamptz, expires_at timestamptz, deleted_at timestamptz, error text, units int, units_done int,
  parts int, bytes bigint, counts jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT x.id, x.state, x.reason,
    (SELECT array_agg(p.login ORDER BY lower(p.login)) FROM principals p WHERE p.id = ANY(x.custodians)),
    x.requested_by, x.created_at, x.started_at, x.finished_at, x.expires_at, x.deleted_at, x.error,
    coalesce(jsonb_array_length(x.units), 0), coalesce(p.last_unit + 1, 0), coalesce(p.parts, 0), coalesce(p.bytes, 0),
    coalesce(p.counts, '{}')
  FROM org_exports x
  LEFT JOIN LATERAL (
    SELECT count(*)::int AS parts, sum(pt.size)::bigint AS bytes, max(pt.last_unit) AS last_unit,
      (SELECT jsonb_object_agg(k, s) FROM (SELECT c.key AS k, sum(c.value::bigint) AS s FROM org_export_parts pp,
        jsonb_each_text(pp.counts->'counts') c WHERE pp.export_id = x.id GROUP BY c.key) t) AS counts
    FROM org_export_parts pt WHERE pt.export_id = x.id
  ) p ON true
  WHERE x.kind = 'direct' AND x.enterprise_id = eid AND x.hold_id = hid AND (xid IS NULL OR x.id = xid)
    AND eid = hagane_current_enterprise()
    AND coalesce('enterprise.holds.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)), false)
  ORDER BY x.created_at DESC, x.id DESC LIMIT lim
$$;

-- A finished export's part, for those who place holds: whoever downloads
-- one reads other people's direct conversations.
CREATE FUNCTION hagane_hold_export_part(eid uuid, hid uuid, xid uuid, n_ int) RETURNS TABLE (key text, size bigint, sha256 text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.key, p.size, p.sha256 FROM org_export_parts p JOIN org_exports x ON x.id = p.export_id
  WHERE x.kind = 'direct' AND x.enterprise_id = eid AND x.hold_id = hid AND x.id = xid AND p.n = n_ AND x.state = 'finished'
    AND hagane_hold_export_may(eid)
$$;

CREATE FUNCTION hagane_hold_export_parts(eid uuid, hid uuid, xid uuid) RETURNS TABLE (n int, size bigint, sha256 text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.n, p.size, p.sha256 FROM org_export_parts p JOIN org_exports x ON x.id = p.export_id
  WHERE x.kind = 'direct' AND x.enterprise_id = eid AND x.hold_id = hid AND x.id = xid AND x.state = 'finished'
    AND eid = hagane_current_enterprise()
    AND coalesce('enterprise.holds.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)), false)
  ORDER BY p.n
$$;

CREATE FUNCTION hagane_delete_hold_export(eid uuid, hid uuid, xid uuid, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_hold_export_may(eid) THEN
    RETURN false;
  END IF;
  UPDATE org_exports SET state = 'deleted', deleted_at = now_at, deleted_by = hagane_current_principal(), lease = NULL, leased_until = NULL
  WHERE kind = 'direct' AND enterprise_id = eid AND hold_id = hid AND id = xid AND state <> 'deleted';
  RETURN FOUND;
END $$;

-- The worker's: an export of direct conversations has no org.
DROP FUNCTION hagane_export_claim(timestamptz, interval);
CREATE FUNCTION hagane_export_claim(now_at timestamptz, lasts interval)
RETURNS TABLE (id uuid, lease uuid, org_id uuid, org text, enterprise_id uuid, include text[], units jsonb, attempts int,
  created_at timestamptz, kind text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY WITH due AS (
    SELECT x.id FROM org_exports x LEFT JOIN orgs o ON o.id = x.org_id
    WHERE x.state IN ('queued', 'running') AND (x.kind = 'direct' OR o.deleted_at IS NULL) AND x.not_before <= now_at
      AND (x.leased_until IS NULL OR x.leased_until < now_at)
    ORDER BY x.not_before LIMIT 1 FOR UPDATE OF x SKIP LOCKED
  )
  UPDATE org_exports x SET lease = gen_random_uuid(), leased_until = now_at + lasts, attempts = x.attempts + 1,
    state = 'running', started_at = coalesce(x.started_at, now_at)
  FROM due WHERE x.id = due.id
  RETURNING x.id, x.lease, coalesce(x.org_id, '00000000-0000-0000-0000-000000000000'),
    coalesce((SELECT o.login FROM orgs o WHERE o.id = x.org_id), ''), x.enterprise_id, x.include, x.units, x.attempts, x.created_at, x.kind;
END $$;

-- hold.json: the hold, and what was asked for and why.
CREATE FUNCTION hagane_export_hold(xid uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN (SELECT jsonb_strip_nulls(jsonb_build_object(
    'hold', jsonb_build_object('id', h.id, 'scope', h.scope, 'user', hagane_export_who(h.principal_id), 'reason', h.reason,
      'created_by', hagane_export_who(h.created_by), 'created_at', h.created_at),
    'reason', x.reason, 'requested_by', hagane_export_who(x.requested_by), 'created_at', x.created_at,
    'custodians', (SELECT jsonb_agg(hagane_export_who(c) ORDER BY hagane_export_who(c)) FROM unnest(x.custodians) c)))
  FROM org_exports x JOIN legal_holds h ON h.id = x.hold_id WHERE x.id = xid AND x.kind = 'direct');
END $$;

-- The enterprise's direct conversations that any custodian is or was in,
-- deleted ones too: a hold keeps them.
CREATE FUNCTION hagane_export_direct_conversations(xid uuid) RETURNS TABLE (id uuid, j jsonb)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT c.id, jsonb_strip_nulls(jsonb_build_object('id', c.id, 'kind', c.kind,
    'created_by', hagane_export_who(c.created_by), 'created_at', c.created_at, 'archived_at', c.archived_at,
    'deleted_at', c.deleted_at, 'deleted_by', hagane_export_who(c.deleted_by),
    'members', (SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('login', hagane_export_who(m.principal_id), 'role', m.role,
        'joined_at', m.joined_at, 'added_by', hagane_export_who(m.added_by))) ORDER BY m.joined_at, 1)
      FROM conversation_members m WHERE m.conversation_id = c.id),
    'left', (SELECT jsonb_agg(jsonb_build_object('login', hagane_export_who(d.principal_id), 'joined_at', d.joined_at,
        'left_at', d.left_at) ORDER BY d.left_at, 1)
      FROM conversation_departures d WHERE d.conversation_id = c.id)))
  FROM conversations c JOIN org_exports x ON x.id = xid AND x.kind = 'direct'
  WHERE c.kind = 'direct' AND c.enterprise_id = x.enterprise_id
    AND EXISTS (SELECT 1 FROM hagane_chat_people(c.id) p(pid) WHERE p.pid = ANY(x.custodians))
  ORDER BY c.created_at, c.id;
END $$;

-- A direct conversation's messages, deleted ones too, with who deleted
-- them, and every edit.
CREATE FUNCTION hagane_export_direct_messages(cid uuid) RETURNS SETOF jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT jsonb_strip_nulls(jsonb_build_object('id', m.id, 'author', hagane_export_who(m.author_id),
    'on_behalf_of', hagane_export_who(m.on_behalf_of), 'body', m.body, 'reply_to', m.reply_to, 'notice', nullif(m.notice, false),
    'notice_data', m.notice_data, 'created_at', m.created_at, 'edited_at', m.edited_at,
    'deleted_at', m.deleted_at, 'deleted_by', hagane_export_who(m.deleted_by),
    'edits', (SELECT jsonb_agg(jsonb_build_object('body', e.body, 'replaced_at', e.replaced_at) ORDER BY e.replaced_at, e.id)
      FROM chat_message_edits e WHERE e.message_id = m.id),
    'reactions', (SELECT jsonb_agg(jsonb_build_object('content', x.content, 'by', hagane_export_who(x.principal_id), 'at', x.created_at)
      ORDER BY x.created_at, x.content) FROM chat_reactions x WHERE x.message_id = m.id)))
  FROM chat_messages m WHERE m.conversation_id = cid ORDER BY m.pos, m.id;
END $$;

-- Their files, unlinked ones too.
CREATE FUNCTION hagane_export_direct_files(xid uuid) RETURNS TABLE (kind text, j jsonb, blob_key text, size bigint, sha256 text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT 'attachments'::text, jsonb_strip_nulls(jsonb_build_object('id', t.id, 'conversation', t.conversation_id,
      'name', t.name, 'content_type', t.content_type, 'size', t.size, 'uploader', hagane_export_who(t.uploader_id), 'created_at', t.created_at,
      'unlinked_at', t.unlinked_at,
      'messages', (SELECT jsonb_agg(l.chat_message_id ORDER BY l.chat_message_id) FROM attachment_links l
        WHERE l.attachment_id = t.id AND l.chat_message_id IS NOT NULL))), t.blob_key, t.size, ''::text
  FROM attachments t JOIN hagane_export_direct_conversations(xid) c ON c.id = t.conversation_id
  ORDER BY t.created_at, t.id;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_hold_export_may(uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_create_hold_export(uuid, uuid, text, text[], timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_create_hold_export(uuid, uuid, text, text[], timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_hold_exports(uuid, uuid, uuid, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_hold_exports(uuid, uuid, uuid, int) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_hold_export_part(uuid, uuid, uuid, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_hold_export_part(uuid, uuid, uuid, int) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_hold_export_parts(uuid, uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_hold_export_parts(uuid, uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_delete_hold_export(uuid, uuid, uuid, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_delete_hold_export(uuid, uuid, uuid, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_claim(timestamptz, interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_claim(timestamptz, interval) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_hold(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_hold(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_direct_conversations(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_direct_conversations(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_direct_messages(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_direct_messages(uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_export_direct_files(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_direct_files(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_export_direct_files(uuid);
DROP FUNCTION hagane_export_direct_messages(uuid);
DROP FUNCTION hagane_export_direct_conversations(uuid);
DROP FUNCTION hagane_export_hold(uuid);
DROP FUNCTION hagane_delete_hold_export(uuid, uuid, uuid, timestamptz);
DROP FUNCTION hagane_hold_export_parts(uuid, uuid, uuid);
DROP FUNCTION hagane_hold_export_part(uuid, uuid, uuid, int);
DROP FUNCTION hagane_hold_exports(uuid, uuid, uuid, int);
DROP FUNCTION hagane_create_hold_export(uuid, uuid, text, text[], timestamptz);
DROP FUNCTION hagane_hold_export_may(uuid);
DROP FUNCTION hagane_export_claim(timestamptz, interval);
DELETE FROM org_exports WHERE kind = 'direct';
DROP INDEX org_exports_hold;
DROP INDEX org_exports_one_direct;
ALTER TABLE org_exports DROP CONSTRAINT org_exports_direct, DROP CONSTRAINT org_exports_kind,
  DROP COLUMN custodians, DROP COLUMN reason, DROP COLUMN hold_id, DROP COLUMN kind;
ALTER TABLE org_exports ALTER COLUMN org_id SET NOT NULL;
-- +goose StatementBegin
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_export_claim(timestamptz, interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_export_claim(timestamptz, interval) TO hagane_app;
