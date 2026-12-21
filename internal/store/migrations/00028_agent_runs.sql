-- +goose Up
-- Per-run identity: a bot's or agent's token may be minted for one run
-- (credentials.run: a CI job, an agent session, as its runner names it),
-- and a run names one token of its principal. Every audit record made with
-- that token says which run (audit_log.run, filled from the credential as
-- the record is chained), so "what did run X do" is one filter.
--
-- run joins the hash chain's canonical form after org_id, only when set:
-- records without one hash as before, so the existing chain still verifies.
ALTER TABLE credentials ADD COLUMN run text NOT NULL DEFAULT ''
  CHECK (run = '' OR run ~ '^[A-Za-z0-9][A-Za-z0-9._:/#@+-]{0,199}$');
CREATE UNIQUE INDEX credentials_run ON credentials (principal_id, run) WHERE run <> '';

ALTER TABLE audit_log ADD COLUMN run text NOT NULL DEFAULT '';
CREATE INDEX audit_log_run ON audit_log (enterprise_id, run, seq) WHERE run <> '';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_canonical(a audit_log) RETURNS bytea
LANGUAGE sql IMMUTABLE AS $$
  SELECT convert_to(CASE WHEN a.run = '' THEN json_build_array(
    a.enterprise_id, a.seq, (extract(epoch FROM a.at) * 1000000)::bigint, a.event, a.operation,
    a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_of, a.on_behalf_login, a.credential_id,
    a.resource, a.approval_id, a.approved_by, a.approved_by_login, a.source_ip, a.user_agent,
    a.detail, a.org_id)::text
  ELSE json_build_array(
    a.enterprise_id, a.seq, (extract(epoch FROM a.at) * 1000000)::bigint, a.event, a.operation,
    a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_of, a.on_behalf_login, a.credential_id,
    a.resource, a.approval_id, a.approved_by, a.approved_by_login, a.source_ip, a.user_agent,
    a.detail, a.org_id, a.run)::text END, 'UTF8')
$$;
-- +goose StatementEnd

-- 00020's, again: the record takes its credential's run.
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
  NEW.seq := coalesce(last_seq, 0) + 1;
  NEW.prev_hash := coalesce(last_hash, '\x0000000000000000000000000000000000000000000000000000000000000000'::bytea);
  NEW.hash := hagane_audit_hash(NEW.prev_hash, NEW);
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- 00019's, with the run.
DROP FUNCTION hagane_mint_workload_token(uuid, bytea, text, text[], uuid[], timestamptz, timestamptz);
-- +goose StatementBegin
CREATE FUNCTION hagane_mint_workload_token(p uuid, secret bytea, name_ text, perms text[], repos uuid[],
  expires timestamptz, at timestamptz, run_ text) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  cid uuid;
BEGIN
  IF NOT hagane_can_manage(p) OR expires IS NULL OR expires <= at THEN
    RETURN NULL;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, repo_ids, created_at, expires_at, name, created_by, run)
  VALUES (p, 'token', secret, perms, repos, at, expires, name_, hagane_current_principal(), run_)
  RETURNING id INTO cid;
  RETURN cid;
END $$;
-- +goose StatementEnd

DROP FUNCTION hagane_workload_tokens(uuid);
-- +goose StatementBegin
CREATE FUNCTION hagane_workload_tokens(p uuid)
RETURNS TABLE (id uuid, name text, permissions text[], repo_ids uuid[], created_at timestamptz,
               expires_at timestamptz, last_used_at timestamptz, revoked_at timestamptz, run text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.name, c.permissions, c.repo_ids, c.created_at, c.expires_at, c.last_used_at, c.revoked_at, c.run
  FROM credentials c WHERE c.principal_id = p AND c.kind = 'token' AND hagane_can_manage(p)
  ORDER BY c.created_at DESC, c.id
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_mint_workload_token(uuid, bytea, text, text[], uuid[], timestamptz, timestamptz, text),
  hagane_workload_tokens(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_mint_workload_token(uuid, bytea, text, text[], uuid[], timestamptz, timestamptz, text),
  hagane_workload_tokens(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_workload_tokens(uuid);
-- +goose StatementBegin
CREATE FUNCTION hagane_workload_tokens(p uuid)
RETURNS TABLE (id uuid, name text, permissions text[], repo_ids uuid[], created_at timestamptz,
               expires_at timestamptz, last_used_at timestamptz, revoked_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.name, c.permissions, c.repo_ids, c.created_at, c.expires_at, c.last_used_at, c.revoked_at
  FROM credentials c WHERE c.principal_id = p AND c.kind = 'token' AND hagane_can_manage(p)
  ORDER BY c.created_at DESC, c.id
$$;
-- +goose StatementEnd
DROP FUNCTION hagane_mint_workload_token(uuid, bytea, text, text[], uuid[], timestamptz, timestamptz, text);
-- +goose StatementBegin
CREATE FUNCTION hagane_mint_workload_token(p uuid, secret bytea, name_ text, perms text[], repos uuid[],
  expires timestamptz, at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  cid uuid;
BEGIN
  IF NOT hagane_can_manage(p) OR expires IS NULL OR expires <= at THEN
    RETURN NULL;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, repo_ids, created_at, expires_at, name, created_by)
  VALUES (p, 'token', secret, perms, repos, at, expires, name_, hagane_current_principal())
  RETURNING id INTO cid;
  RETURN cid;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_mint_workload_token(uuid, bytea, text, text[], uuid[], timestamptz, timestamptz),
  hagane_workload_tokens(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_mint_workload_token(uuid, bytea, text, text[], uuid[], timestamptz, timestamptz),
  hagane_workload_tokens(uuid) TO hagane_app;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_chain() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  last_seq bigint;
  last_hash bytea;
BEGIN
  -- One insert per enterprise at a time, until the transaction ends.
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
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_audit_canonical(a audit_log) RETURNS bytea
LANGUAGE sql IMMUTABLE AS $$
  SELECT convert_to(json_build_array(
    a.enterprise_id, a.seq, (extract(epoch FROM a.at) * 1000000)::bigint, a.event, a.operation,
    a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_of, a.on_behalf_login, a.credential_id,
    a.resource, a.approval_id, a.approved_by, a.approved_by_login, a.source_ip, a.user_agent,
    a.detail, a.org_id)::text, 'UTF8')
$$;
-- +goose StatementEnd
DROP INDEX audit_log_run;
ALTER TABLE audit_log DROP COLUMN run;
DROP INDEX credentials_run;
ALTER TABLE credentials DROP COLUMN run;
