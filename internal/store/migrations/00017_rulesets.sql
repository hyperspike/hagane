-- +goose Up
-- Rulesets: the rules engine's skeleton (internal/rules). A ruleset is an
-- enterprise's (org_id and repo_id NULL), an org's (org_id) or a repo's
-- (repo_id; it follows the repo through a transfer). Each restricts what
-- may happen to the refs it matches in the repos it matches; every layer
-- applies, and a ruleset's bypass actors are exempt from it alone.
--
--   rules:  ["update" | "deletion" | "non_fast_forward" | "agents", ...]
--   bypass: [{"kind": "user" | "team" | "role", "name": ...}, ...]
--           a user or bot by login, a team of the repo's org by slug, or
--           a repo role whose every permission the caller holds on the repo
CREATE TABLE rulesets (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  org_id        uuid,
  repo_id       uuid REFERENCES repos,
  name          text NOT NULL CHECK (name <> ''),
  target        text NOT NULL CHECK (target IN ('branch', 'tag')),
  enforcement   text NOT NULL CHECK (enforcement IN ('active', 'evaluate', 'disabled')),
  ref_include   text[] NOT NULL,
  ref_exclude   text[] NOT NULL DEFAULT '{}',
  repo_include  text[] NOT NULL DEFAULT '{}',
  repo_exclude  text[] NOT NULL DEFAULT '{}',
  rules         jsonb NOT NULL CHECK (jsonb_typeof(rules) = 'array'),
  bypass        jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(bypass) = 'array'),
  created_by    uuid REFERENCES principals,
  created_at    timestamptz NOT NULL,
  updated_at    timestamptz NOT NULL,
  deleted_at    timestamptz,
  CHECK (org_id IS NULL OR repo_id IS NULL),
  CHECK (repo_id IS NULL OR (repo_include = '{}' AND repo_exclude = '{}')),
  FOREIGN KEY (org_id, enterprise_id) REFERENCES orgs (id, enterprise_id)
);
CREATE INDEX rulesets_enterprise ON rulesets (enterprise_id) WHERE org_id IS NULL AND repo_id IS NULL AND deleted_at IS NULL;
CREATE INDEX rulesets_org ON rulesets (org_id) WHERE org_id IS NOT NULL AND deleted_at IS NULL;
CREATE INDEX rulesets_repo ON rulesets (repo_id) WHERE repo_id IS NOT NULL AND deleted_at IS NULL;

-- A repo ruleset is in its repo's enterprise.
-- +goose StatementBegin
CREATE FUNCTION hagane_rulesets_tenant() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NEW.repo_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM repos WHERE id = NEW.repo_id AND enterprise_id = NEW.enterprise_id) THEN
    RAISE EXCEPTION 'the repo is in another enterprise' USING ERRCODE = 'check_violation', CONSTRAINT = 'rulesets_repo_tenant';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER rulesets_tenant BEFORE INSERT OR UPDATE OF repo_id, enterprise_id ON rulesets
  FOR EACH ROW EXECUTE FUNCTION hagane_rulesets_tenant();

-- Whether p is one of a ruleset's bypass actors on repo rid. Agents never
-- are: their changes go through the rules, and through a human's approval.
CREATE FUNCTION hagane_ruleset_bypassed(p uuid, rid uuid, bypass jsonb) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(bool_or(
    (a->>'kind' = 'user' AND lower(a->>'name') = lower(pr.login))
    OR (a->>'kind' = 'team' AND EXISTS (
      SELECT 1 FROM team_membership x JOIN teams t ON t.id = x.team_id JOIN repos r ON r.id = rid AND r.org_id = t.org_id
      WHERE x.principal_id = p AND t.slug = a->>'name'))
    OR (a->>'kind' = 'role' AND EXISTS (
      SELECT 1 FROM roles rl JOIN repos r ON r.id = rid
      WHERE rl.level = 'repo' AND rl.name = a->>'name' AND (rl.enterprise_id IS NULL OR rl.enterprise_id = r.enterprise_id)
        AND hagane_role_perms(ARRAY[rl.id]) <@ hagane_principal_repo_perms(p, rid)))), false)
  FROM principals pr, jsonb_array_elements(bypass) a
  WHERE pr.id = p AND pr.deleted_at IS NULL AND pr.kind <> 'agent'
$$;

