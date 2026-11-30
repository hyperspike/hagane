-- +goose Up
-- Every credential belongs to one organization (docs/decisions/
-- portal-admin.md, "Credentials belong to one organization"). A request
-- authenticated with one acts only there: the organization is set in the
-- transaction (app.org_id, cb_org()), and scope_access, which every
-- access predicate reads, shows only that organization's rows. A leaked
-- token exposes one tenant, not every organization its owner belongs to.

------------------------------------------------------------------------------
-- The acting organization
------------------------------------------------------------------------------

-- Set per transaction by postgres.WithActorTx next to app.principal_id.
-- Unset, empty or the nil UUID means none.
CREATE FUNCTION cb_org() RETURNS uuid
LANGUAGE sql STABLE PARALLEL SAFE AS
$$ SELECT NULLIF(NULLIF(current_setting('app.org_id', true), '')::uuid,
                 '00000000-0000-0000-0000-000000000000'::uuid) $$;

-- Whether a row of organization org is in reach of this transaction. A
-- request (any auth method: pat, oauth, portal) must name its
-- organization and reaches only that one; with none named it reaches
-- nothing. Internal work with no auth method (workers, IdP group sync at
-- sign-in) is not bound to an organization. Like cb_auth_method(), this
-- guards against Go bugs, not against arbitrary SQL from a compromised app
-- process.
CREATE FUNCTION cb_org_ok(org uuid) RETURNS boolean
LANGUAGE sql STABLE PARALLEL SAFE AS
$$ SELECT CASE WHEN cb_org() IS NOT NULL THEN org IS NOT DISTINCT FROM cb_org()
               ELSE cb_auth_method() = '' END $$;

-- Every policy that checks access reads scope_access as the app role, so
-- this one predicate binds them all to the acting organization.
DROP POLICY app_select ON scope_access;
CREATE POLICY app_select ON scope_access FOR SELECT TO codeboard_app
    USING (principal_id = cb_principal() AND cb_org_ok(org_id));

------------------------------------------------------------------------------
-- Own rows that do not go through scope_access
------------------------------------------------------------------------------

DROP POLICY app_select ON agents;
CREATE POLICY app_select ON agents FOR SELECT TO codeboard_app
    USING ((principal_id = cb_principal() AND cb_org_ok(org_id))
           OR id IN (SELECT p.agent_id FROM agent_presence p
                     WHERE p.scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal())));
-- A new agent works in the acting organization, where its principal is an
-- active member.
DROP POLICY app_insert ON agents;
CREATE POLICY app_insert ON agents FOR INSERT TO codeboard_app
    WITH CHECK (principal_id = cb_principal() AND retired_at IS NULL AND org_id IS NOT NULL AND cb_org_ok(org_id)
                AND org_id IN (SELECT om.org_id FROM org_members om
                               WHERE om.principal_id = cb_principal() AND om.status = 'active'));
DROP POLICY app_update ON agents;
CREATE POLICY app_update ON agents FOR UPDATE TO codeboard_app
    USING (principal_id = cb_principal() AND cb_org_ok(org_id))
    WITH CHECK (principal_id = cb_principal() AND cb_org_ok(org_id));

-- Sessions of the agents you can see (your own included).
DROP POLICY app_select ON agent_sessions;
CREATE POLICY app_select ON agent_sessions FOR SELECT TO codeboard_app
    USING (agent_id IN (SELECT a.id FROM agents a));

DROP POLICY app_select ON agent_presence;
CREATE POLICY app_select ON agent_presence FOR SELECT TO codeboard_app
    USING ((principal_id = cb_principal() AND cb_org_ok(org_id))
           OR scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));

DROP POLICY app_select ON signal_deliveries;
CREATE POLICY app_select ON signal_deliveries FOR SELECT TO codeboard_app
    USING (cb_org_ok(org_id)
           AND ((agent_id = cb_agent() AND principal_id = cb_principal())
                OR (sender_principal = cb_principal() AND sender_agent IS NOT DISTINCT FROM cb_agent())));

------------------------------------------------------------------------------
-- Definer functions that check the caller's access themselves
------------------------------------------------------------------------------
-- They run as the table owner, whose policy sees every scope_access row, so
-- each adds the organization check to its own predicate. The edit is made
-- on the stored definition and fails loudly if the text is not found.

-- +goose StatementBegin
DO $$
DECLARE
    f   record;
    def text;
    out text;
