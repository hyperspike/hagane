-- +goose Up
-- SPIFFE for forge-operator (forge-operator docs/design/hagane-spiffe.md §7):
--   - a JWT-SVID verifies only against the bundle of the enterprise whose
--     bot is bound to its subject. Until now any enterprise trusting a trust
--     domain of the same name could sign for another enterprise's bots, and
--     a key of its own under a shared kid could refuse theirs;
--   - an SVID credential keeps its kid, so a bundle change revokes only the
--     SVIDs a removed or changed key signed. SPIRE adds keys every rotation,
--     and revoking every SVID then refused the SVIDs workloads still held,
--     which SPIRE's agent keeps serving from its cache;
--   - a trust domain's unbindable_prefixes: SPIFFE IDs no bot may be bound
--     to, such as the IDs of agents' sandboxes, whose code may ask for an
--     SVID for any audience.

ALTER TABLE credentials ADD COLUMN svid_kid text;
ALTER TABLE principals ADD COLUMN spiffe_permissions text[]
  CONSTRAINT principals_spiffe_permissions CHECK (cardinality(spiffe_permissions) <= 200);

-- Whether every prefix is a path of trust domain td's.
CREATE FUNCTION hagane_spiffe_prefixes_ok(td text, prefixes text[]) RETURNS boolean
LANGUAGE sql IMMUTABLE SET search_path = public, pg_temp AS $$
  SELECT coalesce(bool_and(starts_with(p, 'spiffe://' || td || '/') AND length(p) <= 2048), true)
  FROM unnest(prefixes) AS p
$$;

ALTER TABLE spiffe_trust_domains ADD COLUMN unbindable_prefixes text[] NOT NULL DEFAULT '{}',
  ADD CONSTRAINT spiffe_trust_domains_prefixes CHECK (cardinality(unbindable_prefixes) <= 20
    AND hagane_spiffe_prefixes_ok(name, unbindable_prefixes));

-- Whether SPIFFE ID sid is unbindable in enterprise eid.
CREATE FUNCTION hagane_spiffe_unbindable(eid uuid, sid text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM spiffe_trust_domains t, unnest(t.unbindable_prefixes) AS p
                 WHERE t.enterprise_id = eid AND starts_with(sid, p))
$$;

-- No bot is bound to an unbindable ID, however the binding is made.
-- +goose StatementBegin
CREATE FUNCTION hagane_principal_spiffe_bindable() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.spiffe_id IS NOT NULL AND NEW.deleted_at IS NULL AND hagane_spiffe_unbindable(NEW.enterprise_id, NEW.spiffe_id) THEN
    RAISE EXCEPTION 'SPIFFE ID % may not be bound to a bot', NEW.spiffe_id
      USING ERRCODE = 'check_violation', CONSTRAINT = 'principals_spiffe_unbindable';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER principals_spiffe_bindable BEFORE INSERT OR UPDATE OF spiffe_id, deleted_at ON principals
  FOR EACH ROW EXECUTE FUNCTION hagane_principal_spiffe_bindable();

-- A trust domain can't make an existing binding unbindable: unbind first.
-- +goose StatementBegin
CREATE FUNCTION hagane_spiffe_prefixes_free() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM principals b, unnest(NEW.unbindable_prefixes) AS p
             WHERE b.enterprise_id = NEW.enterprise_id AND b.deleted_at IS NULL AND b.spiffe_id IS NOT NULL
               AND starts_with(b.spiffe_id, p)) THEN
    RAISE EXCEPTION 'a bot is bound to a SPIFFE ID under an unbindable prefix'
      USING ERRCODE = 'unique_violation', CONSTRAINT = 'spiffe_trust_domains_prefixes_bound';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER spiffe_trust_domains_prefixes_free BEFORE INSERT OR UPDATE OF unbindable_prefixes ON spiffe_trust_domains
  FOR EACH ROW EXECUTE FUNCTION hagane_spiffe_prefixes_free();

