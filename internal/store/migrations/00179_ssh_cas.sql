-- +goose Up
-- SSH certificate authorities an enterprise trusts
-- (docs/design/saml-and-ssh-certificates.md, slice 2). gitdb checks a
-- certificate against them (its trusted_issuers, where Hagane registers
-- each site-wide), and names the CA's fingerprint in what it asks Hagane;
-- Hagane decides the rest: the CA must be one an enterprise still trusts,
-- the certificate's user a person of that enterprise, and the repo in an
-- org the CA covers (org_ids; empty for every org of the enterprise). A
-- removed CA is final: its key can't be trusted again, by any enterprise,
-- as a removed CA is most likely a compromised one.
CREATE TABLE ssh_cas (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  public_key    text NOT NULL CHECK (length(public_key) <= 16384), -- authorized_keys line
  fingerprint   text NOT NULL UNIQUE,                             -- SHA256:…
  org_ids       uuid[] NOT NULL DEFAULT '{}',
  gitdb_id      bigint,                                           -- trusted_issuers.id, once registered
  created_by    uuid REFERENCES principals,
  created_at    timestamptz NOT NULL,
  removed_at    timestamptz
);
CREATE INDEX ssh_cas_enterprise ON ssh_cas (enterprise_id);
ALTER TABLE ssh_cas ENABLE ROW LEVEL SECURITY;
-- Written and read only through the functions below.

-- +goose StatementBegin
-- The enterprise's CAs, for those who may see its security settings.
CREATE FUNCTION hagane_ssh_cas(eid uuid)
RETURNS TABLE (id uuid, name text, public_key text, fingerprint text, orgs text[], registered boolean,
               created_by text, created_at timestamptz, removed_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.name, c.public_key, c.fingerprint,
    coalesce((SELECT array_agg(o.login::text ORDER BY lower(o.login)) FROM orgs o WHERE o.id = ANY(c.org_ids)), '{}'),
    c.gitdb_id IS NOT NULL, coalesce(p.login, ''), c.created_at, c.removed_at
  FROM ssh_cas c LEFT JOIN principals p ON p.id = c.created_by
  WHERE c.enterprise_id = eid AND hagane_idp_admin(eid, 'enterprise.security.read')
  ORDER BY c.removed_at IS NULL DESC, c.created_at DESC, c.id
$$;

-- Trusts a CA, for those who may change the enterprise's security
-- settings: its id, or why not as a problem code ('forbidden', 'no_org:…'
-- for an org that isn't the enterprise's, 'exists' for a fingerprint any
-- enterprise has trusted, removed or not).
CREATE FUNCTION hagane_ssh_ca_add(eid uuid, name_ text, key text, fp text, orgs_ text[], at timestamptz,
  OUT id uuid, OUT problem text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ids uuid[] := '{}';
  o text;
  oid uuid;
BEGIN
  problem := '';
  IF NOT hagane_idp_admin(eid, 'enterprise.security.write') THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  FOREACH o IN ARRAY coalesce(orgs_, '{}') LOOP
    SELECT g.id INTO oid FROM orgs g WHERE lower(g.login) = lower(o) AND g.enterprise_id = eid AND g.deleted_at IS NULL;
    IF oid IS NULL THEN
      problem := 'no_org:' || o;
      RETURN;
    END IF;
    IF NOT oid = ANY(ids) THEN
      ids := ids || oid;
    END IF;
  END LOOP;
  IF EXISTS (SELECT 1 FROM ssh_cas c WHERE c.fingerprint = fp) THEN
    problem := 'exists';
    RETURN;
  END IF;
  INSERT INTO ssh_cas (enterprise_id, name, public_key, fingerprint, org_ids, created_by, created_at)
  VALUES (eid, name_, key, fp, ids, hagane_current_principal(), at)
  RETURNING ssh_cas.id INTO id;
  -- gitdb's cached refusals of its certificates go.
  PERFORM pg_notify('hagane_authz', '{"all":true}');
END $$;

-- Notes gitdb's id for a CA, once it's registered there.
CREATE FUNCTION hagane_ssh_ca_registered(cid uuid, gid bigint) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE ssh_cas SET gitdb_id = gid WHERE id = cid AND gitdb_id IS NULL
$$;

-- Removes a CA (stops trusting it), for those who may change the
-- enterprise's security settings: gitdb's id to disable there (0 when it
-- was never registered), or NULL when there's no live CA cid it may see.
CREATE FUNCTION hagane_ssh_ca_remove(eid uuid, cid uuid, at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE gid bigint;
BEGIN
  IF NOT hagane_idp_admin(eid, 'enterprise.security.write') THEN
    RETURN NULL;
  END IF;
  UPDATE ssh_cas SET removed_at = at WHERE id = cid AND enterprise_id = eid AND removed_at IS NULL
  RETURNING coalesce(gitdb_id, 0) INTO gid;
  IF gid IS NOT NULL THEN
    -- So do its cached answers: its certificates stop at once.
    PERFORM pg_notify('hagane_authz', '{"all":true}');
  END IF;
  RETURN gid;
END $$;

-- What Hagane says of a git operation by a certificate from the CA with
-- fingerprint fp, by gitdb principal gp on gitdb repo grid: '' if the CA
-- vouches for it, else why not.
CREATE FUNCTION hagane_gitdb_ssh_cert(fp text, gp bigint, grid bigint) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  ca ssh_cas;
  pr principals;
  oid uuid;
BEGIN
  SELECT * INTO ca FROM ssh_cas WHERE fingerprint = fp AND removed_at IS NULL;
  IF ca.id IS NULL THEN
    RETURN 'unknown_ca';
  END IF;
  SELECT * INTO pr FROM principals WHERE gitdb_id = gp AND deleted_at IS NULL;
  IF pr.id IS NULL OR pr.kind <> 'user' THEN
    RETURN 'not_user';
  END IF;
  IF pr.enterprise_id <> ca.enterprise_id THEN
    RETURN 'other_enterprise';
  END IF;
  IF cardinality(ca.org_ids) > 0 THEN
    SELECT r.org_id INTO oid FROM repos r WHERE r.gitdb_id = grid AND r.deleted_at IS NULL;
    IF oid IS NULL OR NOT oid = ANY(ca.org_ids) THEN
      RETURN 'other_org';
    END IF;
  END IF;
  RETURN '';
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_ssh_cas(uuid), hagane_ssh_ca_add(uuid, text, text, text, text[], timestamptz),
  hagane_ssh_ca_registered(uuid, bigint), hagane_ssh_ca_remove(uuid, uuid, timestamptz),
  hagane_gitdb_ssh_cert(text, bigint, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_ssh_cas(uuid), hagane_ssh_ca_add(uuid, text, text, text, text[], timestamptz),
  hagane_ssh_ca_registered(uuid, bigint), hagane_ssh_ca_remove(uuid, uuid, timestamptz),
  hagane_gitdb_ssh_cert(text, bigint, bigint) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_gitdb_ssh_cert(text, bigint, bigint);
DROP FUNCTION hagane_ssh_ca_remove(uuid, uuid, timestamptz);
DROP FUNCTION hagane_ssh_ca_registered(uuid, bigint);
DROP FUNCTION hagane_ssh_ca_add(uuid, text, text, text, text[], timestamptz);
DROP FUNCTION hagane_ssh_cas(uuid);
DROP TABLE ssh_cas;
