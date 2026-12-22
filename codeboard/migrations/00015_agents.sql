-- +goose Up
-- Agents and sessions: who, below a principal, a call or a signal comes
-- from. See docs/decisions/client-identity.md.
--
-- A principal holds scope permissions. An agent is one worktree on one
-- machine (or one CI pipeline). It has its own credential, which keeps its
-- private data (inbox deliveries, added with signals) out of reach of the
-- principal's other agents. A session is one client process in an agent.

------------------------------------------------------------------------------
-- Person handles: the "dan" in @dan/codeboard-9f3a1c2e
------------------------------------------------------------------------------

ALTER TABLE principals ADD COLUMN handle text UNIQUE
    CHECK (handle ~ '^[a-z0-9][a-z0-9-]{1,31}$');

-- Handles that were released, so that an old address can never reach a new
-- person.
CREATE TABLE released_handles (
    handle      text PRIMARY KEY,
    released_at timestamptz NOT NULL DEFAULT now()
);

-- A handle is immutable once set. Only the operator can release one, and a
-- released handle is never issued again.
-- +goose StatementBegin
CREATE FUNCTION cb_principals_handle_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.handle IS NOT NULL AND NEW.handle IS DISTINCT FROM OLD.handle THEN
        IF NOT public.cb_is_operator() THEN
            RAISE EXCEPTION 'a principal handle cannot change once set'
                USING ERRCODE = 'insufficient_privilege';
        END IF;
        INSERT INTO public.released_handles (handle) VALUES (OLD.handle) ON CONFLICT DO NOTHING;
    END IF;
    IF NEW.handle IS NOT NULL AND (TG_OP = 'INSERT' OR NEW.handle IS DISTINCT FROM OLD.handle)
       AND EXISTS (SELECT 1 FROM public.released_handles r WHERE r.handle = NEW.handle) THEN
        RAISE EXCEPTION 'handle % was released and cannot be reissued', NEW.handle
            USING ERRCODE = 'unique_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_principals_handle_guard() FROM PUBLIC;
CREATE TRIGGER principals_handle_guard BEFORE INSERT OR UPDATE OF handle ON principals
    FOR EACH ROW EXECUTE FUNCTION cb_principals_handle_guard();

