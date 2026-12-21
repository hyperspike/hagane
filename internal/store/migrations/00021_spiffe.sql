-- +goose Up
-- Bots authenticate with SPIFFE JWT-SVIDs. An enterprise trusts SPIFFE
-- trust domains (spiffe_trust_domains), each with its JWT bundle: keys
-- uploaded, or fetched from its SPIFFE bundle endpoint (https_web) and
-- refreshed by the server. A bot bound to a SPIFFE ID (00019) in a trusted
-- domain may present a JWT-SVID for that ID, addressed to Hagane, as its
-- bearer token.
--
-- The server verifies the SVID (signature against the bundle, audience,
-- expiry) and registers it as a credential of kind svid, keyed by the
-- token's hash and expiring with it, so the token's later requests take
-- the ordinary lookup. Unbinding the bot, changing a domain's keys, or no
-- longer trusting the domain revokes those credentials at once.

ALTER TABLE credentials DROP CONSTRAINT credentials_kind_check;
ALTER TABLE credentials ADD CONSTRAINT credentials_kind_check CHECK (kind IN ('token', 'session', 'svid'));
ALTER TABLE credentials ADD CONSTRAINT credentials_svid_expires CHECK (kind <> 'svid' OR expires_at IS NOT NULL);

CREATE TABLE spiffe_trust_domains (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id   uuid NOT NULL REFERENCES enterprises,
  name            text NOT NULL CHECK (name ~ '^[a-z0-9._-]{1,255}$'),
  bundle_endpoint text CHECK (bundle_endpoint ~ '^https://'),
  jwks            jsonb NOT NULL,
  refresh_hint    interval NOT NULL DEFAULT interval '5 minutes',
  refreshed_at    timestamptz,
  refresh_error   text NOT NULL DEFAULT '',
  created_by      uuid REFERENCES principals,
  created_at      timestamptz NOT NULL,
  updated_at      timestamptz NOT NULL
);
CREATE UNIQUE INDEX spiffe_trust_domains_name ON spiffe_trust_domains (enterprise_id, name);

ALTER TABLE spiffe_trust_domains ENABLE ROW LEVEL SECURITY;
CREATE POLICY spiffe_trust_domains_read ON spiffe_trust_domains FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.spiffe.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
CREATE POLICY spiffe_trust_domains_insert ON spiffe_trust_domains FOR INSERT TO hagane_app
  WITH CHECK (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.spiffe.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
CREATE POLICY spiffe_trust_domains_update ON spiffe_trust_domains FOR UPDATE TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.spiffe.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
CREATE POLICY spiffe_trust_domains_delete ON spiffe_trust_domains FOR DELETE TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.spiffe.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
GRANT SELECT, INSERT, UPDATE, DELETE ON spiffe_trust_domains TO hagane_app;

-- Revokes the svid credentials of enterprise eid's bots in trust domain td.
CREATE FUNCTION hagane_revoke_svids(eid uuid, td text, at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE credentials c SET revoked_at = at
  FROM principals p
  WHERE c.principal_id = p.id AND c.kind = 'svid' AND c.revoked_at IS NULL
    AND p.enterprise_id = eid AND starts_with(p.spiffe_id, 'spiffe://' || td || '/')
$$;

-- +goose StatementBegin
CREATE FUNCTION hagane_spiffe_trust_changed() RETURNS trigger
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
CREATE TRIGGER spiffe_trust_domains_changed AFTER UPDATE OR DELETE ON spiffe_trust_domains
  FOR EACH ROW EXECUTE FUNCTION hagane_spiffe_trust_changed();

-- Unbinding or rebinding a bot's SPIFFE ID revokes its SVIDs (00019's
-- function, again).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_update_workload(p uuid, display text, descr text, set_spiffe boolean, spiffe text)
RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_can_manage(p) THEN
    RETURN false;
  END IF;
  IF set_spiffe THEN
    UPDATE credentials SET revoked_at = now()
    WHERE principal_id = p AND kind = 'svid' AND revoked_at IS NULL
      AND (SELECT spiffe_id FROM principals WHERE id = p) IS DISTINCT FROM spiffe;
  END IF;
  UPDATE principals SET display_name = coalesce(display, display_name), description = coalesce(descr, description),
    spiffe_id = CASE WHEN set_spiffe THEN spiffe ELSE spiffe_id END
  WHERE id = p;
  RETURN true;
END $$;
-- +goose StatementEnd

-- Whether the org's enterprise trusts trust domain td.
CREATE FUNCTION hagane_org_trusts_domain(oid uuid, td text) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM spiffe_trust_domains t JOIN orgs o ON o.enterprise_id = t.enterprise_id
                 WHERE o.id = oid AND t.name = td)
$$;

-- ---- Authentication and refresh: no principal yet ----

