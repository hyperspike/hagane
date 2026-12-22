-- +goose Up
-- Explicit organization membership (docs/decisions/portal-admin.md,
-- "Organizations and people"). A principal is an account and an
-- organization is a tenant; org_members links the two. Grants require
-- membership, suspension is per organization, and handles belong to the
-- organization instead of the global account.

------------------------------------------------------------------------------
-- The relation
------------------------------------------------------------------------------

CREATE TABLE org_members (
    org_id       uuid NOT NULL REFERENCES org_settings (org_id),
    principal_id uuid NOT NULL REFERENCES principals (id),
    -- pending: pre-created, not yet claimed; its grants give no access.
    -- suspended: grants kept but give no access until lifted.
    status       text NOT NULL DEFAULT 'active' CHECK (status IN ('pending', 'active', 'suspended')),
    source       text NOT NULL CHECK (source IN ('init', 'manual', 'idp', 'scim', 'agent')),
    -- The person part of an agent handle (@dan/codeboard-9f3a1c2e), unique
    -- in the organization and immutable once set.
    handle       text CHECK (handle ~ '^[a-z0-9][a-z0-9-]{1,31}$'),
    added_by     uuid REFERENCES principals (id),
    added_at     timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, principal_id),
    UNIQUE (org_id, handle)
);
CREATE INDEX org_members_principal_idx ON org_members (principal_id);

-- Released handles are per organization: an old address never reaches a
-- new person in that organization, and other organizations are unaffected.
-- Handles released before this migration were global, so each is kept
-- released in every organization.
ALTER TABLE released_handles ADD COLUMN org_id uuid REFERENCES org_settings (org_id);
INSERT INTO released_handles (handle, released_at, org_id)
SELECT r.handle, r.released_at, s.org_id FROM released_handles r CROSS JOIN org_settings s
WHERE r.org_id IS NULL;
DELETE FROM released_handles WHERE org_id IS NULL;
ALTER TABLE released_handles DROP CONSTRAINT released_handles_pkey,
    ALTER COLUMN org_id SET NOT NULL,
    ADD PRIMARY KEY (org_id, handle);

------------------------------------------------------------------------------
-- Access: only active members' grants count
------------------------------------------------------------------------------

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_refresh_scope_access(p uuid) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended('cb_scope_access|' || p::text, 0));
    DELETE FROM scope_access WHERE principal_id = p;
    INSERT INTO scope_access (principal_id, scope_id, org_id, rank, cascade_rank)
    WITH granted AS (
        SELECT c.descendant_id AS scope_id, c.org_id,
               max(cb_role_rank(m.role)) AS rank,
               max(CASE WHEN m.cascade THEN cb_role_rank(m.role) ELSE 0 END) AS cascade_rank
        FROM scope_members m
        JOIN org_members om ON om.org_id = m.org_id AND om.principal_id = m.principal_id
                           AND om.status = 'active'
        JOIN scope_closure c ON c.ancestor_id = m.scope_id
        WHERE m.principal_id = p AND (c.distance = 0 OR m.cascade)
        GROUP BY c.descendant_id, c.org_id
    ), inherited AS (
        SELECT DISTINCT c.ancestor_id AS scope_id, c.org_id
        FROM granted g JOIN scope_closure c ON c.descendant_id = g.scope_id
        WHERE c.distance > 0
    )
    SELECT p, g.scope_id, g.org_id, g.rank, g.cascade_rank FROM granted g
    UNION ALL
    SELECT p, i.scope_id, i.org_id, 0, 0 FROM inherited i
    WHERE NOT EXISTS (SELECT 1 FROM granted g WHERE g.scope_id = i.scope_id);
END;
$$;
-- +goose StatementEnd

-- A status change takes effect on the next transaction, like a revoke.
-- +goose StatementBegin
CREATE FUNCTION cb_org_members_after_write() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF OLD.handle IS NOT NULL THEN
            INSERT INTO released_handles (org_id, handle) VALUES (OLD.org_id, OLD.handle) ON CONFLICT DO NOTHING;
        END IF;
        PERFORM cb_refresh_scope_access(OLD.principal_id);
        RETURN NULL;
    END IF;
    IF TG_OP = 'UPDATE' AND OLD.handle IS NOT NULL AND NEW.handle IS DISTINCT FROM OLD.handle THEN
        -- Only the operator gets here (the guard refuses anyone else).
        INSERT INTO released_handles (org_id, handle) VALUES (OLD.org_id, OLD.handle) ON CONFLICT DO NOTHING;
    END IF;
    IF TG_OP = 'INSERT' OR NEW.status IS DISTINCT FROM OLD.status THEN
        PERFORM cb_refresh_scope_access(NEW.principal_id);
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_org_members_after_write() FROM PUBLIC;

