-- +goose Up
-- Security, numbers and the chain after a restore
-- (docs/design/backup-restore.md §5–§7; #11 slice 3). Reconcile, as the
-- worker:
--   - signs everyone out (hagane_restore_sign_out);
--   - replays the security decisions the saved tail recorded after the cut
--     (hagane_restore_replay), each audited as system.restore.replayed,
--     naming the record it replays;
--   - moves every counter past what was handed out after the cut
--     (hagane_restore_numbers, hagane_restore_sequences);
--   - appends one system.restore record to each enterprise's chain
--     (hagane_restore_chain). It links to the head at the cut, and takes the
--     seq after everything the tail and the anchors had, so no seq means two
--     records; the verifier accepts that one jump, and no other.
--
-- signing_key_floors is the oldest OpenBao Transit key version still
-- published, per purpose: retiring every key (rotate-signing-key
-- --retire-all) raises it to the newest.

CREATE TABLE signing_key_floors (
  purpose     text PRIMARY KEY,
  min_version integer NOT NULL CHECK (min_version >= 1)
);
ALTER TABLE signing_key_floors ENABLE ROW LEVEL SECURITY;
CREATE POLICY signing_key_floors_read ON signing_key_floors FOR SELECT USING (true);
GRANT SELECT ON signing_key_floors TO hagane_app;

-- Raises purpose's floor to v; the worker's (rotate-signing-key and
-- reconcile run as it).
-- +goose StatementBegin
CREATE FUNCTION hagane_set_signing_key_floor(purpose_ text, v integer) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO signing_key_floors AS f (purpose, min_version) VALUES (purpose_, v)
  ON CONFLICT (purpose) DO UPDATE SET min_version = greatest(f.min_version, excluded.min_version);
END $$;
-- +goose StatementEnd

-- 00028's, again: a system.restore record, in reconcile's transaction
-- (hagane.audit_restore), keeps the seq it was given, past the head.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_chain() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  last_seq bigint;
  last_hash bytea;
BEGIN
  IF NEW.credential_id IS NOT NULL THEN
    NEW.run := coalesce((SELECT c.run FROM credentials c WHERE c.id = NEW.credential_id), '');
  ELSE
    NEW.run := '';
  END IF;
  -- One insert per enterprise at a time, until the transaction ends.
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_audit:' || NEW.enterprise_id::text, 0));
  SELECT seq, hash INTO last_seq, last_hash FROM audit_log WHERE enterprise_id = NEW.enterprise_id ORDER BY seq DESC LIMIT 1;
  IF last_seq IS NULL THEN
    SELECT seq, hash INTO last_seq, last_hash FROM audit_chain_starts WHERE enterprise_id = NEW.enterprise_id;
  END IF;
  IF NOT (current_setting('hagane.audit_restore', true) = 'on' AND NEW.event = 'system.restore'
          AND NEW.seq IS NOT NULL AND NEW.seq > coalesce(last_seq, 0)) THEN
    NEW.seq := coalesce(last_seq, 0) + 1;
  END IF;
  NEW.prev_hash := coalesce(last_hash, '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea);
  NEW.hash := hagane_audit_hash(NEW.prev_hash, NEW);
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- 00020's, again: a system.restore record may skip seqs; nothing else may.
DROP FUNCTION hagane_audit_verify(uuid, bigint);
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_verify(eid uuid, from_seq bigint,
  OUT checked bigint, OUT anchors_checked bigint, OUT broken_at bigint, OUT last_seq bigint, OUT last_hash bytea,
  OUT first_seq bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r audit_log;
  prev bytea;
  anchor bytea;
  start audit_chain_starts;
  want bigint := greatest(from_seq, 1);
BEGIN
  checked := 0;
  anchors_checked := 0;
  IF eid IS DISTINCT FROM hagane_current_enterprise() AND hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  SELECT * INTO start FROM audit_chain_starts WHERE enterprise_id = eid;
  IF start.seq IS NOT NULL AND want <= start.seq + 1 THEN
    want := start.seq + 1;
    prev := start.hash;
  ELSIF want > 1 THEN
    SELECT hash INTO prev FROM audit_log WHERE enterprise_id = eid AND seq < want ORDER BY seq DESC LIMIT 1;
    IF NOT FOUND THEN
      broken_at := want - 1;
      RETURN;
    END IF;
    -- Starting just past a restore's jump: it begins at the record after.
    SELECT seq + 1 INTO want FROM audit_log WHERE enterprise_id = eid AND seq < want ORDER BY seq DESC LIMIT 1;
  ELSE
    prev := '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea;
  END IF;
  first_seq := want;
  FOR r IN SELECT * FROM audit_log WHERE enterprise_id = eid AND seq >= want ORDER BY seq LOOP
    IF r.seq > want AND r.event = 'system.restore' AND r.actor_kind = 'system' AND r.operation = 'restore' THEN
      want := r.seq;
    END IF;
    IF r.seq <> want OR r.prev_hash <> prev OR r.hash <> hagane_audit_hash(prev, r) THEN
      broken_at := least(r.seq, want);
      RETURN;
    END IF;
    SELECT hash INTO anchor FROM audit_anchors WHERE enterprise_id = eid AND seq = r.seq;
    IF FOUND THEN
      IF anchor <> r.hash THEN
        broken_at := r.seq;
        RETURN;
      END IF;
      anchors_checked := anchors_checked + 1;
    END IF;
    checked := checked + 1;
    last_seq := r.seq;
    last_hash := r.hash;
    prev := r.hash;
    want := want + 1;
  END LOOP;
  -- An anchor past the last record means records were removed from the end.
  IF EXISTS (SELECT 1 FROM audit_anchors WHERE enterprise_id = eid AND seq >= want) THEN
    broken_at := want;
  END IF;
END $$;
-- +goose StatementEnd

-- Ends every browser session: everyone signs in again. Returns how many.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_sign_out(at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE credentials SET revoked_at = at WHERE kind = 'session' AND revoked_at IS NULL;
  GET DIAGNOSTICS n = ROW_COUNT;
  IF n > 0 THEN
    PERFORM pg_notify('hagane_authz', '{"all":true}');
  END IF;
  RETURN n;
END $$;
-- +goose StatementEnd

-- Moves each repo's issue and pull request number to at least last.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_numbers(repos_ uuid[], lasts bigint[]) RETURNS TABLE (repo_id uuid, was bigint, now_ bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  WITH want AS (SELECT w.r, max(w.l) AS l FROM unnest(repos_, lasts) w(r, l) JOIN repos x ON x.id = w.r GROUP BY w.r),
  old AS (SELECT w.r, coalesce(n.last, 0) AS was, w.l FROM want w LEFT JOIN issue_numbers n ON n.repo_id = w.r
          WHERE w.l > coalesce(n.last, 0)),
  up AS (INSERT INTO issue_numbers AS n (repo_id, last) SELECT o.r, o.l FROM old o
         ON CONFLICT (repo_id) DO UPDATE SET last = greatest(n.last, excluded.last) RETURNING n.repo_id, n.last)
  SELECT u.repo_id, o.was, u.last FROM up u JOIN old o ON o.r = u.repo_id;
END $$;
-- +goose StatementEnd

-- Moves every sequence past what was handed out: to the tail's value
-- (names, lasts) where it is ahead, or, with no tail (names NULL), by gap.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_sequences(names text[], lasts bigint[], gap bigint) RETURNS TABLE (name text, was bigint, now_ bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE s record; target bigint;
BEGIN
  PERFORM hagane_worker_only();
  FOR s IN SELECT q.sequencename::text AS n, coalesce(q.last_value, 0) AS v FROM pg_sequences q
           WHERE q.schemaname = 'public' ORDER BY 1 LOOP
    IF names IS NULL THEN
      target := s.v + gap;
    ELSE
      SELECT max(w.l) INTO target FROM unnest(names, lasts) w(n, l) WHERE w.n = s.n;
    END IF;
    IF target IS NOT NULL AND target > s.v THEN
      PERFORM setval(format('public.%I', s.n)::regclass, target);
      name := s.n; was := s.v; now_ := target;
      RETURN NEXT;
    END IF;
  END LOOP;
END $$;
-- +goose StatementEnd

-- Appends enterprise eid's system.restore record at seq_, linked to its
-- head. Returns the record's seq and hash.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_chain(eid uuid, seq_ bigint, detail_ jsonb, at timestamptz, OUT seq bigint, OUT hash bytea)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  PERFORM set_config('hagane.audit_restore', 'on', true);
  INSERT INTO audit_log (enterprise_id, seq, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (eid, seq_, at, 'system.restore', 'restore', 'restore', 'system', 'enterprise:' || eid, detail_)
  RETURNING audit_log.seq, audit_log.hash INTO seq, hash;
  PERFORM set_config('hagane.audit_restore', 'off', true);
END $$;
-- +goose StatementEnd

-- The identity providers with a SCIM token: each is to be asked for a
-- full sync, which settles membership whatever the tail says.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_scim_providers() RETURNS TABLE (enterprise text, provider text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT DISTINCT e.slug, ip.slug FROM scim_tokens t JOIN identity_providers ip ON ip.id = t.provider_id
    JOIN enterprises e ON e.id = ip.enterprise_id WHERE ip.disabled_at IS NULL ORDER BY 1, 2;
END $$;
-- +goose StatementEnd

-- The records of this cut's restores already in the chain, and those
-- already replayed, so that reconcile run again does each once.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_done_records(cut_ text) RETURNS TABLE (enterprise_id uuid, event text, seq bigint, head bigint, replays bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
#variable_conflict use_column
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  WITH r AS (SELECT a.enterprise_id, a.seq, (a.detail->'head'->>'seq')::bigint AS head FROM audit_log a
             WHERE a.event = 'system.restore' AND a.detail->>'cut' = cut_)
  SELECT r.enterprise_id, 'system.restore'::text, r.seq, r.head, NULL::bigint FROM r
  UNION ALL
  SELECT a.enterprise_id, a.event, a.seq, NULL, (a.detail->'replays'->>'seq')::bigint FROM audit_log a JOIN r ON r.enterprise_id = a.enterprise_id
  WHERE a.event = 'system.restore.replayed' AND a.seq > r.seq;
END $$;
-- +goose StatementEnd

-- A principal of enterprise eid by login, deleted or not.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_principal(eid uuid, login_ text) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id FROM principals p WHERE p.enterprise_id = eid AND lower(p.login) = lower(login_)
  ORDER BY p.deleted_at NULLS FIRST LIMIT 1
$$;
-- +goose StatementEnd

-- Re-applies one security decision the saved tail recorded after the cut,
-- as the system's restore, and audits it naming the record. outcome is
-- applied, unchanged, cannot: <why>, or '' for a record that isn't a
-- security decision (nothing is written). gitdb_action and gitdb_ref are
-- what reconcile must do in gitdb too: revoke_ssh_key, disable_ssh_ca,
-- purge_repo, erase_user or erase_org, with gitdb's id or org.
-- +goose StatementBegin
CREATE FUNCTION hagane_restore_replay(rec jsonb, at timestamptz) RETURNS TABLE (outcome text, gitdb_action text, gitdb_ref text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ev   text := rec->>'event';
  res  text := coalesce(rec->>'resource', '');
  d    jsonb := coalesce(rec->'detail', '{}');
  eid  uuid := (rec->>'enterprise_id')::uuid;
  oid  uuid := (rec->>'org_id')::uuid;
  kind text := split_part(res, ':', 1);
  rid  text := substr(res, length(split_part(res, ':', 1)) + 2);
  pid  uuid;
  x    uuid;
  n    bigint := 0;
  g    bigint;
  out_ text := 'applied';
  ga   text := '';
  gr   text := '';
BEGIN
  PERFORM hagane_worker_only();
  CASE
  WHEN ev IN ('user.token.revoked', 'agent.token.revoked', 'bot.token.revoked', 'user.session.revoked') THEN
    UPDATE credentials SET revoked_at = at WHERE id = (coalesce(d->>'token_id', d->>'session_id'))::uuid AND revoked_at IS NULL;
    GET DIAGNOSTICS n = ROW_COUNT;
  WHEN ev = 'user.sessions.revoked' THEN
    out_ := 'unchanged'; -- every session is signed out anyway
  WHEN ev = 'security.credential.revoked' AND kind = 'credential' THEN
    IF d->>'kind' = 'ssh_key' THEN
      UPDATE user_ssh_keys SET deleted_at = at WHERE id = rid::uuid AND deleted_at IS NULL RETURNING gitdb_id INTO g;
      GET DIAGNOSTICS n = ROW_COUNT;
      IF g IS NOT NULL THEN ga := 'revoke_ssh_key'; gr := g::text; END IF;
    ELSE
      UPDATE credentials SET revoked_at = at WHERE id = rid::uuid AND revoked_at IS NULL;
      GET DIAGNOSTICS n = ROW_COUNT;
    END IF;
  WHEN ev = 'token.approval.revoked' AND kind = 'token_approval' THEN
    UPDATE token_approvals SET state = 'revoked', decided_by = NULL, decided_at = at WHERE id = rid::uuid AND state <> 'revoked';
    GET DIAGNOSTICS n = ROW_COUNT;
  WHEN ev IN ('agent.deleted', 'bot.deleted') AND kind = 'principal' THEN
    pid := rid::uuid;
    UPDATE principals SET deleted_at = at, gitdb_issuer = NULL, spiffe_id = NULL WHERE id = pid AND deleted_at IS NULL;
    GET DIAGNOSTICS n = ROW_COUNT;
    UPDATE credentials SET revoked_at = at WHERE principal_id = pid AND revoked_at IS NULL;
    DELETE FROM team_members WHERE principal_id = pid;
    DELETE FROM repo_grants WHERE principal_id = pid;
    DELETE FROM org_members WHERE principal_id = pid;
  WHEN (ev = 'scim.user.deleted' OR (ev = 'scim.user.updated' AND d->>'change' = 'deactivated')) AND kind = 'principal' THEN
    IF hagane_scim_set_active(rid::uuid, false, at) = 'deactivated' THEN n := 1; END IF;
    IF ev = 'scim.user.deleted' THEN
      DELETE FROM scim_users WHERE principal_id = rid::uuid;
    END IF;
  WHEN ev IN ('scim.group.updated', 'scim.group.deleted') THEN
    out_ := 'cannot: the record doesn''t say which members changed; the identity provider''s full sync settles it';
  WHEN ev = 'org.member.removed' AND kind = 'principal' AND oid IS NOT NULL THEN
    pid := rid::uuid;
    DELETE FROM org_members WHERE org_id = oid AND principal_id = pid;
    GET DIAGNOSTICS n = ROW_COUNT;
    DELETE FROM team_members m USING teams t WHERE t.id = m.team_id AND t.org_id = oid AND m.principal_id = pid;
    DELETE FROM repo_grants r USING repos x WHERE x.id = r.repo_id AND x.org_id = oid AND r.principal_id = pid;
  WHEN ev = 'team.member.removed' AND kind = 'team' THEN
    IF d ? 'principal' THEN
      DELETE FROM team_members WHERE team_id = rid::uuid AND principal_id = (d->>'principal')::uuid;
      GET DIAGNOSTICS n = ROW_COUNT;
    ELSE
      out_ := 'cannot: the record doesn''t say who was removed (written before 00211)';
    END IF;
  WHEN ev = 'repo.collaborator.removed' AND kind = 'repo' THEN
    pid := hagane_restore_principal(eid, d->>'login');
    DELETE FROM repo_grants WHERE repo_id = rid::uuid AND principal_id = pid;
    GET DIAGNOSTICS n = ROW_COUNT;
  WHEN ev = 'project.collaborator.removed' AND kind = 'project' THEN
    pid := hagane_restore_principal(eid, d->>'collaborator');
    DELETE FROM project_collaborators WHERE project_id = rid::uuid AND principal_id = pid;
    GET DIAGNOSTICS n = ROW_COUNT;
  WHEN ev = 'security.frozen' AND res <> '' THEN
    IF kind = 'principal' AND oid IS NOT NULL THEN
      INSERT INTO org_freezes (enterprise_id, org_id, principal_id, credential_id, frozen_at, reason)
      SELECT eid, oid, rid::uuid, (d->>'credential_id')::uuid, at, left(coalesce(d->>'reason', ''), 1024)
      WHERE NOT EXISTS (SELECT 1 FROM org_freezes f WHERE f.org_id = oid AND f.principal_id = rid::uuid
                        AND f.credential_id IS NOT DISTINCT FROM (d->>'credential_id')::uuid);
      GET DIAGNOSTICS n = ROW_COUNT;
    ELSIF kind = 'principal' AND d ? 'credential_id' THEN
      x := (d->>'credential_id')::uuid;
      UPDATE credentials SET frozen_at = at, frozen_reason = coalesce(d->>'reason', '') WHERE id = x AND frozen_at IS NULL;
      GET DIAGNOSTICS n = ROW_COUNT;
      IF n = 0 THEN
        UPDATE user_ssh_keys SET frozen_at = at, frozen_reason = coalesce(d->>'reason', '') WHERE id = x AND frozen_at IS NULL;
        GET DIAGNOSTICS n = ROW_COUNT;
      END IF;
    ELSIF kind = 'principal' THEN
      UPDATE principals SET frozen_at = at, frozen_reason = coalesce(d->>'reason', '') WHERE id = rid::uuid AND frozen_at IS NULL;
      GET DIAGNOSTICS n = ROW_COUNT;
    ELSIF kind = 'credential' THEN
      UPDATE credentials SET frozen_at = at, frozen_reason = 'Frozen by the ' || coalesce(d->>'rule', '') || ' rule.'
      WHERE id = rid::uuid AND frozen_at IS NULL;
      GET DIAGNOSTICS n = ROW_COUNT;
    ELSIF kind = 'ssh_key' THEN
      UPDATE user_ssh_keys SET frozen_at = at, frozen_reason = 'Frozen by the ' || coalesce(d->>'rule', '') || ' rule.'
      WHERE id = rid::uuid AND frozen_at IS NULL;
      GET DIAGNOSTICS n = ROW_COUNT;
    ELSE
      out_ := 'cannot: an unknown resource';
    END IF;
  WHEN ev = 'enterprise.agentissuer.deleted' AND kind = 'agent_issuer' THEN
    DELETE FROM agent_issuers WHERE id = rid::uuid;
    GET DIAGNOSTICS n = ROW_COUNT;
  WHEN ev = 'spiffe.domain.deleted' AND kind = 'trust_domain' THEN
    DELETE FROM spiffe_trust_domains WHERE enterprise_id = eid AND name = rid;
    GET DIAGNOSTICS n = ROW_COUNT;
  WHEN ev = 'actions.trust.removed' AND kind = 'actions_trust' THEN
    pid := hagane_restore_principal(eid, split_part(rid, '/', 2));
    DELETE FROM actions_trust WHERE repo_id = split_part(rid, '/', 1)::uuid AND principal_id = pid;
    GET DIAGNOSTICS n = ROW_COUNT;
  WHEN ev = 'enterprise.sshca.removed' AND kind = 'ssh_ca' THEN
    UPDATE ssh_cas SET removed_at = at WHERE id = rid::uuid AND removed_at IS NULL RETURNING gitdb_id INTO g;
    GET DIAGNOSTICS n = ROW_COUNT;
    IF g IS NOT NULL THEN ga := 'disable_ssh_ca'; gr := g::text; END IF;
    PERFORM pg_notify('hagane_authz', '{"all":true}');
  WHEN ev = 'agent.wag.unbound' AND kind = 'principal' THEN
    DELETE FROM agent_wag_bindings WHERE principal_id = rid::uuid;
    GET DIAGNOSTICS n = ROW_COUNT;
    PERFORM hagane_revoke_wag(rid::uuid, at);
  WHEN ev = 'agent.wag.workspace.unbound' AND kind = 'wag_workspace' THEN
    DELETE FROM agent_wag_workspaces WHERE id = rid::uuid;
    GET DIAGNOSTICS n = ROW_COUNT;
  WHEN ev = 'user.sshkey.deleted' AND kind = 'ssh_key' THEN
    UPDATE user_ssh_keys SET deleted_at = at WHERE id = rid::uuid AND deleted_at IS NULL RETURNING gitdb_id INTO g;
    GET DIAGNOSTICS n = ROW_COUNT;
    IF g IS NOT NULL THEN ga := 'revoke_ssh_key'; gr := g::text; END IF;
  WHEN ev = 'repo.deploykey.deleted' AND kind = 'deploy_key' THEN
    UPDATE deploy_keys SET deleted_at = at WHERE id = rid::uuid AND deleted_at IS NULL RETURNING gitdb_id INTO g;
    GET DIAGNOSTICS n = ROW_COUNT;
    IF g IS NOT NULL THEN ga := 'revoke_ssh_key'; gr := g::text; END IF;
  WHEN ev = 'user.key.deleted' AND kind = 'signing_key' THEN
    UPDATE commit_signing_keys SET deleted_at = at WHERE id = rid::uuid AND deleted_at IS NULL;
    GET DIAGNOSTICS n = ROW_COUNT;
  WHEN ev IN ('enterprise.ipallowlist.updated', 'org.ipallowlist.updated') THEN
    -- The tail's last change of each list is replayed, as it stood then.
    DELETE FROM ip_allowlist_entries e WHERE e.enterprise_id = eid AND e.org_id IS NOT DISTINCT FROM oid;
    INSERT INTO ip_allowlist_entries (enterprise_id, org_id, cidr, created_at)
    SELECT eid, oid, c::cidr, at FROM jsonb_array_elements_text(coalesce(d->'cidrs', '[]')) c ON CONFLICT DO NOTHING;
    IF oid IS NULL THEN
      UPDATE enterprises SET ip_allowlist = coalesce((d->>'enabled')::boolean, false) WHERE id = eid;
    ELSE
      UPDATE orgs SET ip_allowlist = coalesce((d->>'enabled')::boolean, false) WHERE id = oid;
    END IF;
    n := 1;
    PERFORM pg_notify('hagane_authz', '{"all":true}');
  WHEN ev = 'user.block.added' THEN
    INSERT INTO chat_blocks (blocker_id, blocked_id, created_at)
    SELECT (rec->>'actor_id')::uuid, (d->>'principal')::uuid, at
    WHERE (rec->>'actor_id') IS NOT NULL AND d ? 'principal' ON CONFLICT DO NOTHING;
    GET DIAGNOSTICS n = ROW_COUNT;
  WHEN ev = 'override.ended' THEN
    UPDATE emergency_overrides SET ended_at = at WHERE id = (d->>'override')::uuid AND ended_at IS NULL;
    GET DIAGNOSTICS n = ROW_COUNT;
  WHEN ev = 'principal.purged' AND kind = 'principal' THEN
    UPDATE principals SET deleted_at = coalesce((d->>'deleted_at')::timestamptz, at) WHERE id = rid::uuid AND deleted_at IS NULL;
    IF hagane_purge_principal(rid::uuid, at) THEN n := 1; END IF;
    IF d->>'gitdb_id' IS NOT NULL THEN ga := 'erase_user'; gr := d->>'gitdb_id'; END IF;
  WHEN ev = 'repo.purged' AND d ? 'repo_id' THEN
    UPDATE repos SET deleted_at = coalesce((d->>'deleted_at')::timestamptz, at) WHERE id = (d->>'repo_id')::uuid AND deleted_at IS NULL;
    IF hagane_purge_repo((d->>'repo_id')::uuid, at) THEN n := 1; END IF;
    IF d->>'gitdb_id' IS NOT NULL THEN ga := 'purge_repo'; gr := d->>'gitdb_id'; END IF;
  WHEN ev = 'org.purged' AND d ? 'org_id' THEN
    UPDATE orgs SET deleted_at = coalesce((d->>'deleted_at')::timestamptz, at) WHERE id = (d->>'org_id')::uuid AND deleted_at IS NULL;
    IF hagane_purge_org((d->>'org_id')::uuid, at) THEN n := 1; END IF;
    IF d->>'gitdb_org' IS NOT NULL THEN ga := 'erase_org'; gr := d->>'gitdb_org'; END IF;
  ELSE
    RETURN QUERY SELECT ''::text, ''::text, ''::text;
    RETURN;
  END CASE;
  IF out_ = 'applied' AND n = 0 THEN
    out_ := 'unchanged';
  END IF;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (eid, oid, at, 'system.restore.replayed', 'restore', 'restore', 'system', res,
    jsonb_build_object('replays', jsonb_build_object('seq', (rec->>'seq')::bigint, 'event', ev, 'hash', rec->>'hash'),
                       'outcome', out_));
  RETURN QUERY SELECT out_, ga, gr;
EXCEPTION WHEN invalid_text_representation OR foreign_key_violation OR check_violation THEN
  RETURN QUERY SELECT 'cannot: ' || SQLERRM, ''::text, ''::text;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
DECLARE f text;
BEGIN
  FOREACH f IN ARRAY ARRAY['hagane_restore_sign_out(timestamptz)', 'hagane_restore_numbers(uuid[], bigint[])',
    'hagane_restore_sequences(text[], bigint[], bigint)', 'hagane_restore_chain(uuid, bigint, jsonb, timestamptz)',
    'hagane_restore_replay(jsonb, timestamptz)', 'hagane_set_signing_key_floor(text, integer)',
    'hagane_restore_scim_providers()', 'hagane_restore_done_records(text)'] LOOP
    EXECUTE 'REVOKE ALL ON FUNCTION ' || f || ' FROM PUBLIC';
    EXECUTE 'GRANT EXECUTE ON FUNCTION ' || f || ' TO hagane_app';
  END LOOP;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_restore_principal(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_audit_verify(uuid, bigint) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_set_signing_key_floor(text, integer);
DROP FUNCTION hagane_restore_replay(jsonb, timestamptz);
DROP FUNCTION hagane_restore_principal(uuid, text);
DROP FUNCTION hagane_restore_done_records(text);
DROP FUNCTION hagane_restore_scim_providers();
DROP FUNCTION hagane_restore_chain(uuid, bigint, jsonb, timestamptz);
DROP FUNCTION hagane_restore_sequences(text[], bigint[], bigint);
DROP FUNCTION hagane_restore_numbers(uuid[], bigint[]);
DROP FUNCTION hagane_restore_sign_out(timestamptz);
DROP FUNCTION hagane_audit_verify(uuid, bigint);
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_verify(eid uuid, from_seq bigint,
  OUT checked bigint, OUT anchors_checked bigint, OUT broken_at bigint, OUT last_seq bigint, OUT last_hash bytea,
  OUT first_seq bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r audit_log;
  prev bytea;
  anchor bytea;
  start audit_chain_starts;
  want bigint := greatest(from_seq, 1);
BEGIN
  checked := 0;
  anchors_checked := 0;
  IF eid IS DISTINCT FROM hagane_current_enterprise() AND hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  SELECT * INTO start FROM audit_chain_starts WHERE enterprise_id = eid;
  IF start.seq IS NOT NULL AND want <= start.seq + 1 THEN
    want := start.seq + 1;
    prev := start.hash;
  ELSIF want > 1 THEN
    SELECT hash INTO prev FROM audit_log WHERE enterprise_id = eid AND seq = want - 1;
    IF NOT FOUND THEN
      broken_at := want - 1;
      RETURN;
    END IF;
  ELSE
    prev := '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea;
  END IF;
  first_seq := want;
  FOR r IN SELECT * FROM audit_log WHERE enterprise_id = eid AND seq >= want ORDER BY seq LOOP
    IF r.seq <> want OR r.prev_hash <> prev OR r.hash <> hagane_audit_hash(prev, r) THEN
      broken_at := least(r.seq, want);
      RETURN;
    END IF;
    SELECT hash INTO anchor FROM audit_anchors WHERE enterprise_id = eid AND seq = r.seq;
    IF FOUND THEN
      IF anchor <> r.hash THEN
        broken_at := r.seq;
        RETURN;
      END IF;
      anchors_checked := anchors_checked + 1;
    END IF;
    checked := checked + 1;
    last_seq := r.seq;
    last_hash := r.hash;
    prev := r.hash;
    want := want + 1;
  END LOOP;
  IF EXISTS (SELECT 1 FROM audit_anchors WHERE enterprise_id = eid AND seq >= want) THEN
    broken_at := want;
  END IF;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_audit_verify(uuid, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_audit_verify(uuid, bigint) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_chain() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  last_seq bigint;
  last_hash bytea;
BEGIN
  IF NEW.credential_id IS NOT NULL THEN
    NEW.run := coalesce((SELECT c.run FROM credentials c WHERE c.id = NEW.credential_id), '');
  ELSE
    NEW.run := '';
  END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('hagane_audit:' || NEW.enterprise_id::text, 0));
  SELECT seq, hash INTO last_seq, last_hash FROM audit_log WHERE enterprise_id = NEW.enterprise_id ORDER BY seq DESC LIMIT 1;
  IF last_seq IS NULL THEN
    SELECT seq, hash INTO last_seq, last_hash FROM audit_chain_starts WHERE enterprise_id = NEW.enterprise_id;
  END IF;
  NEW.seq := coalesce(last_seq, 0) + 1;
  NEW.prev_hash := coalesce(last_hash, '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea);
  NEW.hash := hagane_audit_hash(NEW.prev_hash, NEW);
  RETURN NEW;
END $$;
-- +goose StatementEnd
DROP TABLE signing_key_floors;