-- The live, enabled rulesets that may apply to repo rid (its enterprise's,
-- its org's and its own), with whether p bypasses each. Ref and repo name
-- conditions are matched by internal/rules.
CREATE FUNCTION hagane_repo_rulesets(p uuid, rid uuid)
RETURNS TABLE (id uuid, name text, level text, target text, enforcement text, ref_include text[], ref_exclude text[],
               repo_include text[], repo_exclude text[], rules jsonb, bypassed boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.name,
    CASE WHEN s.repo_id IS NOT NULL THEN 'repo' WHEN s.org_id IS NOT NULL THEN 'org' ELSE 'enterprise' END,
    s.target, s.enforcement, s.ref_include, s.ref_exclude, s.repo_include, s.repo_exclude, s.rules,
    hagane_ruleset_bypassed(p, rid, s.bypass)
  FROM repos r JOIN rulesets s ON s.enterprise_id = r.enterprise_id
    AND (s.repo_id = r.id OR s.org_id = r.org_id OR (s.org_id IS NULL AND s.repo_id IS NULL))
  WHERE r.id = rid AND s.deleted_at IS NULL AND s.enforcement <> 'disabled'
  ORDER BY s.created_at, s.id
$$;

-- The same by gitdb's ids, for the AuthzProvider, with the repo's name
-- for its conditions.
CREATE FUNCTION hagane_gitdb_rulesets(gp bigint, grid bigint)
RETURNS TABLE (id uuid, name text, level text, target text, enforcement text, ref_include text[], ref_exclude text[],
               repo_include text[], repo_exclude text[], rules jsonb, bypassed boolean, repo_name text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT x.*, r.name FROM principals pr JOIN repos r ON r.gitdb_id = grid AND r.deleted_at IS NULL,
    hagane_repo_rulesets(pr.id, r.id) x
  WHERE pr.gitdb_id = gp AND pr.deleted_at IS NULL
$$;

-- An evaluate-mode ruleset's would-be refusal of a git write, audited for
-- the AuthzProvider (which has no request transaction).
-- +goose StatementBegin
CREATE FUNCTION hagane_audit_ruleset_evaluated(gp bigint, grid bigint, rs uuid, op text, ref text, rule text, at timestamptz)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  pr principals;
  r  repos;
BEGIN
  SELECT * INTO pr FROM principals WHERE gitdb_id = gp;
  SELECT * INTO r FROM repos WHERE gitdb_id = grid;
  IF r.id IS NULL THEN
    RETURN;
  END IF;
  INSERT INTO audit_log (enterprise_id, at, event, operation, actor_id, actor_login, actor_kind, on_behalf_of,
    on_behalf_login, resource, detail)
  VALUES (r.enterprise_id, at, 'ruleset.evaluated', 'git', pr.id, coalesce(pr.login, ''), coalesce(pr.kind, ''),
    pr.on_behalf_of, coalesce((SELECT login FROM principals WHERE id = pr.on_behalf_of), ''), 'repo:' || r.id,
    jsonb_build_object('ruleset', rs, 'op', op, 'ref', ref, 'rule', rule));
END $$;
-- +goose StatementEnd

-- gitdb forgets its answers when a ruleset changes (rare).
-- +goose StatementBegin
CREATE FUNCTION hagane_rulesets_authz_notify() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM pg_notify('hagane_authz', '{"all":true}');
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER rulesets_authz AFTER INSERT OR UPDATE OR DELETE ON rulesets
  FOR EACH STATEMENT EXECUTE FUNCTION hagane_rulesets_authz_notify();

-- ---- Policies ----

-- Visible in the tenant (the API gates each level's reads by permission);
-- written by who holds the level's write permission.
CREATE FUNCTION hagane_ruleset_writable(eid uuid, oid uuid, rid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT eid = hagane_current_enterprise() AND CASE
    WHEN rid IS NOT NULL THEN 'repo.rulesets.write' = ANY(hagane_request_repo_perms(rid))
    WHEN oid IS NOT NULL THEN 'org.rulesets.write' = ANY(hagane_principal_org_perms(hagane_current_principal(), oid))
    ELSE 'enterprise.rulesets.write' = ANY(hagane_principal_enterprise_perms(hagane_current_principal(), eid)) END
$$;

ALTER TABLE rulesets ENABLE ROW LEVEL SECURITY;
CREATE POLICY rulesets_tenant ON rulesets FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise());
CREATE POLICY rulesets_insert ON rulesets FOR INSERT TO hagane_app
  WITH CHECK (hagane_ruleset_writable(enterprise_id, org_id, repo_id));
CREATE POLICY rulesets_update ON rulesets FOR UPDATE TO hagane_app
  USING (hagane_ruleset_writable(enterprise_id, org_id, repo_id))
  WITH CHECK (hagane_ruleset_writable(enterprise_id, org_id, repo_id));

GRANT SELECT, INSERT, UPDATE ON rulesets TO hagane_app;
REVOKE ALL ON FUNCTION hagane_rulesets_tenant(), hagane_ruleset_bypassed(uuid, uuid, jsonb), hagane_repo_rulesets(uuid, uuid),
  hagane_gitdb_rulesets(bigint, bigint), hagane_audit_ruleset_evaluated(bigint, bigint, uuid, text, text, text, timestamptz),
  hagane_rulesets_authz_notify(), hagane_ruleset_writable(uuid, uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_repo_rulesets(uuid, uuid), hagane_gitdb_rulesets(bigint, bigint),
  hagane_audit_ruleset_evaluated(bigint, bigint, uuid, text, text, text, timestamptz),
  hagane_ruleset_writable(uuid, uuid, uuid) TO hagane_app;

-- +goose Down
DROP TABLE rulesets;
DROP FUNCTION hagane_ruleset_writable(uuid, uuid, uuid);
DROP FUNCTION hagane_rulesets_authz_notify();
DROP FUNCTION hagane_audit_ruleset_evaluated(bigint, bigint, uuid, text, text, text, timestamptz);
DROP FUNCTION hagane_gitdb_rulesets(bigint, bigint);
DROP FUNCTION hagane_repo_rulesets(uuid, uuid);
DROP FUNCTION hagane_ruleset_bypassed(uuid, uuid, jsonb);
DROP FUNCTION hagane_rulesets_tenant();