-- Identity columns are fixed, the owner's row is the operator's alone, a
-- handle never changes once set, a released handle is never reissued in
-- its organization, and only a claim (a definer function, running as the
-- operator) moves a pending member to active.
-- +goose StatementBegin
CREATE FUNCTION cb_org_members_before_change() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF TG_OP <> 'DELETE' AND NEW.handle IS NOT NULL
       AND (TG_OP = 'INSERT' OR NEW.handle IS DISTINCT FROM OLD.handle)
       AND EXISTS (SELECT 1 FROM released_handles r WHERE r.org_id = NEW.org_id AND r.handle = NEW.handle) THEN
        RAISE EXCEPTION 'handle % was released in this organization and cannot be reissued', NEW.handle
            USING ERRCODE = 'unique_violation';
    END IF;
    IF cb_is_operator() THEN
        RETURN CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
    END IF;
    IF TG_OP = 'INSERT' THEN
        IF NEW.status = 'active' AND NEW.source NOT IN ('manual', 'agent') THEN
            RAISE EXCEPTION 'members added from the portal have source manual or agent'
                USING ERRCODE = 'check_violation';
        END IF;
        IF NEW.added_by IS DISTINCT FROM cb_principal() THEN
            RAISE EXCEPTION 'the adding principal must be recorded' USING ERRCODE = 'check_violation';
        END IF;
        RETURN NEW;
    END IF;
    IF EXISTS (SELECT 1 FROM org_settings s
               WHERE s.org_id = OLD.org_id AND s.owner_principal_id = OLD.principal_id) THEN
        RAISE EXCEPTION 'the organization owner''s membership is changed only by an operator'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    IF NEW.org_id <> OLD.org_id OR NEW.principal_id <> OLD.principal_id OR NEW.source <> OLD.source
       OR NEW.added_by IS DISTINCT FROM OLD.added_by OR NEW.added_at <> OLD.added_at THEN
        RAISE EXCEPTION 'membership identity and provenance cannot change' USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.handle IS NOT NULL AND NEW.handle IS DISTINCT FROM OLD.handle THEN
        RAISE EXCEPTION 'a handle cannot change once set' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.status = 'pending' AND NEW.status <> 'pending' THEN
        RAISE EXCEPTION 'a pending member becomes active only by claiming the membership'
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF NEW.status = 'pending' AND OLD.status <> 'pending' THEN
        RAISE EXCEPTION 'a member cannot return to pending' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER org_members_before_change BEFORE INSERT OR UPDATE OR DELETE ON org_members
    FOR EACH ROW EXECUTE FUNCTION cb_org_members_before_change();
CREATE TRIGGER org_members_after_write AFTER INSERT OR UPDATE OR DELETE ON org_members
    FOR EACH ROW EXECUTE FUNCTION cb_org_members_after_write();

-- A new organization's owner is its first member.
-- +goose StatementBegin
CREATE FUNCTION cb_org_settings_after_insert() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    INSERT INTO org_members (org_id, principal_id, status, source)
    VALUES (NEW.org_id, NEW.owner_principal_id, 'active', 'init')
    ON CONFLICT (org_id, principal_id) DO UPDATE SET status = 'active', updated_at = now();
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_org_settings_after_insert() FROM PUBLIC;
CREATE TRIGGER org_settings_after_insert AFTER INSERT ON org_settings
    FOR EACH ROW EXECUTE FUNCTION cb_org_settings_after_insert();

