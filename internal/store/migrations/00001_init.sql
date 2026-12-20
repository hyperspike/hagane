-- +goose Up
-- Hagane's first schema: tenancy (enterprise > org > repo), principals and
-- credentials, roles as data, grants, approvals, idempotency keys, the audit
-- log and deleted-branch tombstones.
--
-- Row-level security. The migrator owns every table and function, and the
-- server connects as hagane_app, which owns nothing. RLS applies to
-- hagane_app and not to the owner (no FORCE), so the SECURITY DEFINER
-- functions below see every row and the server sees only what its caller
-- may. Each request runs in one transaction that sets hagane.principal_id
-- and hagane.credential_id (store.Tx).
--
-- RLS enforces visibility and tenancy. The server still enforces each
-- operation's x-permission, using the same functions, so a list query and a
-- permission check never disagree.

-- +goose StatementBegin
DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'hagane_app') THEN
    CREATE ROLE hagane_app NOLOGIN;
  END IF;
END $$;
-- +goose StatementEnd

CREATE TABLE enterprises (
  id         uuid PRIMARY KEY,
  slug       text NOT NULL,
  name       text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX enterprises_slug ON enterprises (lower(slug));

-- A principal is a user, a bot or an agent. An agent acts for a human
-- (on_behalf_of): what it may do is the intersection of its own grants and
-- that human's. Every principal belongs to one enterprise for now (managed
-- users); multi-enterprise users are open (architecture §8, 9).
CREATE TABLE principals (
  id            uuid PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  login         text NOT NULL,
  kind          text NOT NULL CHECK (kind IN ('user', 'bot', 'agent')),
  on_behalf_of  uuid REFERENCES principals,
  display_name  text NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL DEFAULT now(),
  deleted_at    timestamptz,
  CHECK ((kind = 'agent') = (on_behalf_of IS NOT NULL))
);
CREATE UNIQUE INDEX principals_login ON principals (lower(login));

CREATE TABLE orgs (
  id            uuid PRIMARY KEY,
  enterprise_id uuid NOT NULL REFERENCES enterprises,
  login         text NOT NULL,
  name          text NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL DEFAULT now(),
  deleted_at    timestamptz,
  UNIQUE (id, enterprise_id)
);
CREATE UNIQUE INDEX orgs_login ON orgs (lower(login));

-- Roles are data. Built-in roles (enterprise_id NULL) are synced from
-- spec/permissions.yaml by store.SyncBuiltinRoles; custom roles belong to
-- an enterprise. role_permissions is flattened (extends already applied).
-- An org role may carry a repo role it grants on every repo of the org
-- (org owner: repo admin).
CREATE TABLE roles (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid REFERENCES enterprises,
  level         text NOT NULL CHECK (level IN ('repo', 'org')),
  name          text NOT NULL,
  repo_role_id  uuid REFERENCES roles,
  CHECK (repo_role_id IS NULL OR level = 'org')
);
CREATE UNIQUE INDEX roles_name ON roles (coalesce(enterprise_id, '00000000-0000-0000-0000-000000000000'), level, name);

CREATE TABLE role_permissions (
  role_id    uuid NOT NULL REFERENCES roles ON DELETE CASCADE,
  permission text NOT NULL,
  PRIMARY KEY (role_id, permission)
);

CREATE TABLE org_members (
  org_id       uuid NOT NULL REFERENCES orgs,
  principal_id uuid NOT NULL REFERENCES principals,
  role_id      uuid NOT NULL REFERENCES roles,
  PRIMARY KEY (org_id, principal_id)
);

CREATE TABLE repos (
  id             uuid PRIMARY KEY,
  enterprise_id  uuid NOT NULL,
  org_id         uuid NOT NULL,
  name           text NOT NULL,
  description    text NOT NULL DEFAULT '',
  visibility     text NOT NULL CHECK (visibility IN ('public', 'limited', 'internal', 'private')),
  default_branch text NOT NULL,
  object_format  text NOT NULL CHECK (object_format IN ('sha1', 'sha256')),
  archived       boolean NOT NULL DEFAULT false,
  version        bigint NOT NULL DEFAULT 1,
  created_at     timestamptz NOT NULL,
  updated_at     timestamptz NOT NULL,
  deleted_at     timestamptz,
  -- A repo is in its org's enterprise: the tenant key can't drift.
  FOREIGN KEY (org_id, enterprise_id) REFERENCES orgs (id, enterprise_id)
);
-- Names are unique among live repos; a deleted repo keeps its name until a
-- new repo takes it, and then can't be restored under it.
CREATE UNIQUE INDEX repos_live_name ON repos (org_id, lower(name)) WHERE deleted_at IS NULL;
CREATE INDEX repos_org_name ON repos (org_id, name COLLATE "C");

