-- +goose Up
-- Customers' own keys (docs/design/customer-kms.md).
--
-- tenant_keys holds an enterprise's KEK: where it is (provider and key)
-- and how to reach it (options: a role to assume, a service account to
-- impersonate, an app to federate into; never a credential), and its
-- state. tenant_deks holds the DEKs it wraps: one current per scope (the
-- enterprise, each org; repo is reserved for gitdb) and any number
-- retired, which still open what they sealed. A DEK's wrapping is bound to
-- its id, enterprise and scope, so a wrapped DEK copied to another row
-- doesn't unwrap.
--
-- generation counts the KEK's changes: every DEK is rewrapped in the same
-- transaction as the change, so each carries the generation it is under.
--
-- An enterprise is unavailable when its KMS refused (at once) or hasn't
-- answered three checks in a row. The key worker checks; a request that
-- meets a refusal reports it the same way. Each change of state is an
-- audit record and an inbox entry for whoever may change the key. Every
-- change to either table sends NOTIFY hagane_auth 'k:<enterprise>', which
-- drops the enterprise's DEKs and state from every process's cache.
--
-- The app reads and writes both only through the functions below: an
-- owner's (enterprise.keys.read and .write, for the caller's enterprise)
-- or the keyring's and worker's (no principal).

CREATE TABLE tenant_keys (
  enterprise_id    uuid PRIMARY KEY REFERENCES enterprises ON DELETE CASCADE,
  provider         text NOT NULL CHECK (provider IN ('aws', 'gcp', 'azure', 'openbao', 'instance')),
  key              text NOT NULL,
  options          jsonb NOT NULL DEFAULT '{}',
  generation       int NOT NULL DEFAULT 1,
  state            text NOT NULL DEFAULT 'available' CHECK (state IN ('available', 'unavailable')),
  state_reason     text NOT NULL DEFAULT '',
  state_changed_at timestamptz NOT NULL,
  failures         int NOT NULL DEFAULT 0,
  last_checked_at  timestamptz,
  last_error       text NOT NULL DEFAULT '',
  created_by       uuid REFERENCES principals ON DELETE SET NULL,
  created_at       timestamptz NOT NULL,
  updated_at       timestamptz NOT NULL
);

CREATE TABLE tenant_deks (
  id             uuid PRIMARY KEY,
  enterprise_id  uuid NOT NULL REFERENCES tenant_keys ON DELETE CASCADE,
  scope          text NOT NULL CHECK (scope IN ('enterprise', 'org', 'repo')),
  scope_id       uuid NOT NULL,
  current        boolean NOT NULL DEFAULT true,
  wrapped        bytea NOT NULL,
  kek_generation int NOT NULL,
  created_at     timestamptz NOT NULL,
  rewrapped_at   timestamptz,
  retired_at     timestamptz,
  CHECK (current = (retired_at IS NULL))
);
CREATE UNIQUE INDEX tenant_deks_current ON tenant_deks (enterprise_id, scope, scope_id) WHERE current;
CREATE INDEX tenant_deks_enterprise ON tenant_deks (enterprise_id);

ALTER TABLE tenant_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_deks ENABLE ROW LEVEL SECURITY;
-- No policies and no grants: only the functions below.

-- +goose StatementBegin
CREATE FUNCTION hagane_tenant_key_changed() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    PERFORM pg_notify('hagane_auth', 'k:' || OLD.enterprise_id);
  ELSE
    PERFORM pg_notify('hagane_auth', 'k:' || NEW.enterprise_id);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- A check that changes nothing but when it ran isn't a change.
CREATE TRIGGER tenant_keys_auth AFTER UPDATE ON tenant_keys
  FOR EACH ROW WHEN ((to_jsonb(OLD) - 'last_checked_at' - 'failures' - 'last_error') IS DISTINCT FROM
                     (to_jsonb(NEW) - 'last_checked_at' - 'failures' - 'last_error'))
  EXECUTE FUNCTION hagane_tenant_key_changed();
CREATE TRIGGER tenant_keys_auth_insert AFTER INSERT OR DELETE ON tenant_keys
  FOR EACH ROW EXECUTE FUNCTION hagane_tenant_key_changed();
CREATE TRIGGER tenant_deks_auth AFTER INSERT OR UPDATE OR DELETE ON tenant_deks
  FOR EACH ROW EXECUTE FUNCTION hagane_tenant_key_changed();