BEGIN
    FOR f IN SELECT * FROM (VALUES
        ('cb_purge_scope_blobs(uuid,text,text)',
         'a.principal_id = public.cb_principal()', 'a.principal_id = public.cb_principal() AND public.cb_org_ok(a.org_id)'),
        ('cb_grep_graph_source(uuid,text,boolean,boolean,text,integer)',
         'a.principal_id = public.cb_principal()', 'a.principal_id = public.cb_principal() AND public.cb_org_ok(a.org_id)'),
        ('cb_drop_code_graph_layout(uuid)',
         'a.principal_id = public.cb_principal()', 'a.principal_id = public.cb_principal() AND public.cb_org_ok(a.org_id)'),
        ('cb_drop_code_graph_report(uuid)',
         'a.principal_id = public.cb_principal()', 'a.principal_id = public.cb_principal() AND public.cb_org_ok(a.org_id)'),
        ('cb_disable_doc_imports_below_full(uuid,text,text)',
         'a.principal_id = public.cb_principal()', 'a.principal_id = public.cb_principal() AND public.cb_org_ok(a.org_id)'),
        ('cb_promotion_finalize_source(uuid,uuid)',
         'a.principal_id = me', 'a.principal_id = me AND cb_org_ok(a.org_id)'),
        ('cb_portal_deliveries(bigint,bigint,integer)',
         'x.principal_id = d.principal_id', 'x.principal_id = d.principal_id AND public.cb_org_ok(x.org_id)'),
        ('cb_agent_by_credential(bytea)',
         'a.principal_id = public.cb_principal()', 'a.principal_id = public.cb_principal() AND public.cb_org_ok(a.org_id)'),
        -- Signals reach only agents working in the signal's organization.
        ('cb_signal_fan_out(uuid)',
         'WHERE a.retired_at IS NULL', 'WHERE a.retired_at IS NULL AND a.org_id = s.org_id')
    ) AS v(sig, old, new) LOOP
        def := pg_get_functiondef(f.sig::regprocedure);
        IF position(f.old IN def) = 0 THEN
            RAISE EXCEPTION 'organization check: % does not contain %', f.sig, f.old;
        END IF;
        out := replace(def, f.old, f.new);
        EXECUTE out;
    END LOOP;
END;
$$;
-- +goose StatementEnd

------------------------------------------------------------------------------
-- Organizations a person belongs to, for the portal's switcher
------------------------------------------------------------------------------

-- The acting principal's memberships with each organization's root path
-- and name, whichever organization the transaction acts in. It returns
-- nothing about organizations the caller does not belong to.
-- +goose StatementBegin
CREATE FUNCTION cb_my_orgs()
RETURNS TABLE (org_id uuid, path text, name text, status text, handle text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT om.org_id, s.path, s.name, om.status, om.handle
    FROM public.org_members om JOIN public.scopes s ON s.id = om.org_id
    WHERE om.principal_id = public.cb_principal()
    ORDER BY s.path
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_my_orgs() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_my_orgs() TO codeboard_app;

------------------------------------------------------------------------------
-- Credentials carry their organization
------------------------------------------------------------------------------

ALTER TABLE personal_access_tokens ADD COLUMN org_id uuid REFERENCES org_settings (org_id);
ALTER TABLE oauth_refresh_tokens ADD COLUMN org_id uuid REFERENCES org_settings (org_id);
-- Chosen at sign-in: the person's only organization, or the one they pick.
ALTER TABLE oauth_auth_requests ADD COLUMN org_id uuid REFERENCES org_settings (org_id),
    -- Binds the organization choice to the browser that signed in.
    ADD COLUMN chooser_hash text;
-- The organization a portal session currently acts in; the person
-- switches between theirs.
ALTER TABLE portal_sessions ADD COLUMN org_id uuid REFERENCES org_settings (org_id);

-- Each existing credential gets its principal's only organization. One
-- whose principal belongs to several, or to none, is revoked and audited;
-- its owner issues a new one.
CREATE TEMPORARY TABLE single_org ON COMMIT DROP AS
SELECT principal_id, min(org_id::text)::uuid AS org_id FROM org_members
WHERE status = 'active' GROUP BY principal_id HAVING count(*) = 1;

UPDATE personal_access_tokens t SET org_id = s.org_id FROM single_org s WHERE s.principal_id = t.principal_id;
INSERT INTO audit_events (action, target_type, target_id, actor_id, details)
SELECT 'auth.token_revoked', 'personal_access_token', t.id::text, NULL,
       jsonb_build_object('reason', 'organization_binding', 'principal', t.principal_id, 'via', 'migration')
FROM personal_access_tokens t
WHERE t.org_id IS NULL AND t.revoked_at IS NULL AND t.expires_at > now();
UPDATE personal_access_tokens SET revoked_at = now() WHERE org_id IS NULL AND revoked_at IS NULL;
ALTER TABLE personal_access_tokens ADD CONSTRAINT personal_access_tokens_org_check
    CHECK (org_id IS NOT NULL OR revoked_at IS NOT NULL);
CREATE INDEX personal_access_tokens_org_idx ON personal_access_tokens (org_id);

UPDATE oauth_refresh_tokens t SET org_id = s.org_id FROM single_org s WHERE s.principal_id::text = t.subject;
INSERT INTO audit_events (action, target_type, target_id, actor_id, details)
SELECT 'auth.oauth_refresh_revoked', 'oauth_refresh_family', t.family::text, NULL,
       jsonb_build_object('reason', 'organization_binding', 'subject', t.subject, 'client_id', t.client_id, 'via', 'migration')
FROM (SELECT DISTINCT family, subject, client_id FROM oauth_refresh_tokens WHERE org_id IS NULL) t;
DELETE FROM oauth_refresh_tokens WHERE org_id IS NULL;
ALTER TABLE oauth_refresh_tokens ALTER COLUMN org_id SET NOT NULL;
-- Requests in flight finish with an organization chosen at completion.

UPDATE portal_sessions p SET org_id = s.org_id FROM single_org s WHERE s.principal_id = p.principal_id;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00049_org_bound_credentials cannot be reversed'; END $$;
-- +goose StatementEnd