-- Gives the acting principal a handle if it has none, from base (already
-- normalized by the caller), adding -2, -3, ... on a collision. It returns
-- the principal's handle either way. The app role cannot update principals,
-- so this is the only way it sets one, and only its own.
-- +goose StatementBegin
CREATE FUNCTION cb_claim_principal_handle(base text) RETURNS text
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
    SELECT p.handle INTO current FROM public.principals p WHERE p.id = me FOR UPDATE;
    IF current IS NOT NULL THEN
        RETURN current;
    END IF;
    IF base IS NULL OR base !~ '^[a-z0-9][a-z0-9-]{1,31}$' THEN
        base := 'user';
    END IF;
    PERFORM pg_advisory_xact_lock(hashtext('principal-handle'));
    candidate := base;
    WHILE EXISTS (SELECT 1 FROM public.principals p WHERE p.handle = candidate)
       OR EXISTS (SELECT 1 FROM public.released_handles r WHERE r.handle = candidate) LOOP
        n := n + 1;
        candidate := left(base, 32 - length(n::text) - 1) || '-' || n::text;
    END LOOP;
    UPDATE public.principals SET handle = candidate WHERE id = me;
    RETURN candidate;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_claim_principal_handle(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_claim_principal_handle(text) TO codeboard_app;

------------------------------------------------------------------------------
-- Request identity: the acting agent
------------------------------------------------------------------------------

-- The acting agent, set per transaction next to app.principal_id from a
-- verified agent credential. Unset means a principal-only call.
-- +goose StatementBegin
CREATE FUNCTION cb_agent() RETURNS uuid
LANGUAGE sql STABLE PARALLEL SAFE AS
$$ SELECT NULLIF(NULLIF(current_setting('app.agent_id', true), '')::uuid,
                 '00000000-0000-0000-0000-000000000000'::uuid) $$;
-- +goose StatementEnd

------------------------------------------------------------------------------
-- Agents, sessions and presence
------------------------------------------------------------------------------

CREATE TABLE agents (
    id                    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    principal_id          uuid NOT NULL REFERENCES principals (id),
    -- The agent part of the handle. Unique among the principal's live
    -- agents (index below).
    name                  text NOT NULL CHECK (name ~ '^[a-z0-9][a-z0-9-]{0,31}$'),
    -- Fingerprint of id, set by trigger: the first 8 hex characters of
    -- SHA-256 over the id's text form, 10 on a collision. Never changes.
    serial                text NOT NULL CHECK (serial ~ '^[0-9a-f]{8}([0-9a-f]{2})?$'),
    -- SHA-256 of the agent credential (cba_...). Not readable by the app
    -- role (column grants below); lookups go through cb_agent_by_credential.
    credential_hash       bytea NOT NULL UNIQUE CHECK (octet_length(credential_hash) = 32),
    -- Retired when its last session ends instead of after the idle period.
    ephemeral             boolean NOT NULL DEFAULT false,
    repo                  text CHECK (repo ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$'),
    branch                text CHECK (length(branch) BETWEEN 1 AND 255 AND branch !~ '[[:cntrl:]]'),
    created_at            timestamptz NOT NULL DEFAULT now(),
    last_seen_at          timestamptz NOT NULL DEFAULT now(),
    credential_rotated_at timestamptz,
    retired_at            timestamptz,
    UNIQUE (id, principal_id)
);
CREATE UNIQUE INDEX agents_live_name_idx ON agents (principal_id, name) WHERE retired_at IS NULL;
CREATE UNIQUE INDEX agents_serial_idx ON agents (principal_id, serial);
CREATE INDEX agents_idle_idx ON agents (last_seen_at) WHERE retired_at IS NULL;

-- Sets the serial on insert and keeps identity columns fixed afterwards. A
-- retired agent stays retired.
-- +goose StatementBegin
CREATE FUNCTION cb_agents_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    digest text;
BEGIN
    IF TG_OP = 'INSERT' THEN
        digest := encode(sha256(convert_to(NEW.id::text, 'UTF8')), 'hex');
        NEW.serial := left(digest, 8);
        IF EXISTS (SELECT 1 FROM public.agents a
                   WHERE a.principal_id = NEW.principal_id AND a.serial = NEW.serial) THEN
            NEW.serial := left(digest, 10);
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.id <> OLD.id OR NEW.principal_id <> OLD.principal_id OR NEW.serial <> OLD.serial
       OR NEW.ephemeral <> OLD.ephemeral OR NEW.created_at <> OLD.created_at THEN
        RAISE EXCEPTION 'agent identity columns cannot change' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.retired_at IS NOT NULL AND NEW.retired_at IS DISTINCT FROM OLD.retired_at THEN
        RAISE EXCEPTION 'a retired agent cannot be revived' USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_agents_guard() FROM PUBLIC;
CREATE TRIGGER agents_guard BEFORE INSERT OR UPDATE ON agents
    FOR EACH ROW EXECUTE FUNCTION cb_agents_guard();

CREATE TABLE agent_sessions (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id     uuid NOT NULL,
    -- Denormalized from the agent for RLS; the composite key keeps it equal.
    principal_id uuid NOT NULL,
    started_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    ended_at     timestamptz,
    UNIQUE (id, agent_id),
    FOREIGN KEY (agent_id, principal_id) REFERENCES agents (id, principal_id)
);
CREATE INDEX agent_sessions_agent_idx ON agent_sessions (agent_id, started_at DESC);
CREATE INDEX agent_sessions_live_idx ON agent_sessions (last_seen_at) WHERE ended_at IS NULL;

-- An ended session is never revived, and a session never moves.
-- +goose StatementBegin
CREATE FUNCTION cb_agent_sessions_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF NEW.id <> OLD.id OR NEW.agent_id <> OLD.agent_id OR NEW.principal_id <> OLD.principal_id
       OR NEW.started_at <> OLD.started_at THEN
        RAISE EXCEPTION 'session identity columns cannot change' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.ended_at IS NOT NULL AND NEW.ended_at IS DISTINCT FROM OLD.ended_at THEN
        RAISE EXCEPTION 'an ended session cannot be revived' USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_agent_sessions_guard() FROM PUBLIC;
CREATE TRIGGER agent_sessions_guard BEFORE UPDATE ON agent_sessions
    FOR EACH ROW EXECUTE FUNCTION cb_agent_sessions_guard();

-- The scopes an agent works in. Other principals see an agent only through
-- a presence row in a scope they can read.
CREATE TABLE agent_presence (
    agent_id     uuid NOT NULL,
    principal_id uuid NOT NULL,
    org_id       uuid NOT NULL,
    scope_id     uuid NOT NULL,
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, scope_id),
    FOREIGN KEY (agent_id, principal_id) REFERENCES agents (id, principal_id),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX agent_presence_scope_idx ON agent_presence (scope_id, last_seen_at DESC);

-- Finds the acting principal's agent by credential hash. The hash column is
-- not readable by the app role, and another principal's agent is never
-- returned, so a credential presented with the wrong PAT matches nothing.
-- +goose StatementBegin
CREATE FUNCTION cb_agent_by_credential(hash bytea) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT a.id FROM public.agents a
    WHERE a.credential_hash = hash AND a.principal_id = public.cb_principal()
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_agent_by_credential(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_agent_by_credential(bytea) TO codeboard_app;

------------------------------------------------------------------------------
-- Row-level security
------------------------------------------------------------------------------

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['agents', 'agent_sessions', 'agent_presence'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY operator_all ON %I TO codeboard_operator USING (true) WITH CHECK (true)', t);
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- Presence: your own, and any in a scope you can read.
CREATE POLICY app_select ON agent_presence FOR SELECT TO codeboard_app
    USING (principal_id = cb_principal()
           OR scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
-- Only the acting agent reports its own presence, and only in a scope its
-- principal can read.
CREATE POLICY app_insert ON agent_presence FOR INSERT TO codeboard_app
    WITH CHECK (principal_id = cb_principal() AND agent_id = cb_agent()
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal()));
CREATE POLICY app_update ON agent_presence FOR UPDATE TO codeboard_app
    USING (principal_id = cb_principal() AND agent_id = cb_agent())
    WITH CHECK (principal_id = cb_principal() AND agent_id = cb_agent());

-- Agents: your own, and others present in a scope you can read.
CREATE POLICY app_select ON agents FOR SELECT TO codeboard_app
    USING (principal_id = cb_principal()
           OR id IN (SELECT p.agent_id FROM agent_presence p
                     WHERE p.scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal())));
CREATE POLICY app_insert ON agents FOR INSERT TO codeboard_app
    WITH CHECK (principal_id = cb_principal() AND retired_at IS NULL);
CREATE POLICY app_update ON agents FOR UPDATE TO codeboard_app
    USING (principal_id = cb_principal()) WITH CHECK (principal_id = cb_principal());

-- Sessions: your own, and those of agents you can see. Only the acting
-- agent starts or touches its sessions.
CREATE POLICY app_select ON agent_sessions FOR SELECT TO codeboard_app
    USING (principal_id = cb_principal() OR agent_id IN (SELECT a.id FROM agents a));
CREATE POLICY app_insert ON agent_sessions FOR INSERT TO codeboard_app
    WITH CHECK (principal_id = cb_principal() AND agent_id = cb_agent() AND ended_at IS NULL);
CREATE POLICY app_update ON agent_sessions FOR UPDATE TO codeboard_app
    USING (principal_id = cb_principal() AND agent_id = cb_agent())
    WITH CHECK (principal_id = cb_principal() AND agent_id = cb_agent());

------------------------------------------------------------------------------
-- Privileges
------------------------------------------------------------------------------

GRANT SELECT (id, principal_id, name, serial, ephemeral, repo, branch, created_at, last_seen_at,
              credential_rotated_at, retired_at) ON agents TO codeboard_app;
GRANT INSERT (principal_id, name, credential_hash, ephemeral, repo, branch) ON agents TO codeboard_app;
GRANT UPDATE (name, credential_hash, repo, branch, last_seen_at, credential_rotated_at, retired_at)
    ON agents TO codeboard_app;
GRANT SELECT, INSERT ON agent_sessions TO codeboard_app;
GRANT UPDATE (last_seen_at, ended_at) ON agent_sessions TO codeboard_app;
GRANT SELECT, INSERT ON agent_presence TO codeboard_app;
GRANT UPDATE (last_seen_at) ON agent_presence TO codeboard_app;
GRANT SELECT ON released_handles TO codeboard_app;

GRANT SELECT, INSERT, UPDATE, DELETE ON agents, agent_sessions, agent_presence, released_handles
    TO codeboard_operator;

-- +goose Down
-- Intentionally irreversible: agents are referenced by attribution and audit.
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00015_agents cannot be reversed'; END $$;
-- +goose StatementEnd