-- The inbox entry: an access entry of kind tenant_key, one per person and
-- enterprise. Other subjects are kept as they are, whatever migrations
-- added them.
ALTER TABLE notifications ADD COLUMN tenant_key_enterprise_id uuid REFERENCES enterprises ON DELETE CASCADE;
-- +goose StatementBegin
DO $$
DECLARE
  c text;
  e text;
BEGIN
  SELECT pg_get_constraintdef(oid) INTO c FROM pg_constraint
  WHERE conname = 'notifications_subject' AND conrelid = 'notifications'::regclass;
  IF c !~ '\) = 1\)\)$' THEN
    RAISE EXCEPTION 'notifications_subject is %', c;
  END IF;
  EXECUTE 'ALTER TABLE notifications DROP CONSTRAINT notifications_subject, ADD CONSTRAINT notifications_subject '
    || regexp_replace(c, '\) = 1\)\)$', ', tenant_key_enterprise_id) = 1))');
  SELECT pg_get_expr(d.adbin, d.adrelid) INTO e FROM pg_attrdef d
  JOIN pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum
  WHERE d.adrelid = 'notifications'::regclass AND a.attname = 'subject';
  IF e !~ '\)$' THEN
    RAISE EXCEPTION 'notifications.subject is %', e;
  END IF;
  EXECUTE 'ALTER TABLE notifications ALTER COLUMN subject SET EXPRESSION AS ('
    || regexp_replace(e, '\)$', ', tenant_key_enterprise_id)') || ')';
END $$;
-- +goose StatementEnd
CREATE INDEX notifications_tenant_key ON notifications (tenant_key_enterprise_id) WHERE tenant_key_enterprise_id IS NOT NULL;

-- +goose StatementBegin
-- Whether the caller holds perm in their own enterprise.
CREATE FUNCTION hagane_tenant_key_may(perm text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM enterprises e CROSS JOIN LATERAL hagane_authorize_enterprise(e.slug) a
                 WHERE e.id = hagane_current_enterprise() AND perm = ANY(a.effective))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The caller's enterprise's KEK, for one with enterprise.keys.read: no row
