-- +goose Up
-- WAG slice 4 (docs/design/wag.md §2.2): an org binds a platform
-- workspace, not one agent, and each of the workspace's agents waits for
-- an owner's approval. The first grant from an unbound agent_id of a bound
-- workspace makes a pending request; an owner approves it, which makes
-- the principal (the binding's kind, grants and sponsor) and binds it, or
-- rejects it, and its grants stay refused.

CREATE TABLE agent_wag_workspaces (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  org_id     uuid NOT NULL REFERENCES orgs ON DELETE CASCADE,
  issuer_id  uuid NOT NULL REFERENCES agent_issuers ON DELETE CASCADE,
  workspace  text NOT NULL CHECK (workspace <> '' AND length(workspace) <= 255),
  kind       text NOT NULL CHECK (kind IN ('agent', 'bot')),
  -- An agent's human: who bound the workspace. None for bots.
  sponsor    uuid REFERENCES principals ON DELETE CASCADE,
  scopes     text[],
  repo_ids   uuid[],
  -- Each new agent's repo grants: [{repo_id, role_id}].
  grants     jsonb NOT NULL DEFAULT '[]',
  created_by uuid REFERENCES principals ON DELETE SET NULL,
  created_at timestamptz NOT NULL,
  CHECK ((kind = 'agent') = (sponsor IS NOT NULL))
);
CREATE UNIQUE INDEX agent_wag_workspaces_key ON agent_wag_workspaces (issuer_id, workspace);
CREATE INDEX agent_wag_workspaces_org ON agent_wag_workspaces (org_id);
ALTER TABLE agent_wag_workspaces ENABLE ROW LEVEL SECURITY;

CREATE TABLE agent_wag_pending (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  workspace_id uuid NOT NULL REFERENCES agent_wag_workspaces ON DELETE CASCADE,
  issuer_id    uuid NOT NULL REFERENCES agent_issuers ON DELETE CASCADE,
  agent_id     text NOT NULL,
  sub          text NOT NULL DEFAULT '',
  nickname     text NOT NULL DEFAULT '',
  state        text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'rejected')),
  first_at     timestamptz NOT NULL,
  last_at      timestamptz NOT NULL,
  decided_by   uuid REFERENCES principals ON DELETE SET NULL,
  decided_at   timestamptz
);
CREATE UNIQUE INDEX agent_wag_pending_key ON agent_wag_pending (issuer_id, agent_id);
CREATE INDEX agent_wag_pending_workspace ON agent_wag_pending (workspace_id, state);
ALTER TABLE agent_wag_pending ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
-- The org's workspace bindings, for its members (org.agents.read).
CREATE FUNCTION hagane_wag_workspaces(oid uuid)
RETURNS TABLE (id uuid, issuer text, workspace text, kind text, sponsor text, scopes text[], repo_ids uuid[], grants jsonb,
  pending int, created_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT w.id, i.issuer, w.workspace, w.kind, coalesce(s.login, ''), w.scopes, w.repo_ids, w.grants,
    (SELECT count(*)::int FROM agent_wag_pending p WHERE p.workspace_id = w.id AND p.state = 'pending'), w.created_at
  FROM agent_wag_workspaces w JOIN agent_issuers i ON i.id = w.issuer_id LEFT JOIN principals s ON s.id = w.sponsor
  WHERE w.org_id = oid AND 'org.agents.read' = ANY(hagane_principal_org_perms(hagane_current_principal(), oid))
  ORDER BY i.issuer, w.workspace
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Binds workspace ws of issuer iss (one the org's enterprise trusts) to org
-- oid: its agents become principals of kind k once approved, an agent's
-- acting for the caller, with grants_ ([{repo_id, role_id}], the org's)
-- and at most scopes_ and repos. Agents take org.agents.create, bots
-- org.bots.write. The new binding's id, or a problem: forbidden, issuer,
-- repo, taken.
CREATE FUNCTION hagane_set_wag_workspace(oid uuid, iss text, ws text, k text, scopes_ text[], repos uuid[], grants_ jsonb,
  at timestamptz, OUT problem text, OUT id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me principals; o orgs; iid uuid;
BEGIN
  problem := '';
  SELECT * INTO me FROM principals x WHERE x.id = hagane_current_principal() AND x.deleted_at IS NULL;
  SELECT * INTO o FROM orgs x WHERE x.id = oid AND x.deleted_at IS NULL;
  IF me.id IS NULL OR o.id IS NULL OR o.enterprise_id <> me.enterprise_id OR me.kind = 'agent'
     OR (k = 'agent' AND me.kind <> 'user')
     OR NOT (CASE k WHEN 'bot' THEN 'org.bots.write' ELSE 'org.agents.create' END) = ANY(hagane_principal_org_perms(me.id, oid)) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  SELECT i.id INTO iid FROM agent_issuers i WHERE i.enterprise_id = o.enterprise_id AND i.issuer = iss;
  IF iid IS NULL THEN
    problem := 'issuer';
    RETURN;
  END IF;
  IF EXISTS (SELECT 1 FROM unnest(coalesce(repos, '{}')) r WHERE NOT EXISTS (
       SELECT 1 FROM repos x WHERE x.id = r AND x.org_id = oid AND x.deleted_at IS NULL))
     OR EXISTS (SELECT 1 FROM jsonb_array_elements(grants_) g WHERE NOT EXISTS (
       SELECT 1 FROM repos x WHERE x.id = (g->>'repo_id')::uuid AND x.org_id = oid AND x.deleted_at IS NULL)) THEN
    problem := 'repo';
    RETURN;
  END IF;
  INSERT INTO agent_wag_workspaces (org_id, issuer_id, workspace, kind, sponsor, scopes, repo_ids, grants, created_by, created_at)
  VALUES (oid, iid, ws, k, CASE k WHEN 'agent' THEN me.id END, scopes_, repos, grants_, me.id, at)
  ON CONFLICT (issuer_id, workspace) DO NOTHING
  RETURNING agent_wag_workspaces.id INTO id;
  IF id IS NULL THEN
    problem := 'taken';
  END IF;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Unbinds workspace binding wid of org oid: its pending and rejected
-- agents are forgotten; those approved stay bound, each on its own. For
-- its sponsor, or whoever manages the org's agents or bots. The
-- workspace, or '' when there was none to unbind; forbidden.
CREATE FUNCTION hagane_unset_wag_workspace(oid uuid, wid uuid, OUT problem text, OUT workspace text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w agent_wag_workspaces; perms text[];
BEGIN
  problem := ''; workspace := '';
  SELECT * INTO w FROM agent_wag_workspaces x WHERE x.id = wid AND x.org_id = oid;
  IF w.id IS NULL THEN
    RETURN;
  END IF;
  perms := hagane_principal_org_perms(hagane_current_principal(), oid);
  IF NOT (w.sponsor = hagane_current_principal() OR (CASE w.kind WHEN 'bot' THEN 'org.bots.write' ELSE 'org.agents.write' END) = ANY(perms)) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  DELETE FROM agent_wag_workspaces x WHERE x.id = wid;
  workspace := w.workspace;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The org's outside agents waiting for approval (and, with all, those
-- rejected), for its members (org.agents.read).
CREATE FUNCTION hagane_wag_pending(oid uuid, all_ boolean)
RETURNS TABLE (id uuid, workspace_id uuid, issuer text, workspace text, kind text, agent_id text, sub text, nickname text,
  state text, first_at timestamptz, last_at timestamptz, decided_by text, decided_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT p.id, w.id, i.issuer, w.workspace, w.kind, p.agent_id, p.sub, p.nickname, p.state, p.first_at, p.last_at,
    coalesce(d.login, ''), p.decided_at
  FROM agent_wag_pending p JOIN agent_wag_workspaces w ON w.id = p.workspace_id JOIN agent_issuers i ON i.id = p.issuer_id
  LEFT JOIN principals d ON d.id = p.decided_by
  WHERE w.org_id = oid AND (all_ OR p.state = 'pending')
    AND 'org.agents.read' = ANY(hagane_principal_org_perms(hagane_current_principal(), oid))
  ORDER BY p.first_at DESC, p.id
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Approves pending agent pid of org oid, as login_ (display_ its name):
-- makes the principal, of its workspace binding's kind, acting for the
-- binding's sponsor if an agent, with the binding's grants, and binds it.
-- For the org's owners (org.agents.write, and org.bots.write for a bot).
-- problem is '' with the principal's id, or forbidden, not_found, decided
-- (rejected already) or sponsor (the sponsor can't act now).
CREATE FUNCTION hagane_approve_wag(oid uuid, pid uuid, login_ text, display_ text, at timestamptz,
  OUT problem text, OUT principal_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE p agent_wag_pending; w agent_wag_workspaces; s principals; perms text[];
BEGIN
  problem := '';
  SELECT * INTO p FROM agent_wag_pending x WHERE x.id = pid FOR UPDATE;
  SELECT * INTO w FROM agent_wag_workspaces x WHERE x.id = p.workspace_id;
  IF w.id IS NULL OR w.org_id <> oid THEN
    problem := 'not_found';
    RETURN;
  END IF;
  perms := hagane_principal_org_perms(hagane_current_principal(), oid);
  IF NOT 'org.agents.write' = ANY(perms) OR (w.kind = 'bot' AND NOT 'org.bots.write' = ANY(perms)) THEN
    problem := 'forbidden';
    RETURN;
  END IF;
  IF p.state <> 'pending' THEN
    problem := 'decided';
    RETURN;
  END IF;
  IF w.kind = 'agent' THEN
    SELECT * INTO s FROM principals x WHERE x.id = w.sponsor;
    IF s.id IS NULL OR s.deleted_at IS NOT NULL OR s.frozen_at IS NOT NULL THEN
      problem := 'sponsor';
      RETURN;
    END IF;
  END IF;
  principal_id := gen_random_uuid();
  INSERT INTO principals (id, enterprise_id, login, kind, on_behalf_of, display_name, created_at, org_id, description)
  SELECT principal_id, o.enterprise_id, login_, w.kind, w.sponsor, coalesce(nullif(display_, ''), nullif(p.nickname, ''), login_), at, oid,
    'An outside agent, ' || p.agent_id || ', of workspace ' || w.workspace || '.'
  FROM orgs o WHERE o.id = oid;
  INSERT INTO org_members (org_id, principal_id, role_id)
  SELECT oid, principal_id, r.id FROM roles r WHERE r.enterprise_id IS NULL AND r.level = 'org' AND r.name = 'member';
  IF w.kind = 'agent' THEN
    INSERT INTO repo_grants (repo_id, principal_id, role_id)
    SELECT (g->>'repo_id')::uuid, principal_id, (g->>'role_id')::uuid FROM jsonb_array_elements(w.grants) g
    JOIN repos x ON x.id = (g->>'repo_id')::uuid AND x.deleted_at IS NULL
    JOIN roles r ON r.id = (g->>'role_id')::uuid;
  END IF;
  INSERT INTO agent_wag_bindings (principal_id, issuer_id, agent_id, scopes, repo_ids, sub, nickname, created_by, created_at)
  VALUES (principal_id, p.issuer_id, p.agent_id, w.scopes, w.repo_ids, p.sub, p.nickname, hagane_current_principal(), at);
  DELETE FROM agent_wag_pending x WHERE x.id = pid;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Rejects pending agent pid of org oid: its grants stay refused, with no
-- further notice. For the org's owners. '', or forbidden, not_found or
-- decided.
CREATE FUNCTION hagane_reject_wag(oid uuid, pid uuid, at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE p agent_wag_pending; w agent_wag_workspaces;
BEGIN
  SELECT * INTO p FROM agent_wag_pending x WHERE x.id = pid FOR UPDATE;
  SELECT * INTO w FROM agent_wag_workspaces x WHERE x.id = p.workspace_id;
  IF w.id IS NULL OR w.org_id <> oid THEN
    RETURN 'not_found';
  END IF;
  IF NOT 'org.agents.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), oid)) THEN
    RETURN 'forbidden';
  END IF;
  IF p.state <> 'pending' THEN
    RETURN 'decided';
  END IF;
  UPDATE agent_wag_pending x SET state = 'rejected', decided_by = hagane_current_principal(), decided_at = at WHERE x.id = pid;
  RETURN '';
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- For the token endpoint (no principal): an unbound agent_id_ of issuer
-- id_ granting from workspace ws. With the workspace bound, it waits: a
-- pending request is made or seen again, or it was rejected. state is
-- unbound (no such workspace binding), pending or rejected; created says
-- the request is new; org_id is the binding's.
CREATE FUNCTION hagane_wag_pend(id_ uuid, agent_id_ text, ws text, sub_ text, nickname_ text, at timestamptz,
  OUT state text, OUT created boolean, OUT org_id uuid)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE w agent_wag_workspaces; wsid uuid;
BEGIN
  PERFORM hagane_worker_only();
  state := 'unbound'; created := false;
  IF ws = '' THEN
    RETURN;
  END IF;
  SELECT * INTO w FROM agent_wag_workspaces x WHERE x.issuer_id = id_ AND x.workspace = ws;
  IF w.id IS NULL THEN
    RETURN;
  END IF;
  org_id := w.org_id;
  INSERT INTO agent_wag_pending AS x (workspace_id, issuer_id, agent_id, sub, nickname, first_at, last_at)
  VALUES (w.id, id_, agent_id_, left(sub_, 512), left(nickname_, 255), at, at)
  ON CONFLICT (issuer_id, agent_id) DO UPDATE SET last_at = greatest(x.last_at, excluded.last_at),
    sub = CASE WHEN x.state = 'pending' THEN excluded.sub ELSE x.sub END,
    nickname = CASE WHEN x.state = 'pending' THEN excluded.nickname ELSE x.nickname END
  RETURNING x.state, x.workspace_id, (x.xmax = 0) INTO state, wsid, created;
  IF wsid <> w.id THEN
    -- Asked from another workspace than the one it waits in: still only
    -- that one's to decide.
    org_id := (SELECT x.org_id FROM agent_wag_workspaces x WHERE x.id = wsid);
  END IF;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_wag_workspaces(uuid), hagane_set_wag_workspace(uuid, text, text, text, text[], uuid[], jsonb, timestamptz),
  hagane_unset_wag_workspace(uuid, uuid), hagane_wag_pending(uuid, boolean), hagane_approve_wag(uuid, uuid, text, text, timestamptz),
  hagane_reject_wag(uuid, uuid, timestamptz), hagane_wag_pend(uuid, text, text, text, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_wag_workspaces(uuid), hagane_set_wag_workspace(uuid, text, text, text, text[], uuid[], jsonb, timestamptz),
  hagane_unset_wag_workspace(uuid, uuid), hagane_wag_pending(uuid, boolean), hagane_approve_wag(uuid, uuid, text, text, timestamptz),
  hagane_reject_wag(uuid, uuid, timestamptz), hagane_wag_pend(uuid, text, text, text, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_wag_pend(uuid, text, text, text, text, timestamptz);
DROP FUNCTION hagane_reject_wag(uuid, uuid, timestamptz);
DROP FUNCTION hagane_approve_wag(uuid, uuid, text, text, timestamptz);
DROP FUNCTION hagane_wag_pending(uuid, boolean);
DROP FUNCTION hagane_unset_wag_workspace(uuid, uuid);
DROP FUNCTION hagane_set_wag_workspace(uuid, text, text, text, text[], uuid[], jsonb, timestamptz);
DROP FUNCTION hagane_wag_workspaces(uuid);
DROP TABLE agent_wag_pending;
DROP TABLE agent_wag_workspaces;
