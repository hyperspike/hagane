-- +goose Up
-- Workload authorization grants, slice 1 (docs/design/wag.md): the
-- issuers an enterprise trusts, and the outside agents its orgs bind.
--
-- An agent platform (Claude Managed Agents) signs a grant for one of its
-- agents; Hagane trusts the platform's issuer for a customer org
-- (agent_issuers), and an org binds one of its agents or bots to an
-- outside agent by (issuer, agent_id) (agent_wag_bindings). Slice 2
-- (00188) turns a grant into a wag credential.
--
-- Trusting an issuer is an enterprise act (enterprise.agentissuers.*);
-- binding is the agent's or bot's manager's (hagane_can_manage). Unbinding,
-- or no longer trusting the issuer, revokes the agent's wag credentials
-- at once, and the task tokens it claimed with them.

ALTER TABLE credentials DROP CONSTRAINT credentials_kind_check;
ALTER TABLE credentials ADD CONSTRAINT credentials_kind_check CHECK (kind IN ('token', 'session', 'svid', 'wag'));
ALTER TABLE credentials ADD CONSTRAINT credentials_wag_expires CHECK (kind <> 'wag' OR expires_at IS NOT NULL);
-- An outside agent's sessions share one token, renewed every 15 minutes,
-- and the one before stays good until it expires: both carry the run
-- wag:<agent_id>.
DROP INDEX credentials_run;
CREATE UNIQUE INDEX credentials_run ON credentials (principal_id, run) WHERE run <> '' AND kind <> 'wag';
ALTER TABLE pull_auto_merges DROP CONSTRAINT pull_auto_merges_credential_kind_check;
ALTER TABLE pull_auto_merges ADD CONSTRAINT pull_auto_merges_credential_kind_check CHECK (credential_kind IN ('token', 'session', 'svid', 'wag'));

CREATE TABLE agent_issuers (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises ON DELETE CASCADE,
  issuer        text NOT NULL CHECK (issuer ~ '^https://[^\s]+$' AND length(issuer) <= 2048),
  platform      text NOT NULL CHECK (platform IN ('anthropic', 'other')),
  -- A required tenant claim, for issuers that serve several customers;
  -- an Anthropic issuer's is the last segment of its URL.
  tenant        text NOT NULL DEFAULT '',
  jwks          jsonb NOT NULL,
  -- Pasted keys (a self-hosted platform) are never fetched.
  pasted        boolean NOT NULL,
  refreshed_at  timestamptz,
  refresh_error text NOT NULL DEFAULT '',
  created_by    uuid REFERENCES principals ON DELETE SET NULL,
  created_at    timestamptz NOT NULL,
  CONSTRAINT agent_issuers_anthropic CHECK (platform <> 'anthropic' OR
    (starts_with(issuer, 'https://identity.anthropic.com/issuers/') AND tenant = substring(issuer FROM '[^/]+$')))
);
CREATE UNIQUE INDEX agent_issuers_issuer ON agent_issuers (enterprise_id, issuer);
CREATE INDEX agent_issuers_by_issuer ON agent_issuers (issuer);
ALTER TABLE agent_issuers ENABLE ROW LEVEL SECURITY;
CREATE POLICY agent_issuers_read ON agent_issuers FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.agentissuers.read' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
CREATE POLICY agent_issuers_insert ON agent_issuers FOR INSERT TO hagane_app
  WITH CHECK (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.agentissuers.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
CREATE POLICY agent_issuers_delete ON agent_issuers FOR DELETE TO hagane_app
  USING (enterprise_id = hagane_current_enterprise()
    AND 'enterprise.agentissuers.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), enterprise_id)));
GRANT SELECT, INSERT, DELETE ON agent_issuers TO hagane_app;

-- An org's agent or bot bound to an outside agent, keyed by (issuer,
-- agent_id). scopes (NULL: any) and repo_ids (NULL: any) are the most its
-- tokens may hold. sub and nickname are the platform's, shown, never
-- decided on.
CREATE TABLE agent_wag_bindings (
  principal_id uuid PRIMARY KEY REFERENCES principals ON DELETE CASCADE,
  issuer_id    uuid NOT NULL REFERENCES agent_issuers ON DELETE CASCADE,
  agent_id     text NOT NULL CHECK (agent_id <> '' AND length(agent_id) <= 255),
  scopes       text[],
  repo_ids     uuid[],
  sub          text NOT NULL DEFAULT '',
  nickname     text NOT NULL DEFAULT '',
  created_by   uuid REFERENCES principals ON DELETE SET NULL,
  created_at   timestamptz NOT NULL,
  CONSTRAINT agent_wag_bindings_agent UNIQUE (issuer_id, agent_id)
);
ALTER TABLE agent_wag_bindings ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- Revokes principal p's wag credentials, and the task tokens it claimed
-- outside Hagane (the only way an outside agent holds one).
CREATE FUNCTION hagane_revoke_wag(p uuid, at timestamptz) RETURNS void
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  UPDATE credentials c SET revoked_at = at
  WHERE c.principal_id = p AND c.revoked_at IS NULL
    AND (c.kind = 'wag' OR c.id IN (SELECT t.credential_id FROM agent_tasks t
                                    WHERE t.agent_id = p AND t.runner = 'external' AND t.credential_id IS NOT NULL));
$$;

-- No longer trusting an issuer revokes its agents' credentials (their
-- bindings go with it).
CREATE FUNCTION hagane_agent_issuer_deleted() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE b record;
BEGIN
  FOR b IN SELECT principal_id FROM agent_wag_bindings WHERE issuer_id = OLD.id LOOP
    PERFORM hagane_revoke_wag(b.principal_id, now());
  END LOOP;
  RETURN OLD;