-- A repo grant counts only while the principal is a member of the repo's
-- org: collaborators don't bypass owner visibility (architecture §4.4).
CREATE TABLE repo_grants (
  repo_id      uuid NOT NULL REFERENCES repos,
  principal_id uuid NOT NULL REFERENCES principals,
  role_id      uuid NOT NULL REFERENCES roles,
  PRIMARY KEY (repo_id, principal_id)
);

-- Credentials: API tokens and UI sessions, stored as SHA-256 of the secret.
-- permissions NULL is unrestricted (a session, or a classic full-access
-- token); repo_ids NULL is every repo. A credential only narrows.
CREATE TABLE credentials (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  principal_id uuid NOT NULL REFERENCES principals,
  kind         text NOT NULL CHECK (kind IN ('token', 'session')),
  secret_hash  bytea NOT NULL UNIQUE,
  permissions  text[],
  repo_ids     uuid[],
  created_at   timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz,
  revoked_at   timestamptz
);

-- Approvals for x-agent: approve operations. The state stored is pending,
-- approved, rejected or used; expired is computed from expires_at.
CREATE TABLE approvals (
  id             uuid PRIMARY KEY,
  enterprise_id  uuid NOT NULL REFERENCES enterprises,
  agent_id       uuid NOT NULL REFERENCES principals,
  on_behalf_of   uuid NOT NULL REFERENCES principals,
  operation      text NOT NULL,
  method         text NOT NULL,
  path           text NOT NULL,
  body           jsonb,
  request_digest text NOT NULL,
  state          text NOT NULL CHECK (state IN ('pending', 'approved', 'rejected', 'used')),
  reason         text NOT NULL DEFAULT '',
  requested_at   timestamptz NOT NULL,
  expires_at     timestamptz NOT NULL,
  decided_by     uuid REFERENCES principals,
  decided_at     timestamptz
);
CREATE INDEX approvals_agent ON approvals (agent_id, requested_at DESC, id);
CREATE INDEX approvals_human ON approvals (on_behalf_of, requested_at DESC, id);

CREATE TABLE idempotency_keys (
  principal_id uuid NOT NULL REFERENCES principals,
  key          text NOT NULL,
  operation    text NOT NULL,
  resource_id  uuid NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (principal_id, key)
);

-- The audit log, written in the same transaction as the change it records.
-- hagane_app may insert and read, never update or delete. Logins are copied
-- so a record stays readable after its principal is gone. The hash chain
-- and anchors (architecture §4.9) come with the audit slice.
CREATE TABLE audit_log (
  id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  enterprise_id    uuid NOT NULL REFERENCES enterprises,
  at               timestamptz NOT NULL DEFAULT now(),
  event            text NOT NULL,
  operation        text NOT NULL,
  actor_id         uuid,
  actor_login      text NOT NULL DEFAULT '',
  actor_kind       text NOT NULL DEFAULT '',
  on_behalf_of     uuid,
  on_behalf_login  text NOT NULL DEFAULT '',
  credential_id    uuid,
  resource         text NOT NULL DEFAULT '',
  approval_id      uuid,
  approved_by      uuid,
  approved_by_login text NOT NULL DEFAULT ''
);
CREATE INDEX audit_log_enterprise ON audit_log (enterprise_id, id);

-- Branches live in gitdb. A deleted branch leaves a tombstone here so it
-- can be restored (soft delete everywhere).
CREATE TABLE deleted_branches (
  repo_id    uuid NOT NULL REFERENCES repos,
  name       text NOT NULL,
  commit_id  text NOT NULL,
  deleted_at timestamptz NOT NULL,
  PRIMARY KEY (repo_id, name)
);

-- ---- Request context ----

CREATE FUNCTION hagane_current_principal() RETURNS uuid
LANGUAGE sql STABLE AS $$
  SELECT nullif(current_setting('hagane.principal_id', true), '')::uuid
$$;

CREATE FUNCTION hagane_current_credential() RETURNS uuid
LANGUAGE sql STABLE AS $$
  SELECT nullif(current_setting('hagane.credential_id', true), '')::uuid
$$;