-- The bundles that may verify an SVID for sid: trust domain td's, in the
-- enterprise of the live bot bound to sid (one at most, principals_spiffe).
CREATE FUNCTION hagane_spiffe_bundles_for(sid text, td text)
RETURNS TABLE (id uuid, enterprise_id uuid, jwks jsonb, bundle_endpoint text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.id, t.enterprise_id, t.jwks, t.bundle_endpoint FROM spiffe_trust_domains t
  JOIN principals p ON p.enterprise_id = t.enterprise_id
  WHERE hagane_current_principal() IS NULL AND p.spiffe_id = sid AND p.kind = 'bot' AND p.deleted_at IS NULL
    AND t.name = td AND starts_with(sid, 'spiffe://' || td || '/')
$$;

-- Registers a JWT-SVID that eid's bundle verified, signed by key kid, as a
-- credential of the live bot of eid bound to sid. NULL when there is none,
-- or the ID is unbindable.
-- +goose StatementBegin
CREATE FUNCTION hagane_register_svid_in(eid uuid, sid text, td text, kid text, secret bytea, expires timestamptz,
  at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  bot uuid;
  cid uuid;
BEGIN
  IF hagane_current_principal() IS NOT NULL OR NOT starts_with(sid, 'spiffe://' || td || '/') OR expires <= at
     OR hagane_spiffe_unbindable(eid, sid) THEN
    RETURN NULL;
  END IF;
  SELECT p.id INTO bot FROM principals p
  WHERE p.spiffe_id = sid AND p.kind = 'bot' AND p.deleted_at IS NULL AND p.enterprise_id = eid
    AND EXISTS (SELECT 1 FROM spiffe_trust_domains t WHERE t.enterprise_id = eid AND t.name = td);
  IF bot IS NULL THEN
    RETURN NULL;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, created_at, expires_at, name, svid_kid, permissions)
  SELECT bot, 'svid', secret, at, expires, 'jwt-svid', kid, p.spiffe_permissions FROM principals p WHERE p.id = bot
  ON CONFLICT (secret_hash) DO NOTHING
  RETURNING id INTO cid;
  RETURN cid;
END $$;
-- +goose StatementEnd

-- A bot's SVIDs hold only spiffe_permissions (NULL: all its roles give),
-- as a token holds only its scopes' permissions; changing them revokes the
-- SVIDs already registered, so the next request registers it afresh.
-- +goose StatementBegin
CREATE FUNCTION hagane_set_spiffe_permissions(p uuid, perms text[]) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_can_manage(p) THEN
    RETURN false;
  END IF;
  IF (SELECT spiffe_permissions FROM principals WHERE id = p) IS DISTINCT FROM perms THEN
    UPDATE credentials SET revoked_at = now()
    WHERE principal_id = p AND kind = 'svid' AND revoked_at IS NULL;
    UPDATE principals SET spiffe_permissions = perms WHERE id = p;
  END IF;
  RETURN true;
END $$;
-- +goose StatementEnd

-- A bundle change revokes the SVIDs of the domain's bots that a key no
-- longer in the bundle, or no longer the same key, signed (and those whose
-- kid wasn't kept, from before 00860). Ceasing to trust the domain revokes
-- them all, as before.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_spiffe_trust_changed() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    PERFORM hagane_revoke_svids(OLD.enterprise_id, OLD.name, now());
    RETURN OLD;
  END IF;
  IF NEW.jwks IS DISTINCT FROM OLD.jwks THEN
    UPDATE credentials c SET revoked_at = now()
    FROM principals p
    WHERE c.principal_id = p.id AND c.kind = 'svid' AND c.revoked_at IS NULL
      AND p.enterprise_id = OLD.enterprise_id AND starts_with(p.spiffe_id, 'spiffe://' || OLD.name || '/')
      AND (c.svid_kid IS NULL OR NOT EXISTS (
        SELECT 1 FROM jsonb_array_elements(OLD.jwks -> 'keys') o, jsonb_array_elements(NEW.jwks -> 'keys') n
        WHERE o ->> 'kid' = c.svid_kid AND n ->> 'kid' = c.svid_kid AND o = n));
  END IF;
  -- A prefix newly unbindable revokes what was registered under it.
  IF NEW.unbindable_prefixes IS DISTINCT FROM OLD.unbindable_prefixes THEN
    UPDATE credentials c SET revoked_at = now()
    FROM principals p
    WHERE c.principal_id = p.id AND c.kind = 'svid' AND c.revoked_at IS NULL
      AND p.enterprise_id = NEW.enterprise_id AND hagane_spiffe_unbindable(NEW.enterprise_id, p.spiffe_id);
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- 00021's registration, which an older server still calls during an online
-- upgrade, can't tell which enterprise verified the SVID: it now registers
-- one only when no other enterprise trusts a domain of that name.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_register_svid(sid text, td text, secret bytea, expires timestamptz, at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  eid uuid;
BEGIN
  SELECT p.enterprise_id INTO eid FROM principals p WHERE p.spiffe_id = sid AND p.kind = 'bot' AND p.deleted_at IS NULL;
  IF eid IS NULL OR EXISTS (SELECT 1 FROM spiffe_trust_domains t WHERE t.name = td AND t.enterprise_id <> eid) THEN
    RETURN NULL;
  END IF;
  RETURN hagane_register_svid_in(eid, sid, td, NULL, secret, expires, at);
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_spiffe_unbindable(uuid, text), hagane_principal_spiffe_bindable(),
  hagane_spiffe_prefixes_free(), hagane_spiffe_bundles_for(text, text),
  hagane_register_svid_in(uuid, text, text, text, bytea, timestamptz, timestamptz),
  hagane_set_spiffe_permissions(uuid, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_spiffe_bundles_for(text, text),
  hagane_register_svid_in(uuid, text, text, text, bytea, timestamptz, timestamptz),
  hagane_set_spiffe_permissions(uuid, text[]) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_register_svid(sid text, td text, secret bytea, expires timestamptz, at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  bot uuid;
  cid uuid;
BEGIN
  IF hagane_current_principal() IS NOT NULL OR NOT starts_with(sid, 'spiffe://' || td || '/') OR expires <= at THEN
    RETURN NULL;
  END IF;
  SELECT p.id INTO bot FROM principals p
  WHERE p.spiffe_id = sid AND p.kind = 'bot' AND p.deleted_at IS NULL
    AND EXISTS (SELECT 1 FROM spiffe_trust_domains t WHERE t.enterprise_id = p.enterprise_id AND t.name = td);
  IF bot IS NULL THEN
    RETURN NULL;
  END IF;
  INSERT INTO credentials (principal_id, kind, secret_hash, created_at, expires_at, name)
  VALUES (bot, 'svid', secret, at, expires, 'jwt-svid')
  ON CONFLICT (secret_hash) DO NOTHING
  RETURNING id INTO cid;
  RETURN cid;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_spiffe_trust_changed() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF TG_OP = 'DELETE' THEN
    PERFORM hagane_revoke_svids(OLD.enterprise_id, OLD.name, now());
    RETURN OLD;
  END IF;
  IF NEW.jwks IS DISTINCT FROM OLD.jwks THEN
    PERFORM hagane_revoke_svids(OLD.enterprise_id, OLD.name, now());
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_set_spiffe_permissions(uuid, text[]);
DROP FUNCTION hagane_register_svid_in(uuid, text, text, text, bytea, timestamptz, timestamptz);
DROP FUNCTION hagane_spiffe_bundles_for(text, text);
DROP TRIGGER spiffe_trust_domains_prefixes_free ON spiffe_trust_domains;
DROP FUNCTION hagane_spiffe_prefixes_free();
DROP TRIGGER principals_spiffe_bindable ON principals;
DROP FUNCTION hagane_principal_spiffe_bindable();
DROP FUNCTION hagane_spiffe_unbindable(uuid, text);
ALTER TABLE spiffe_trust_domains DROP CONSTRAINT spiffe_trust_domains_prefixes, DROP COLUMN unbindable_prefixes;
DROP FUNCTION hagane_spiffe_prefixes_ok(text, text[]);
ALTER TABLE principals DROP COLUMN spiffe_permissions;
ALTER TABLE credentials DROP COLUMN svid_kid;