END $$;

-- The bindings of ps the caller may see: whoever manages them, and the
-- org's members who may list its agents or bots.
CREATE FUNCTION hagane_wag_bindings(ps uuid[])
RETURNS TABLE (principal_id uuid, issuer text, agent_id text, scopes text[], repo_ids uuid[], sub text, nickname text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT b.principal_id, i.issuer, b.agent_id, b.scopes, b.repo_ids, b.sub, b.nickname
  FROM agent_wag_bindings b JOIN agent_issuers i ON i.id = b.issuer_id JOIN principals pr ON pr.id = b.principal_id
  WHERE b.principal_id = ANY(ps) AND pr.deleted_at IS NULL
    AND (hagane_can_manage(pr.id) OR (pr.org_id IS NOT NULL AND
      CASE pr.kind WHEN 'agent' THEN 'org.agents.read' ELSE 'org.bots.read' END
        = ANY(hagane_principal_org_perms(hagane_current_principal(), pr.org_id))))
$$;

-- Binds org agent or bot p to the outside agent agent_id_ of issuer iss
-- (one its enterprise trusts), with the most its tokens may hold. For
-- whoever manages p. Changing the binding revokes the tokens it had. ''
-- or a problem: forbidden, org_only, issuer, repo, taken.
CREATE FUNCTION hagane_set_wag_binding(p uuid, iss text, agent_id_ text, scopes_ text[], repos uuid[], at timestamptz)
RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pr principals; iid uuid; old agent_wag_bindings;
BEGIN
  SELECT * INTO pr FROM principals WHERE id = p AND deleted_at IS NULL;
  IF pr.id IS NULL OR NOT hagane_can_manage(p) THEN
    RETURN 'forbidden';
  END IF;
  IF pr.org_id IS NULL OR pr.kind NOT IN ('agent', 'bot') THEN
    RETURN 'org_only';
  END IF;
  SELECT i.id INTO iid FROM agent_issuers i WHERE i.enterprise_id = pr.enterprise_id AND i.issuer = iss;
  IF iid IS NULL THEN
    RETURN 'issuer';
  END IF;
  IF repos IS NOT NULL AND EXISTS (SELECT 1 FROM unnest(repos) r WHERE NOT EXISTS
       (SELECT 1 FROM repos x WHERE x.id = r AND x.org_id = pr.org_id AND x.deleted_at IS NULL)) THEN
    RETURN 'repo';
  END IF;
  SELECT * INTO old FROM agent_wag_bindings WHERE principal_id = p;
  IF EXISTS (SELECT 1 FROM agent_wag_bindings b WHERE b.issuer_id = iid AND b.agent_id = agent_id_ AND b.principal_id <> p) THEN
    RETURN 'taken';
  END IF;
  IF old.principal_id IS NOT NULL THEN
    PERFORM hagane_revoke_wag(p, at);
  END IF;
  INSERT INTO agent_wag_bindings (principal_id, issuer_id, agent_id, scopes, repo_ids, created_by, created_at)
  VALUES (p, iid, agent_id_, scopes_, repos, hagane_current_principal(), at)
  ON CONFLICT (principal_id) DO UPDATE SET issuer_id = EXCLUDED.issuer_id, agent_id = EXCLUDED.agent_id,
    scopes = EXCLUDED.scopes, repo_ids = EXCLUDED.repo_ids, sub = '', nickname = '';
  RETURN '';
END $$;

-- Unbinds p, revoking its wag credentials. '' or forbidden; unbinding
-- an unbound one is ''. (The API audits both.)
CREATE FUNCTION hagane_unset_wag_binding(p uuid, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pr principals; old record;
BEGIN
  SELECT * INTO pr FROM principals WHERE id = p AND deleted_at IS NULL;
  IF pr.id IS NULL OR NOT hagane_can_manage(p) THEN
    RETURN 'forbidden';
  END IF;
  DELETE FROM agent_wag_bindings b WHERE b.principal_id = p RETURNING b.agent_id INTO old;
  IF NOT FOUND THEN
    RETURN '';
  END IF;
  PERFORM hagane_revoke_wag(p, at);
  RETURN '';
END $$;

-- For the grant verifier (no principal): the enterprises trusting issuer
-- iss, and their keys.
CREATE FUNCTION hagane_agent_issuer_keys(iss text)
RETURNS TABLE (id uuid, enterprise_id uuid, enterprise_slug text, platform text, tenant text, jwks jsonb, pasted boolean)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT i.id, i.enterprise_id, e.slug, i.platform, i.tenant, i.jwks, i.pasted
  FROM agent_issuers i JOIN enterprises e ON e.id = i.enterprise_id WHERE i.issuer = iss ORDER BY i.created_at, i.id;
END $$;

-- Records issuer id's keys as just fetched, or why they couldn't be.
CREATE FUNCTION hagane_agent_issuer_store(id_ uuid, jwks_ jsonb, err text, at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE agent_issuers SET jwks = coalesce(jwks_, jwks), refresh_error = left(err, 1000),
    refreshed_at = CASE WHEN jwks_ IS NOT NULL THEN at ELSE refreshed_at END
  WHERE id = id_ AND NOT pasted;
END $$;

-- The fetched issuers whose keys are 5 minutes old, or failed.
CREATE FUNCTION hagane_agent_issuers_due(at timestamptz) RETURNS TABLE (id uuid, issuer text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT i.id, i.issuer FROM agent_issuers i
  WHERE NOT i.pasted AND (i.refreshed_at IS NULL OR i.refreshed_at <= at - interval '5 minutes' OR i.refresh_error <> '');
END $$;
-- +goose StatementEnd

CREATE TRIGGER agent_issuer_deleted BEFORE DELETE ON agent_issuers
  FOR EACH ROW EXECUTE FUNCTION hagane_agent_issuer_deleted();

REVOKE ALL ON FUNCTION hagane_revoke_wag(uuid, timestamptz), hagane_agent_issuer_deleted(), hagane_wag_bindings(uuid[]),
  hagane_set_wag_binding(uuid, text, text, text[], uuid[], timestamptz), hagane_unset_wag_binding(uuid, timestamptz),
  hagane_agent_issuer_keys(text), hagane_agent_issuer_store(uuid, jsonb, text, timestamptz),
  hagane_agent_issuers_due(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_wag_bindings(uuid[]), hagane_set_wag_binding(uuid, text, text, text[], uuid[], timestamptz),
  hagane_unset_wag_binding(uuid, timestamptz), hagane_agent_issuer_keys(text),
  hagane_agent_issuer_store(uuid, jsonb, text, timestamptz), hagane_agent_issuers_due(timestamptz) TO hagane_app;

-- +goose Down
DROP TRIGGER agent_issuer_deleted ON agent_issuers;
DROP FUNCTION hagane_agent_issuers_due(timestamptz);
DROP FUNCTION hagane_agent_issuer_store(uuid, jsonb, text, timestamptz);
DROP FUNCTION hagane_agent_issuer_keys(text);
DROP FUNCTION hagane_unset_wag_binding(uuid, timestamptz);
DROP FUNCTION hagane_set_wag_binding(uuid, text, text, text[], uuid[], timestamptz);
DROP FUNCTION hagane_wag_bindings(uuid[]);
DROP FUNCTION hagane_agent_issuer_deleted();
DROP FUNCTION hagane_revoke_wag(uuid, timestamptz);
DROP TABLE agent_wag_bindings;
DROP TABLE agent_issuers;
DELETE FROM pull_auto_merges WHERE credential_kind = 'wag';
ALTER TABLE pull_auto_merges DROP CONSTRAINT pull_auto_merges_credential_kind_check;
ALTER TABLE pull_auto_merges ADD CONSTRAINT pull_auto_merges_credential_kind_check CHECK (credential_kind IN ('token', 'session', 'svid'));
DELETE FROM credentials WHERE kind = 'wag';
DROP INDEX credentials_run;
CREATE UNIQUE INDEX credentials_run ON credentials (principal_id, run) WHERE run <> '';
ALTER TABLE credentials DROP CONSTRAINT credentials_wag_expires;
ALTER TABLE credentials DROP CONSTRAINT credentials_kind_check;
ALTER TABLE credentials ADD CONSTRAINT credentials_kind_check CHECK (kind IN ('token', 'session', 'svid'));