-- The caller's enterprise: the RLS tenant key.
CREATE FUNCTION hagane_current_enterprise() RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT enterprise_id FROM principals WHERE id = hagane_current_principal() AND deleted_at IS NULL
$$;

-- ---- The permission function ----

CREATE FUNCTION hagane_role_perms(role_ids uuid[]) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(array_agg(DISTINCT permission ORDER BY permission), '{}')
  FROM role_permissions WHERE role_id = ANY(role_ids)
$$;

CREATE FUNCTION hagane_intersect(a text[], b text[]) RETURNS text[]
LANGUAGE sql IMMUTABLE AS $$
  SELECT coalesce(array_agg(x ORDER BY x), '{}') FROM (SELECT unnest(a) INTERSECT SELECT unnest(b)) AS t(x)
$$;

-- What a repo's visibility gives a principal with no role: built-in
-- repo/read when the repo is public, limited (signed in) or internal (same
-- enterprise). p may be NULL (anonymous).
CREATE FUNCTION hagane_visibility_repo_perms(p uuid, rid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_role_perms(array_agg(rl.id))
  FROM repos r
  LEFT JOIN principals pr ON pr.id = p AND pr.deleted_at IS NULL
  JOIN roles rl ON rl.enterprise_id IS NULL AND rl.level = 'repo' AND rl.name = 'read'
  WHERE r.id = rid
    AND (r.visibility = 'public'
      OR (r.visibility = 'limited' AND pr.id IS NOT NULL)
      OR (r.visibility = 'internal' AND pr.enterprise_id = r.enterprise_id))
$$;

-- A principal's own permissions on a repo: visibility, repo grants (while
-- an org member) and the repo role its org role carries. No agent cap and
-- no credential narrowing.
CREATE FUNCTION hagane_own_repo_perms(p uuid, rid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH r AS (SELECT id, org_id FROM repos WHERE id = rid),
  m AS (
    SELECT om.role_id FROM org_members om JOIN r ON om.org_id = r.org_id
    JOIN principals pr ON pr.id = om.principal_id AND pr.deleted_at IS NULL
    WHERE om.principal_id = p
  ),
  granted AS (
    SELECT g.role_id FROM repo_grants g WHERE g.repo_id = rid AND g.principal_id = p AND EXISTS (SELECT 1 FROM m)
    UNION
    SELECT o.repo_role_id FROM m JOIN roles o ON o.id = m.role_id WHERE o.repo_role_id IS NOT NULL
  )
  SELECT ARRAY(
    SELECT unnest(hagane_visibility_repo_perms(p, rid))
    UNION SELECT unnest(hagane_role_perms(ARRAY(SELECT role_id FROM granted)))
    ORDER BY 1)
$$;

-- What a principal holds on a repo: its own permissions, and for an agent
-- the intersection with its human's.
CREATE FUNCTION hagane_principal_repo_perms(p uuid, rid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT CASE WHEN pr.kind = 'agent'
    THEN hagane_intersect(hagane_own_repo_perms(p, rid), hagane_own_repo_perms(pr.on_behalf_of, rid))
    ELSE hagane_own_repo_perms(p, rid) END
  FROM (SELECT NULL) AS one LEFT JOIN principals pr ON pr.id = p
$$;

-- What a request may do on a repo: the principal's permissions narrowed by
-- its credential. A repo-restricted token has, on other repos, only what
-- visibility gives; a token's permission list caps everything.
-- +goose StatementBegin
CREATE FUNCTION hagane_effective_repo_perms(p uuid, c uuid, rid uuid) RETURNS text[]
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  perms text[] := hagane_principal_repo_perms(p, rid);
  cred credentials;
BEGIN
  IF c IS NULL THEN
    RETURN perms;
  END IF;
  SELECT * INTO cred FROM credentials WHERE id = c;
  IF NOT FOUND THEN
    RETURN '{}';
  END IF;
  IF cred.repo_ids IS NOT NULL AND NOT rid = ANY(cred.repo_ids) THEN
    perms := hagane_visibility_repo_perms(p, rid);
  END IF;
  IF cred.permissions IS NOT NULL THEN
    perms := hagane_intersect(perms, cred.permissions);
  END IF;
  RETURN perms;
END $$;
-- +goose StatementEnd

CREATE FUNCTION hagane_request_repo_perms(rid uuid) RETURNS text[]
LANGUAGE sql STABLE AS $$
  SELECT hagane_effective_repo_perms(hagane_current_principal(), hagane_current_credential(), rid)
$$;

-- Org permissions: built-in org/viewer for everyone, plus the org role. An
-- agent gets its human's org role (to be capped like repos when agents get
-- org roles of their own).
CREATE FUNCTION hagane_principal_org_perms(p uuid, oid uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH who AS (
    SELECT CASE WHEN kind = 'agent' THEN on_behalf_of ELSE id END AS id
    FROM principals WHERE id = p AND deleted_at IS NULL
  )
  SELECT hagane_role_perms(ARRAY(
    SELECT id FROM roles WHERE enterprise_id IS NULL AND level = 'org' AND name = 'viewer'
    UNION SELECT om.role_id FROM org_members om JOIN who ON om.principal_id = who.id WHERE om.org_id = oid))
$$;

-- ---- Lookups the server makes before RLS can help ----

-- The credential for a secret's hash, if it is live, with its principal.
CREATE FUNCTION hagane_authenticate(secret bytea, at timestamptz)
RETURNS TABLE (credential_id uuid, credential_kind text, permissions text[], repo_ids uuid[],
               principal_id uuid, login text, kind text, enterprise_id uuid,
               on_behalf_of uuid, on_behalf_login text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT c.id, c.kind, c.permissions, c.repo_ids, p.id, p.login, p.kind, p.enterprise_id,
         p.on_behalf_of, coalesce(h.login, '')
  FROM credentials c
  JOIN principals p ON p.id = c.principal_id AND p.deleted_at IS NULL
  LEFT JOIN principals h ON h.id = p.on_behalf_of
  WHERE c.secret_hash = secret AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > at)
$$;

-- Resolves a repo by owner and name (the live one first, else the most
-- recently deleted) or by id, and returns what the request may do on it
-- (effective) and what its principal holds without the credential (held).
-- The server answers 404 when neither lets the caller see it.
CREATE FUNCTION hagane_authorize_repo(owner text, repo_name text, rid uuid)
RETURNS TABLE (repo_id uuid, deleted boolean, effective text[], held text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH r AS (
    SELECT r.id, r.deleted_at IS NOT NULL AS deleted
    FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE (rid IS NOT NULL AND r.id = rid)
       OR (rid IS NULL AND lower(o.login) = lower(owner) AND lower(r.name) = lower(repo_name))
    ORDER BY r.deleted_at IS NOT NULL, r.deleted_at DESC
    LIMIT 1
  )
  SELECT r.id, r.deleted,
         hagane_effective_repo_perms(hagane_current_principal(), hagane_current_credential(), r.id),
         hagane_principal_repo_perms(hagane_current_principal(), r.id)
  FROM r
$$;

-- The org and what the request may do in it (effective) and what its
-- principal holds (held).
CREATE FUNCTION hagane_authorize_org(org_login text)
RETURNS TABLE (org_id uuid, effective text[], held text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH o AS (SELECT id FROM orgs WHERE lower(login) = lower(org_login) AND deleted_at IS NULL),
  held AS (SELECT o.id, hagane_principal_org_perms(hagane_current_principal(), o.id) AS perms FROM o),
  cred AS (SELECT permissions FROM credentials WHERE id = hagane_current_credential())
  SELECT held.id,
         CASE WHEN (SELECT permissions FROM cred) IS NULL THEN held.perms
              ELSE hagane_intersect(held.perms, (SELECT permissions FROM cred)) END,
         held.perms
  FROM held
$$;

-- ---- Policies ----

ALTER TABLE enterprises ENABLE ROW LEVEL SECURITY;
CREATE POLICY enterprises_read ON enterprises FOR SELECT TO hagane_app USING (true);

ALTER TABLE orgs ENABLE ROW LEVEL SECURITY;
CREATE POLICY orgs_read ON orgs FOR SELECT TO hagane_app USING (true);

ALTER TABLE principals ENABLE ROW LEVEL SECURITY;
CREATE POLICY principals_tenant ON principals FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise());

ALTER TABLE roles ENABLE ROW LEVEL SECURITY;
CREATE POLICY roles_read ON roles FOR SELECT TO hagane_app
  USING (enterprise_id IS NULL OR enterprise_id = hagane_current_enterprise());
ALTER TABLE role_permissions ENABLE ROW LEVEL SECURITY;
CREATE POLICY role_permissions_read ON role_permissions FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM roles r WHERE r.id = role_id));

ALTER TABLE org_members ENABLE ROW LEVEL SECURITY;
CREATE POLICY org_members_tenant ON org_members FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM orgs o WHERE o.id = org_id AND o.enterprise_id = hagane_current_enterprise()));