-- when they may not, found false when there is none.
CREATE FUNCTION hagane_tenant_key()
RETURNS TABLE (found boolean, provider text, key text, options jsonb, generation int, state text, state_reason text,
  state_changed_at timestamptz, last_checked_at timestamptz, last_error text, deks int, retired int,
  created_at timestamptz, updated_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
BEGIN
  IF NOT hagane_tenant_key_may('enterprise.keys.read') THEN
    RETURN;
  END IF;
  RETURN QUERY
  SELECT k.enterprise_id IS NOT NULL, coalesce(k.provider, ''), coalesce(k.key, ''), coalesce(k.options, '{}'),
    coalesce(k.generation, 0), coalesce(k.state, 'available'), coalesce(k.state_reason, ''), k.state_changed_at,
    k.last_checked_at, coalesce(k.last_error, ''),
    (SELECT count(*)::int FROM tenant_deks d WHERE d.enterprise_id = eid AND d.current),
    (SELECT count(*)::int FROM tenant_deks d WHERE d.enterprise_id = eid AND NOT d.current),
    k.created_at, k.updated_at
  FROM (SELECT 1) one LEFT JOIN tenant_keys k ON k.enterprise_id = eid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The caller's enterprise's DEKs, wrapped, for one with
-- enterprise.keys.write who is changing the KEK: they open nothing without
-- it.
CREATE FUNCTION hagane_tenant_key_deks()
RETURNS TABLE (id uuid, scope text, scope_id uuid, wrapped bytea, current boolean, generation int)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_tenant_key_may('enterprise.keys.write') THEN
    RETURN;
  END IF;
  RETURN QUERY SELECT d.id, d.scope, d.scope_id, d.wrapped, d.current, d.kek_generation
  FROM tenant_deks d WHERE d.enterprise_id = hagane_current_enterprise() ORDER BY d.created_at, d.id;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Sets the caller's enterprise's KEK, for one with enterprise.keys.write,
-- with every DEK rewrapped under it (deks: [{id, scope, scope_id, wrapped
-- (base64), current}]). A DEK of the enterprise's left out, as one made
-- since the caller read them, answers 'changed' and changes nothing; so
-- does a generation other than the one read. New DEKs are added, and those
-- no longer current retired. '' when done, or 'forbidden'.
CREATE FUNCTION hagane_tenant_key_put(provider_ text, key_ text, options_ jsonb, generation_ int, deks jsonb,
  at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid := hagane_current_enterprise();
  cur tenant_keys;
  gen int;
BEGIN
  IF NOT hagane_tenant_key_may('enterprise.keys.write') THEN
    RETURN 'forbidden';
  END IF;
  SELECT * INTO cur FROM tenant_keys WHERE enterprise_id = eid FOR UPDATE;
  IF coalesce(cur.generation, 0) <> generation_ THEN
    RETURN 'changed';
  END IF;
  IF EXISTS (SELECT 1 FROM tenant_deks d WHERE d.enterprise_id = eid
             AND d.id NOT IN (SELECT (x->>'id')::uuid FROM jsonb_array_elements(deks) x)) THEN
    RETURN 'changed';
  END IF;
  gen := coalesce(cur.generation, 0) + 1;
  INSERT INTO tenant_keys (enterprise_id, provider, key, options, generation, state, state_changed_at, created_by, created_at, updated_at)
  VALUES (eid, provider_, key_, options_, gen, 'available', at, hagane_current_principal(), at, at)
  ON CONFLICT (enterprise_id) DO UPDATE SET provider = EXCLUDED.provider, key = EXCLUDED.key, options = EXCLUDED.options,
    generation = gen, state = 'available', state_reason = '', failures = 0, last_error = '',
    state_changed_at = CASE WHEN tenant_keys.state = 'available' THEN tenant_keys.state_changed_at ELSE at END,
    updated_at = at;
  -- Retire first, so the new current DEKs don't meet the old.
  UPDATE tenant_deks d SET current = false, retired_at = at
  FROM jsonb_array_elements(deks) x
  WHERE d.id = (x->>'id')::uuid AND d.enterprise_id = eid AND d.current AND NOT (x->>'current')::boolean;
  UPDATE tenant_deks d SET wrapped = decode(x->>'wrapped', 'base64'), kek_generation = gen, rewrapped_at = at
  FROM jsonb_array_elements(deks) x
  WHERE d.id = (x->>'id')::uuid AND d.enterprise_id = eid;
  INSERT INTO tenant_deks (id, enterprise_id, scope, scope_id, current, wrapped, kek_generation, created_at, retired_at)
  SELECT (x->>'id')::uuid, eid, x->>'scope', (x->>'scope_id')::uuid, (x->>'current')::boolean, decode(x->>'wrapped', 'base64'),
    gen, at, CASE WHEN (x->>'current')::boolean THEN NULL ELSE at END
  FROM jsonb_array_elements(deks) x
  WHERE NOT EXISTS (SELECT 1 FROM tenant_deks d WHERE d.id = (x->>'id')::uuid);
  RETURN '';
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A check of enterprise eid's KEK, the worker's or a request's that met a
-- refusal: ok, or refused (the KMS said no) or not (it didn't answer).
-- Answers the state it turned to, or '' when it didn't change; each change
-- is audited and put in the inbox of whoever may change the key.
CREATE FUNCTION hagane_tenant_key_check(eid uuid, ok boolean, refused boolean, error_ text, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  cur tenant_keys;
  to_state text;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO cur FROM tenant_keys WHERE enterprise_id = eid FOR UPDATE;
  IF NOT FOUND THEN
    RETURN '';
  END IF;
  IF ok THEN
    to_state := 'available';
    UPDATE tenant_keys SET failures = 0, last_error = '', last_checked_at = at WHERE enterprise_id = eid;
  ELSE
    UPDATE tenant_keys SET failures = failures + 1, last_error = left(error_, 1000), last_checked_at = at
    WHERE enterprise_id = eid RETURNING failures INTO cur.failures;
    to_state := CASE WHEN refused OR cur.failures >= 3 THEN 'unavailable' ELSE cur.state END;
  END IF;
  IF to_state = cur.state THEN
    RETURN '';
  END IF;
  UPDATE tenant_keys SET state = to_state, state_changed_at = at,
    state_reason = CASE WHEN ok THEN '' WHEN refused THEN 'refused' ELSE 'unreachable' END
  WHERE enterprise_id = eid;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_login, actor_kind, resource, detail)
  VALUES (eid, at, 'tenantkey.' || to_state, 'tenant_key_check', 'hagane', 'system', 'tenant_key',
    jsonb_build_object('provider', cur.provider, 'key', cur.key,
      'reason', CASE WHEN ok THEN '' WHEN refused THEN 'refused' ELSE 'unreachable' END, 'error', left(error_, 1000)));
  INSERT INTO notifications (principal_id, tenant_key_enterprise_id, reason, state, event, updated_at)
  SELECT p.id, eid, 'access', 'unread', 'access.tenant_key.' || to_state, at
  FROM principals p
  WHERE p.enterprise_id = eid AND p.kind = 'user' AND p.deleted_at IS NULL
    AND 'enterprise.keys.write' = ANY(hagane_principal_enterprise_perms(p.id, eid))
  ON CONFLICT (principal_id, subject) DO UPDATE SET reason = 'access', state = 'unread', event = EXCLUDED.event,
    actor_id = NULL, updated_at = EXCLUDED.updated_at;
  RETURN to_state;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A DEK by id, with its enterprise's KEK, for the keyring.
CREATE FUNCTION hagane_tenant_dek(id_ uuid)
RETURNS TABLE (enterprise_id uuid, scope text, scope_id uuid, wrapped bytea, dek_generation int, current boolean,
  provider text, key text, options jsonb, generation int, state text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT d.enterprise_id, d.scope, d.scope_id, d.wrapped, d.kek_generation, d.current,
    k.provider, k.key, k.options, k.generation, k.state
  FROM tenant_deks d JOIN tenant_keys k ON k.enterprise_id = d.enterprise_id WHERE d.id = id_;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A scope's enterprise, its KEK if it has one, and its current DEK if it
-- has one, for the keyring. No row for an org that isn't there.
CREATE FUNCTION hagane_tenant_dek_current(scope_ text, scope_id_ uuid)
RETURNS TABLE (enterprise_id uuid, has_key boolean, provider text, key text, options jsonb, generation int, state text,
  dek_id uuid, wrapped bytea)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid;
BEGIN
  PERFORM hagane_worker_only();
  IF scope_ = 'enterprise' THEN
    SELECT e.id INTO eid FROM enterprises e WHERE e.id = scope_id_;
  ELSIF scope_ = 'org' THEN
    SELECT o.enterprise_id INTO eid FROM orgs o WHERE o.id = scope_id_;
  END IF;
  IF eid IS NULL THEN
    RETURN;
  END IF;
  RETURN QUERY SELECT eid, k.enterprise_id IS NOT NULL, coalesce(k.provider, ''), coalesce(k.key, ''),
    coalesce(k.options, '{}'), coalesce(k.generation, 0), coalesce(k.state, 'available'), d.id, d.wrapped
  FROM (SELECT 1) one LEFT JOIN tenant_keys k ON k.enterprise_id = eid
  LEFT JOIN tenant_deks d ON d.enterprise_id = eid AND d.scope = scope_ AND d.scope_id = scope_id_ AND d.current;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- A scope's first DEK, wrapped under generation: the current DEK's id,
-- this one or one made at the same time. A generation other than the
-- KEK's is a KEK changed meanwhile, and is refused for the keyring to try
-- again.
CREATE FUNCTION hagane_tenant_dek_create(id_ uuid, scope_ text, scope_id_ uuid, wrapped_ bytea, generation_ int, at timestamptz)
RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid;
  gen int;
  r uuid;
BEGIN
  PERFORM hagane_worker_only();
  IF scope_ = 'enterprise' THEN
    eid := scope_id_;
  ELSIF scope_ = 'org' THEN
    SELECT o.enterprise_id INTO eid FROM orgs o WHERE o.id = scope_id_;
  END IF;
  SELECT k.generation INTO gen FROM tenant_keys k WHERE k.enterprise_id = eid FOR SHARE;
  IF gen IS DISTINCT FROM generation_ THEN
    RAISE EXCEPTION 'the enterprise''s key changed' USING ERRCODE = 'serialization_failure';
  END IF;
  INSERT INTO tenant_deks (id, enterprise_id, scope, scope_id, wrapped, kek_generation, created_at)
  VALUES (id_, eid, scope_, scope_id_, wrapped_, gen, at)
  ON CONFLICT (enterprise_id, scope, scope_id) WHERE current DO NOTHING;
  SELECT d.id INTO r FROM tenant_deks d WHERE d.enterprise_id = eid AND d.scope = scope_ AND d.scope_id = scope_id_ AND d.current;
  RETURN r;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Every enterprise with a KEK, with a current DEK to try it on (its own
-- one, else any), for the key worker's checks and hagane kms status.
CREATE FUNCTION hagane_tenant_keys()
RETURNS TABLE (enterprise_id uuid, slug text, provider text, key text, options jsonb, generation int, state text,
  state_reason text, state_changed_at timestamptz, failures int, last_checked_at timestamptz, last_error text,
  dek_id uuid, dek_scope text, dek_scope_id uuid, wrapped bytea)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT k.enterprise_id, e.slug, k.provider, k.key, k.options, k.generation, k.state, k.state_reason,
    k.state_changed_at, k.failures, k.last_checked_at, k.last_error, d.id, d.scope, d.scope_id, d.wrapped
  FROM tenant_keys k JOIN enterprises e ON e.id = k.enterprise_id
  LEFT JOIN LATERAL (SELECT x.id, x.scope, x.scope_id, x.wrapped FROM tenant_deks x
    WHERE x.enterprise_id = k.enterprise_id AND x.current ORDER BY x.scope = 'enterprise' DESC, x.created_at LIMIT 1) d ON true
  ORDER BY e.slug;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_tenant_key_may(text), hagane_tenant_key(), hagane_tenant_key_deks(),
  hagane_tenant_key_put(text, text, jsonb, int, jsonb, timestamptz), hagane_tenant_key_check(uuid, boolean, boolean, text, timestamptz),
  hagane_tenant_dek(uuid), hagane_tenant_dek_current(text, uuid), hagane_tenant_dek_create(uuid, text, uuid, bytea, int, timestamptz),
  hagane_tenant_keys() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_tenant_key_may(text), hagane_tenant_key(), hagane_tenant_key_deks(),
  hagane_tenant_key_put(text, text, jsonb, int, jsonb, timestamptz), hagane_tenant_key_check(uuid, boolean, boolean, text, timestamptz),
  hagane_tenant_dek(uuid), hagane_tenant_dek_current(text, uuid), hagane_tenant_dek_create(uuid, text, uuid, bytea, int, timestamptz),
  hagane_tenant_keys() TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_tenant_keys();
DROP FUNCTION hagane_tenant_dek_create(uuid, text, uuid, bytea, int, timestamptz);
DROP FUNCTION hagane_tenant_dek_current(text, uuid);
DROP FUNCTION hagane_tenant_dek(uuid);
DROP FUNCTION hagane_tenant_key_check(uuid, boolean, boolean, text, timestamptz);
DROP FUNCTION hagane_tenant_key_put(text, text, jsonb, int, jsonb, timestamptz);
DROP FUNCTION hagane_tenant_key_deks();
DROP FUNCTION hagane_tenant_key();
DROP FUNCTION hagane_tenant_key_may(text);
DELETE FROM notifications WHERE tenant_key_enterprise_id IS NOT NULL;
DROP INDEX notifications_tenant_key;
-- +goose StatementBegin
DO $$
DECLARE
  c text;
  e text;
BEGIN
  SELECT pg_get_expr(d.adbin, d.adrelid) INTO e FROM pg_attrdef d
  JOIN pg_attribute a ON a.attrelid = d.adrelid AND a.attnum = d.adnum
  WHERE d.adrelid = 'notifications'::regclass AND a.attname = 'subject';
  EXECUTE 'ALTER TABLE notifications ALTER COLUMN subject SET EXPRESSION AS ('
    || replace(e, ', tenant_key_enterprise_id', '') || ')';
  SELECT pg_get_constraintdef(oid) INTO c FROM pg_constraint
  WHERE conname = 'notifications_subject' AND conrelid = 'notifications'::regclass;
  EXECUTE 'ALTER TABLE notifications DROP CONSTRAINT notifications_subject, ADD CONSTRAINT notifications_subject '
    || replace(c, ', tenant_key_enterprise_id', '');
END $$;
-- +goose StatementEnd
ALTER TABLE notifications DROP COLUMN tenant_key_enterprise_id;
DROP TRIGGER tenant_deks_auth ON tenant_deks;
DROP TRIGGER tenant_keys_auth_insert ON tenant_keys;
DROP TRIGGER tenant_keys_auth ON tenant_keys;
DROP FUNCTION hagane_tenant_key_changed();
DROP TABLE tenant_deks;
DROP TABLE tenant_keys;
