-- +goose Up
-- Workload authorization grants, slice 2 (docs/design/wag.md §3): the
-- token endpoint's store side. A grant Hagane has verified (signature,
-- typ, aud, times, resource, tenant) is looked up by its binding
-- (hagane_wag_binding_for), narrowed in Go to the binding's scopes and
-- the org's token policy, and minted (hagane_mint_wag): a wag credential,
-- 15 minutes, no refresh, run wag:<agent_id>. The grant's jti is recorded
-- in the same transaction, so a replay is refused even without Valkey.

-- The token endpoint is /oauth/token.
INSERT INTO namespaces (name, kind, owner_id) VALUES ('oauth', 'reserved', '00000000-0000-0000-0000-000000000000')
ON CONFLICT (name) DO NOTHING;

CREATE TABLE wag_jtis (
  issuer_id  uuid NOT NULL REFERENCES agent_issuers ON DELETE CASCADE,
  jti        text NOT NULL CHECK (jti <> '' AND length(jti) <= 255),
  expires_at timestamptz NOT NULL,
  PRIMARY KEY (issuer_id, jti)
);
CREATE INDEX wag_jtis_expires ON wag_jtis (expires_at);
ALTER TABLE wag_jtis ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- The principal bound to (issuer id_, agent_id_), for the token endpoint
-- (no principal). problem is '' or unbound, or frozen when the principal
-- or its human is frozen, deleted or gone.
CREATE FUNCTION hagane_wag_binding_for(id_ uuid, agent_id_ text,
  OUT problem text, OUT principal_id uuid, OUT kind text, OUT login text, OUT org_id uuid, OUT enterprise_id uuid,
  OUT scopes text[], OUT repo_ids uuid[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE b agent_wag_bindings; pr principals; h principals;
BEGIN
  PERFORM hagane_worker_only();
  problem := '';
  SELECT * INTO b FROM agent_wag_bindings x WHERE x.issuer_id = id_ AND x.agent_id = agent_id_;
  IF b.principal_id IS NULL THEN
    problem := 'unbound';
    RETURN;
  END IF;
  SELECT * INTO pr FROM principals x WHERE x.id = b.principal_id;
  IF pr.deleted_at IS NOT NULL OR pr.frozen_at IS NOT NULL THEN
    problem := 'frozen';
    RETURN;
  END IF;
  IF pr.kind = 'agent' THEN
    SELECT * INTO h FROM principals x WHERE x.id = pr.on_behalf_of;
    IF h.id IS NULL OR h.deleted_at IS NOT NULL OR h.frozen_at IS NOT NULL THEN
      problem := 'frozen';
      RETURN;
    END IF;
  END IF;
  principal_id := pr.id; kind := pr.kind; login := pr.login; org_id := pr.org_id; enterprise_id := pr.enterprise_id;
  scopes := b.scopes; repo_ids := b.repo_ids;
END $$;

-- Mints a wag credential for principal p, bound to (issuer id_,
-- agent_id_), from a grant whose jti_ is unseen. problem is '', unbound
-- (the binding changed meanwhile) or replay.
CREATE FUNCTION hagane_mint_wag(p uuid, id_ uuid, agent_id_ text, jti_ text, jti_expires timestamptz, sub_ text,
  nickname_ text, secret bytea, perms text[], repos uuid[], expires timestamptz, at timestamptz,
  OUT problem text, OUT credential uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pr principals;
BEGIN
  PERFORM hagane_worker_only();
  problem := '';
  PERFORM 1 FROM agent_wag_bindings b WHERE b.principal_id = p AND b.issuer_id = id_ AND b.agent_id = agent_id_ FOR UPDATE;
  IF NOT FOUND THEN
    problem := 'unbound';
    RETURN;
  END IF;
  INSERT INTO wag_jtis (issuer_id, jti, expires_at) VALUES (id_, jti_, jti_expires) ON CONFLICT DO NOTHING;
  IF NOT FOUND THEN
    problem := 'replay';
    RETURN;
  END IF;
  UPDATE agent_wag_bindings SET sub = left(sub_, 255), nickname = left(nickname_, 255) WHERE principal_id = p;
  INSERT INTO credentials (principal_id, kind, secret_hash, permissions, repo_ids, created_at, expires_at, name, run)
  VALUES (p, 'wag', secret, perms, repos, at, expires, 'wag ' || left(agent_id_, 200), 'wag:' || agent_id_)
  RETURNING id INTO credential;
  SELECT * INTO pr FROM principals WHERE id = p;
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, credential_id,
                         resource, detail)
  VALUES (pr.enterprise_id, pr.org_id, at, 'agent.wag.granted', 'WagToken', pr.id, pr.login, pr.kind, credential,
          'principal:' || p, jsonb_build_object('agent_id', agent_id_, 'sub', sub_, 'permissions', perms,
                                                'repo_ids', repos, 'expires_at', expires, 'run', 'wag:' || agent_id_));
END $$;

-- Forgets jtis past their grant's expiry, and wag credentials a week past
-- theirs (as SVIDs). Returns how many credentials it removed.
CREATE FUNCTION hagane_wag_gc(at timestamptz) RETURNS bigint
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n bigint;
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM wag_jtis WHERE expires_at < at;
  DELETE FROM credentials c WHERE c.kind = 'wag' AND c.expires_at < at - interval '7 days';
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_wag_binding_for(uuid, text), hagane_mint_wag(uuid, uuid, text, text, timestamptz, text,
  text, bytea, text[], uuid[], timestamptz, timestamptz), hagane_wag_gc(timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_wag_binding_for(uuid, text), hagane_mint_wag(uuid, uuid, text, text, timestamptz, text,
  text, bytea, text[], uuid[], timestamptz, timestamptz), hagane_wag_gc(timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_wag_gc(timestamptz);
DROP FUNCTION hagane_mint_wag(uuid, uuid, text, text, timestamptz, text, text, bytea, text[], uuid[], timestamptz, timestamptz);
DROP FUNCTION hagane_wag_binding_for(uuid, text);
DROP TABLE wag_jtis;
DELETE FROM namespaces WHERE kind = 'reserved' AND name = 'oauth';