-- A grant made by the operator (CLI, bootstrap) or a definer function adds
-- the membership it needs. A grant made through RLS does not: the grantee
-- must already be a member, which the foreign key below enforces.
-- +goose StatementBegin
CREATE FUNCTION cb_scope_members_before_insert() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF cb_is_operator() THEN
        INSERT INTO org_members (org_id, principal_id, status, source, added_by)
        SELECT NEW.org_id, NEW.principal_id, 'active',
               CASE WHEN NEW.source = 'idp' THEN 'idp'
                    WHEN p.kind = 'service' THEN 'agent' ELSE 'manual' END,
               NEW.granted_by
        FROM principals p WHERE p.id = NEW.principal_id
        ON CONFLICT (org_id, principal_id) DO NOTHING;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER scope_members_before_insert BEFORE INSERT ON scope_members
    FOR EACH ROW EXECUTE FUNCTION cb_scope_members_before_insert();

------------------------------------------------------------------------------
-- Agents work in one organization
------------------------------------------------------------------------------

ALTER TABLE agents ADD COLUMN org_id uuid REFERENCES org_settings (org_id);

------------------------------------------------------------------------------
-- Backfill
------------------------------------------------------------------------------

INSERT INTO org_members (org_id, principal_id, status, source)
SELECT s.org_id, s.owner_principal_id, 'active', 'init' FROM org_settings s
ON CONFLICT DO NOTHING;

INSERT INTO org_members (org_id, principal_id, status, source, added_at)
SELECT m.org_id, m.principal_id, 'active',
       CASE WHEN bool_and(m.source = 'idp') THEN 'idp'
            WHEN p.kind = 'service' THEN 'agent' ELSE 'manual' END,
       min(m.created_at)
FROM scope_members m JOIN principals p ON p.id = m.principal_id
GROUP BY m.org_id, m.principal_id, p.kind
ON CONFLICT DO NOTHING;

-- An agent's organization is the one it is present in, else its
-- principal's only organization. An agent spanning several, or with no
-- organization to choose, is retired; its owner registers a new one.
UPDATE agents a SET org_id = x.org_id
FROM (SELECT ap.agent_id, min(ap.org_id::text)::uuid AS org_id FROM agent_presence ap
      GROUP BY ap.agent_id HAVING count(DISTINCT ap.org_id) = 1) x
WHERE x.agent_id = a.id;
UPDATE agents a SET org_id = x.org_id
FROM (SELECT om.principal_id, min(om.org_id::text)::uuid AS org_id FROM org_members om
      GROUP BY om.principal_id HAVING count(*) = 1) x
WHERE a.org_id IS NULL AND x.principal_id = a.principal_id
  AND NOT EXISTS (SELECT 1 FROM agent_presence ap WHERE ap.agent_id = a.id);
UPDATE agents SET retired_at = now() WHERE org_id IS NULL AND retired_at IS NULL;
ALTER TABLE agents ADD CONSTRAINT agents_org_check CHECK (org_id IS NOT NULL OR retired_at IS NOT NULL);

INSERT INTO org_members (org_id, principal_id, status, source)
SELECT DISTINCT a.org_id, a.principal_id, 'active', CASE WHEN p.kind = 'service' THEN 'agent' ELSE 'manual' END
FROM agents a JOIN principals p ON p.id = a.principal_id
WHERE a.org_id IS NOT NULL
ON CONFLICT DO NOTHING;

-- Each handle moves to every organization its principal belongs to; it
-- cannot collide there, because it was unique across the instance.
UPDATE org_members om SET handle = p.handle FROM principals p
WHERE p.id = om.principal_id AND p.handle IS NOT NULL;

ALTER TABLE scope_members ADD CONSTRAINT scope_members_org_member_fk
    FOREIGN KEY (org_id, principal_id) REFERENCES org_members (org_id, principal_id);

------------------------------------------------------------------------------
-- Handles, per organization
------------------------------------------------------------------------------

-- principals.handle is no longer written; a later migration drops it.
DROP FUNCTION cb_claim_principal_handle(text);

-- Gives the acting principal a handle in an organization it belongs to,
-- if it has none there, from base (already normalized by the caller),
-- adding -2, -3, ... on a collision. It returns the handle either way.
-- +goose StatementBegin
CREATE FUNCTION cb_claim_member_handle(p_org uuid, base text) RETURNS text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    me        uuid := public.cb_principal();
    current   text;
    candidate text;
    n         integer := 1;