ALTER TABLE repos ENABLE ROW LEVEL SECURITY;
CREATE POLICY repos_visible ON repos FOR SELECT TO hagane_app
  USING (cardinality(hagane_request_repo_perms(id)) > 0);
CREATE POLICY repos_update ON repos FOR UPDATE TO hagane_app
  USING (cardinality(hagane_request_repo_perms(id)) > 0);
CREATE POLICY repos_insert ON repos FOR INSERT TO hagane_app
  WITH CHECK (cardinality(hagane_principal_org_perms(hagane_current_principal(), org_id)) > 0
    AND enterprise_id = hagane_current_enterprise());

ALTER TABLE repo_grants ENABLE ROW LEVEL SECURITY;
CREATE POLICY repo_grants_visible ON repo_grants FOR SELECT TO hagane_app
  USING (EXISTS (SELECT 1 FROM repos r WHERE r.id = repo_id));

ALTER TABLE credentials ENABLE ROW LEVEL SECURITY;
CREATE POLICY credentials_own ON credentials FOR SELECT TO hagane_app
  USING (principal_id = hagane_current_principal());

ALTER TABLE approvals ENABLE ROW LEVEL SECURITY;
CREATE POLICY approvals_parties ON approvals FOR ALL TO hagane_app
  USING (agent_id = hagane_current_principal() OR on_behalf_of = hagane_current_principal())
  WITH CHECK (enterprise_id = hagane_current_enterprise());