-- The bundles of trust domain td, one per enterprise that trusts it.
CREATE FUNCTION hagane_spiffe_bundles(td text)
RETURNS TABLE (id uuid, enterprise_id uuid, jwks jsonb, bundle_endpoint text, refreshed_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, enterprise_id, jwks, bundle_endpoint, refreshed_at FROM spiffe_trust_domains WHERE name = td
$$;

-- Registers a verified JWT-SVID for SPIFFE ID sid as a credential of the
-- live bot bound to it, if its enterprise trusts the ID's trust domain.
-- NULL when none is.
-- +goose StatementBegin
CREATE FUNCTION hagane_register_svid(sid text, td text, secret bytea, expires timestamptz, at timestamptz) RETURNS uuid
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

-- The trust domains with a bundle endpoint due a refresh.
CREATE FUNCTION hagane_spiffe_due(at timestamptz)
RETURNS TABLE (id uuid, name text, bundle_endpoint text, jwks jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT id, name, bundle_endpoint, jwks FROM spiffe_trust_domains
  WHERE hagane_current_principal() IS NULL AND bundle_endpoint IS NOT NULL
    AND (refreshed_at IS NULL OR refreshed_at + refresh_hint <= at OR refresh_error <> '')
$$;

-- Stores a fetched bundle (jwks NULL on error: the keys stay as they were).
-- +goose StatementBegin
CREATE FUNCTION hagane_spiffe_store(tid uuid, keys jsonb, hint interval, err text, at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN;
  END IF;
  IF keys IS NULL THEN
    UPDATE spiffe_trust_domains SET refresh_error = left(err, 1000), refreshed_at = at WHERE id = tid;
  ELSE
    UPDATE spiffe_trust_domains SET jwks = keys, refresh_hint = coalesce(hint, refresh_hint), refresh_error = '',
      refreshed_at = at
    WHERE id = tid;
  END IF;
END $$;
-- +goose StatementEnd

-- Forgets SVID credentials a week past their expiry: workloads rotate
-- SVIDs every few minutes, and each became a row. Audit records keep the
-- id.
CREATE FUNCTION hagane_spiffe_gc(at timestamptz) RETURNS bigint
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH d AS (DELETE FROM credentials WHERE hagane_current_principal() IS NULL AND kind = 'svid'
             AND expires_at < at - interval '7 days' RETURNING 1)
  SELECT count(*) FROM d
$$;

REVOKE ALL ON FUNCTION hagane_spiffe_gc(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_spiffe_gc(timestamptz) TO hagane_app;

REVOKE ALL ON FUNCTION hagane_revoke_svids(uuid, text, timestamptz), hagane_spiffe_trust_changed(),
  hagane_org_trusts_domain(uuid, text), hagane_spiffe_bundles(text),
  hagane_register_svid(text, text, bytea, timestamptz, timestamptz), hagane_spiffe_due(timestamptz),
  hagane_spiffe_store(uuid, jsonb, interval, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_org_trusts_domain(uuid, text), hagane_spiffe_bundles(text),
  hagane_register_svid(text, text, bytea, timestamptz, timestamptz), hagane_spiffe_due(timestamptz),
  hagane_spiffe_store(uuid, jsonb, interval, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_spiffe_gc(timestamptz);
DROP FUNCTION hagane_spiffe_store(uuid, jsonb, interval, text, timestamptz);
DROP FUNCTION hagane_spiffe_due(timestamptz);
DROP FUNCTION hagane_register_svid(text, text, bytea, timestamptz, timestamptz);
DROP FUNCTION hagane_spiffe_bundles(text);
DROP FUNCTION hagane_org_trusts_domain(uuid, text);
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_update_workload(p uuid, display text, descr text, set_spiffe boolean, spiffe text)
RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT hagane_can_manage(p) THEN
    RETURN false;
  END IF;
  UPDATE principals SET display_name = coalesce(display, display_name), description = coalesce(descr, description),
    spiffe_id = CASE WHEN set_spiffe THEN spiffe ELSE spiffe_id END
  WHERE id = p;
  RETURN true;
END $$;
-- +goose StatementEnd
DROP TRIGGER spiffe_trust_domains_changed ON spiffe_trust_domains;
DROP FUNCTION hagane_spiffe_trust_changed();
DROP FUNCTION hagane_revoke_svids(uuid, text, timestamptz);
DROP TABLE spiffe_trust_domains;
DELETE FROM credentials WHERE kind = 'svid';
ALTER TABLE credentials DROP CONSTRAINT credentials_svid_expires;
ALTER TABLE credentials DROP CONSTRAINT credentials_kind_check;
ALTER TABLE credentials ADD CONSTRAINT credentials_kind_check CHECK (kind IN ('token', 'session'));