BEGIN
    IF me IS NULL THEN
        RAISE EXCEPTION 'no acting principal' USING ERRCODE = 'insufficient_privilege';
    END IF;
    SELECT om.handle INTO current FROM public.org_members om
    WHERE om.org_id = p_org AND om.principal_id = me AND om.status = 'active' FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'not an active member of the organization' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF current IS NOT NULL THEN
        RETURN current;
    END IF;
    IF base IS NULL OR base !~ '^[a-z0-9][a-z0-9-]{1,31}$' THEN
        base := 'user';
    END IF;
    PERFORM pg_advisory_xact_lock(hashtextextended('member-handle|' || p_org::text, 0));
    candidate := base;
    WHILE EXISTS (SELECT 1 FROM public.org_members om WHERE om.org_id = p_org AND om.handle = candidate)
       OR EXISTS (SELECT 1 FROM public.released_handles r WHERE r.org_id = p_org AND r.handle = candidate) LOOP
        n := n + 1;
        candidate := left(base, 32 - length(n::text) - 1) || '-' || n::text;
    END LOOP;
    UPDATE public.org_members SET handle = candidate, updated_at = now()
    WHERE org_id = p_org AND principal_id = me;
    RETURN candidate;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_claim_member_handle(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_claim_member_handle(uuid, text) TO codeboard_app;

-- Portal delivery status reads handles in the delivery's organization.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_portal_deliveries(after_seq bigint, before_seq bigint, max_rows integer)
RETURNS TABLE (seq bigint, signal_id uuid, agent_id uuid, agent_name text, agent_serial text,
               principal_handle text, to_session boolean, target_kind text, scope_path text,
               sender_name text, sender_handle text, sender_agent_name text, sender_agent_serial text,
               sender_agent uuid, delivered_at timestamptz, acked boolean, acked_at timestamptz,
               expires_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT d.seq, d.signal_id, d.agent_id, a.name, a.serial, coalesce(me.handle, ''),
           d.session_id IS NOT NULL, s.target_kind, sc.path,
           sp.display_name, coalesce(spm.handle, ''), coalesce(sa.name, ''), coalesce(sa.serial, ''),
           d.sender_agent, d.delivered_at, d.acked_at IS NOT NULL,
           coalesce(d.acked_at, 'epoch'::timestamptz), s.expires_at
    FROM public.signal_deliveries d
    JOIN public.signals s ON s.id = d.signal_id
    JOIN public.agents a ON a.id = d.agent_id AND a.principal_id = d.principal_id
    JOIN public.scopes sc ON sc.id = d.scope_id
    LEFT JOIN public.org_members me ON me.org_id = sc.org_id AND me.principal_id = d.principal_id
    JOIN public.principals sp ON sp.id = d.sender_principal
    LEFT JOIN public.org_members spm ON spm.org_id = sc.org_id AND spm.principal_id = d.sender_principal
    LEFT JOIN public.agents sa ON sa.id = d.sender_agent
    WHERE public.cb_auth_method() = 'portal'
      AND public.cb_agent() IS NULL
      AND d.principal_id = public.cb_principal()
      AND EXISTS (SELECT 1 FROM public.scope_access x
                  WHERE x.principal_id = d.principal_id AND x.scope_id = d.scope_id AND x.rank >= 1)
      AND s.created_at > now() - interval '30 days'
      AND (after_seq <= 0 OR d.seq > after_seq)
      AND (after_seq > 0 OR before_seq <= 0 OR d.seq < before_seq)
    ORDER BY CASE WHEN after_seq > 0 THEN d.seq ELSE -d.seq END
    LIMIT least(greatest(max_rows, 1), 200)
$$;
-- +goose StatementEnd

------------------------------------------------------------------------------
-- IdP provisioning creates the membership before syncing grants
------------------------------------------------------------------------------

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION cb_sync_idp_grants(p_principal uuid, p_issuer text, p_groups text[]) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF p_principal IS NULL OR p_principal IS DISTINCT FROM cb_principal() THEN
        RAISE EXCEPTION 'group sync runs as the signing-in principal' USING ERRCODE = 'insufficient_privilege';
    END IF;
    -- The person has signed in with a linked identity, so a pending
    -- membership is claimed; a suspended one stays suspended (an
    -- administrator's suspension outranks group membership).
    INSERT INTO org_members (org_id, principal_id, status, source)
    SELECT DISTINCT g.org_id, p_principal, 'active', 'idp'
    FROM idp_group_mappings g
    WHERE g.issuer = p_issuer AND g.group_name = ANY (p_groups)
    ON CONFLICT (org_id, principal_id) DO UPDATE SET status = 'active', updated_at = now()
        WHERE org_members.status = 'pending';
    DELETE FROM scope_members m
    WHERE m.principal_id = p_principal AND m.source = 'idp'
      AND (m.idp_issuer = p_issuer OR m.idp_issuer IS NULL)
      AND NOT EXISTS (SELECT 1 FROM idp_group_mappings g
                      WHERE g.issuer = p_issuer AND g.scope_id = m.scope_id
                        AND g.group_name = ANY (p_groups));
    INSERT INTO scope_members (org_id, scope_id, principal_id, role, cascade, granted_by, source, idp_issuer)
    SELECT DISTINCT ON (g.scope_id) g.org_id, g.scope_id, p_principal, g.role, g.cascade, NULL, 'idp', p_issuer
    FROM idp_group_mappings g
    WHERE g.issuer = p_issuer AND g.group_name = ANY (p_groups)
    ORDER BY g.scope_id, cb_role_rank(g.role) DESC, g.cascade DESC
    ON CONFLICT (scope_id, principal_id) DO UPDATE
        SET role = EXCLUDED.role, cascade = EXCLUDED.cascade, idp_issuer = EXCLUDED.idp_issuer, updated_at = now()
        WHERE scope_members.source = 'idp'
          AND (scope_members.idp_issuer = EXCLUDED.idp_issuer OR scope_members.idp_issuer IS NULL)
          AND (scope_members.role, scope_members.cascade, scope_members.idp_issuer)
              IS DISTINCT FROM (EXCLUDED.role, EXCLUDED.cascade, EXCLUDED.idp_issuer);
END;
$$;
-- +goose StatementEnd

------------------------------------------------------------------------------
-- Row-level security and privileges
------------------------------------------------------------------------------

ALTER TABLE org_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE org_members FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON org_members TO codeboard_operator USING (true) WITH CHECK (true);

-- Members read their organization's member list (the people they could
-- already see through grants and history), and everyone reads their own
-- memberships, pending or suspended included.
CREATE POLICY app_select ON org_members FOR SELECT TO codeboard_app
    USING (principal_id = cb_principal()
           OR org_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
-- Only a cascading maintainer of the organization root writes it; the
-- guard trigger keeps the owner's row for the operator.
CREATE POLICY app_insert ON org_members FOR INSERT TO codeboard_app
    WITH CHECK (org_id IN (SELECT a.scope_id FROM scope_access a
                           WHERE a.principal_id = cb_principal() AND a.cascade_rank >= 3));
CREATE POLICY app_update ON org_members FOR UPDATE TO codeboard_app
    USING (org_id IN (SELECT a.scope_id FROM scope_access a
                      WHERE a.principal_id = cb_principal() AND a.cascade_rank >= 3))
    WITH CHECK (org_id IN (SELECT a.scope_id FROM scope_access a
                           WHERE a.principal_id = cb_principal() AND a.cascade_rank >= 3));
CREATE POLICY app_delete ON org_members FOR DELETE TO codeboard_app
    USING (org_id IN (SELECT a.scope_id FROM scope_access a
                      WHERE a.principal_id = cb_principal() AND a.cascade_rank >= 3));

-- Released handles are now per organization, so tenant data: members
-- read their organization's (the handle guard checks them).
ALTER TABLE released_handles ENABLE ROW LEVEL SECURITY;
ALTER TABLE released_handles FORCE ROW LEVEL SECURITY;
CREATE POLICY operator_all ON released_handles TO codeboard_operator USING (true) WITH CHECK (true);
CREATE POLICY app_select ON released_handles FOR SELECT TO codeboard_app
    USING (org_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));

GRANT SELECT, INSERT, DELETE ON org_members TO codeboard_app;
GRANT UPDATE (status, handle, updated_at) ON org_members TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON org_members TO codeboard_operator;
GRANT SELECT (org_id) ON agents TO codeboard_app;
GRANT INSERT (org_id) ON agents TO codeboard_app;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00048_org_members cannot be reversed'; END $$;
-- +goose StatementEnd