ALTER TABLE idempotency_keys ENABLE ROW LEVEL SECURITY;
CREATE POLICY idempotency_keys_own ON idempotency_keys FOR ALL TO hagane_app
  USING (principal_id = hagane_current_principal())
  WITH CHECK (principal_id = hagane_current_principal());

ALTER TABLE audit_log ENABLE ROW LEVEL SECURITY;
CREATE POLICY audit_log_tenant ON audit_log FOR SELECT TO hagane_app
  USING (enterprise_id = hagane_current_enterprise());
CREATE POLICY audit_log_append ON audit_log FOR INSERT TO hagane_app
  WITH CHECK (enterprise_id = hagane_current_enterprise());

ALTER TABLE deleted_branches ENABLE ROW LEVEL SECURITY;
CREATE POLICY deleted_branches_visible ON deleted_branches FOR ALL TO hagane_app
  USING (EXISTS (SELECT 1 FROM repos r WHERE r.id = repo_id))
  WITH CHECK (EXISTS (SELECT 1 FROM repos r WHERE r.id = repo_id));

-- ---- Grants ----

GRANT SELECT ON enterprises, orgs, principals, roles, role_permissions, org_members,
  repo_grants, credentials TO hagane_app;
GRANT SELECT, INSERT, UPDATE ON repos, approvals TO hagane_app;
GRANT SELECT, INSERT ON idempotency_keys, audit_log TO hagane_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON deleted_branches TO hagane_app;
REVOKE ALL ON ALL FUNCTIONS IN SCHEMA public FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_current_principal(), hagane_current_credential(),
  hagane_current_enterprise(), hagane_role_perms(uuid[]), hagane_intersect(text[], text[]),
  hagane_visibility_repo_perms(uuid, uuid), hagane_own_repo_perms(uuid, uuid),
  hagane_principal_repo_perms(uuid, uuid), hagane_effective_repo_perms(uuid, uuid, uuid),
  hagane_request_repo_perms(uuid), hagane_principal_org_perms(uuid, uuid),
  hagane_authenticate(bytea, timestamptz), hagane_authorize_repo(text, text, uuid),
  hagane_authorize_org(text) TO hagane_app;

-- +goose Down
DROP TABLE deleted_branches, audit_log, idempotency_keys, approvals, credentials, repo_grants,
  repos, org_members, role_permissions, roles, orgs, principals, enterprises CASCADE;
DROP FUNCTION IF EXISTS hagane_current_principal, hagane_current_credential, hagane_current_enterprise,
  hagane_role_perms, hagane_intersect, hagane_visibility_repo_perms, hagane_own_repo_perms,
  hagane_principal_repo_perms, hagane_effective_repo_perms, hagane_request_repo_perms,
  hagane_principal_org_perms, hagane_authenticate, hagane_authorize_repo, hagane_authorize_org;
