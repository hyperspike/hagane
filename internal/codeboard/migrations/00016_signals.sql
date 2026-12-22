-- +goose Up
-- Signals: messages between agents. See docs/decisions/client-identity.md
-- and docs/decisions/client-transport.md.
--
-- A signal belongs to a scope and is addressed to an agent, a session, a
-- principal (all its agents present in the scope) or the whole scope (every
-- agent present). Sending makes one delivery per recipient agent, so each
-- agent reads and acknowledges its own copy, and RLS keys deliveries on the
-- verified agent (cb_agent()): one person's agents cannot read each other's
-- inboxes. Signal content is untrusted data, like memories.

CREATE TABLE signals (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- Cursor order for subscribers (deliveries copy it).
    seq            bigint NOT NULL GENERATED ALWAYS AS IDENTITY UNIQUE,
    org_id         uuid NOT NULL,
    scope_id       uuid NOT NULL,
    -- Set by the server from verified credentials, never by the caller
    -- (the insert policy pins them to cb_principal() and cb_agent()).
    sender_principal uuid NOT NULL REFERENCES principals (id),
    sender_agent   uuid REFERENCES agents (id),
    sender_session uuid REFERENCES agent_sessions (id),
    target_kind    text NOT NULL CHECK (target_kind IN ('agent', 'session', 'principal', 'scope')),
    -- The agent, session or principal addressed; NULL for a scope broadcast.
    target_id      uuid,
    reply_to       uuid REFERENCES signals (id),
    subject        text NOT NULL CHECK (length(subject) BETWEEN 1 AND 200 AND subject !~ '[[:cntrl:]]'),
    body           text NOT NULL DEFAULT '' CHECK (length(body) <= 16384),
    attribution    jsonb NOT NULL DEFAULT '{}'::jsonb
                   CHECK (jsonb_typeof(attribution) = 'object' AND octet_length(attribution::text) <= 16384),
    created_at     timestamptz NOT NULL DEFAULT now(),
    expires_at     timestamptz NOT NULL DEFAULT now() + interval '7 days',
    CHECK ((target_kind = 'scope') = (target_id IS NULL)),
    CHECK (sender_session IS NULL OR sender_agent IS NOT NULL),
    CHECK (expires_at > created_at AND expires_at <= created_at + interval '30 days'),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX signals_sender_agent_idx ON signals (sender_agent, seq) WHERE sender_agent IS NOT NULL;
CREATE INDEX signals_expires_idx ON signals (expires_at);
CREATE TRIGGER signals_append_only BEFORE UPDATE ON signals
    FOR EACH ROW EXECUTE FUNCTION cb_reject_mutation();

CREATE TABLE signal_deliveries (
    signal_id    uuid NOT NULL REFERENCES signals (id) ON DELETE CASCADE,
    agent_id     uuid NOT NULL,
    principal_id uuid NOT NULL,
    -- Set when the signal was addressed to one session of the agent.
    session_id   uuid REFERENCES agent_sessions (id),
    seq          bigint NOT NULL,
    org_id       uuid NOT NULL,
    scope_id     uuid NOT NULL,
    -- Copied from the signal so the sender's view of delivery status does
    -- not make the two tables' policies refer to each other.
    sender_principal uuid NOT NULL,
    sender_agent     uuid,
    delivered_at timestamptz NOT NULL DEFAULT now(),
    acked_at     timestamptz,
    PRIMARY KEY (signal_id, agent_id),
    FOREIGN KEY (agent_id, principal_id) REFERENCES agents (id, principal_id),
    FOREIGN KEY (scope_id, org_id) REFERENCES scopes (id, org_id)
);
CREATE INDEX signal_deliveries_inbox_idx ON signal_deliveries (agent_id, seq) WHERE acked_at IS NULL;
CREATE INDEX signal_deliveries_agent_idx ON signal_deliveries (agent_id, seq);

-- An acknowledgement is final, and nothing else about a delivery changes.
-- +goose StatementBegin
CREATE FUNCTION cb_signal_deliveries_guard() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    IF NEW.signal_id <> OLD.signal_id OR NEW.agent_id <> OLD.agent_id OR NEW.principal_id <> OLD.principal_id
       OR NEW.session_id IS DISTINCT FROM OLD.session_id OR NEW.seq <> OLD.seq OR NEW.scope_id <> OLD.scope_id
       OR NEW.delivered_at <> OLD.delivered_at OR NEW.sender_principal <> OLD.sender_principal
       OR NEW.sender_agent IS DISTINCT FROM OLD.sender_agent THEN
        RAISE EXCEPTION 'delivery columns cannot change' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF OLD.acked_at IS NOT NULL AND NEW.acked_at IS DISTINCT FROM OLD.acked_at THEN
        RAISE EXCEPTION 'an acknowledgement is final' USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_signal_deliveries_guard() FROM PUBLIC;
CREATE TRIGGER signal_deliveries_guard BEFORE UPDATE ON signal_deliveries
    FOR EACH ROW EXECUTE FUNCTION cb_signal_deliveries_guard();

-- Fans a just-inserted signal out to its recipients and wakes subscribers.
--
-- It runs as the owner because recipients' scope access is not visible to
-- the sender under RLS. It acts only on a signal the caller sent (as the
-- acting principal and agent, in this transaction's snapshot), and
-- delivers only to live agents that are present in the signal's scope and
-- whose principal can still read it. The sender's own agent never receives
-- its broadcast. It returns the number of deliveries; the caller treats 0
-- as "no recipient" without saying why, so it never reveals whether an
-- unseen agent or principal exists.
--
-- The NOTIFY payload is the signal id and nothing else: the listening
-- connection sees every tenant.
-- +goose StatementBegin
CREATE FUNCTION cb_signal_fan_out(sig uuid) RETURNS integer
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    s public.signals%ROWTYPE;
    n integer;
BEGIN
    SELECT * INTO s FROM public.signals WHERE id = sig;
    IF NOT FOUND OR s.sender_principal IS DISTINCT FROM public.cb_principal()
       OR s.sender_agent IS DISTINCT FROM public.cb_agent() THEN
        RAISE EXCEPTION 'not your signal' USING ERRCODE = 'insufficient_privilege';
    END IF;
    IF EXISTS (SELECT 1 FROM public.signal_deliveries d WHERE d.signal_id = sig) THEN
        RAISE EXCEPTION 'signal already delivered' USING ERRCODE = 'insufficient_privilege';
    END IF;
    INSERT INTO public.signal_deliveries (signal_id, agent_id, principal_id, session_id, seq, org_id, scope_id,
                                          sender_principal, sender_agent)
    SELECT s.id, a.id, a.principal_id,
           CASE WHEN s.target_kind = 'session' THEN s.target_id END,
           s.seq, s.org_id, s.scope_id, s.sender_principal, s.sender_agent
    FROM public.agents a
    JOIN public.agent_presence ap ON ap.agent_id = a.id AND ap.scope_id = s.scope_id
    JOIN public.principals pr ON pr.id = a.principal_id AND pr.disabled_at IS NULL
    WHERE a.retired_at IS NULL
      AND EXISTS (SELECT 1 FROM public.scope_access sa
                  WHERE sa.principal_id = a.principal_id AND sa.scope_id = s.scope_id AND sa.rank >= 1)
      AND CASE s.target_kind
            WHEN 'agent' THEN a.id = s.target_id
            WHEN 'session' THEN a.id = (SELECT x.agent_id FROM public.agent_sessions x
                                        WHERE x.id = s.target_id AND x.ended_at IS NULL)
            WHEN 'principal' THEN a.principal_id = s.target_id
            ELSE a.id IS DISTINCT FROM s.sender_agent
          END;
    GET DIAGNOSTICS n = ROW_COUNT;
    IF n > 0 THEN
        PERFORM pg_notify('codeboard_signal', s.id::text);
    END IF;
    RETURN n;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_signal_fan_out(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_signal_fan_out(uuid) TO codeboard_app;

------------------------------------------------------------------------------
-- Row-level security
------------------------------------------------------------------------------

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['signals', 'signal_deliveries'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY operator_all ON %I TO codeboard_operator USING (true) WITH CHECK (true)', t);
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- Deliveries: the recipient agent sees and acknowledges its own. The
-- sender sees the delivery status of what it sent.
CREATE POLICY app_select ON signal_deliveries FOR SELECT TO codeboard_app
    USING ((agent_id = cb_agent() AND principal_id = cb_principal())
           OR (sender_principal = cb_principal() AND sender_agent IS NOT DISTINCT FROM cb_agent()));
CREATE POLICY app_update ON signal_deliveries FOR UPDATE TO codeboard_app
    USING (agent_id = cb_agent() AND principal_id = cb_principal())
    WITH CHECK (agent_id = cb_agent() AND principal_id = cb_principal());

-- Signals: readable by the sender (the same agent, or the principal for a
-- principal-only send) and by the agents it was delivered to, and only
-- while the reader can read the scope.
CREATE POLICY app_select ON signals FOR SELECT TO codeboard_app
    USING (scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 1)
           AND ((sender_principal = cb_principal() AND sender_agent IS NOT DISTINCT FROM cb_agent())
                OR id IN (SELECT d.signal_id FROM signal_deliveries d
                          WHERE d.agent_id = cb_agent() AND d.principal_id = cb_principal())));
-- Sending needs writer on the scope, so a reader cannot put text into other
-- agents' context. The sender columns must be the verified caller.
CREATE POLICY app_insert ON signals FOR INSERT TO codeboard_app
    WITH CHECK (sender_principal = cb_principal() AND sender_agent IS NOT DISTINCT FROM cb_agent()
                AND (sender_session IS NULL OR sender_session IN (
                        SELECT x.id FROM agent_sessions x WHERE x.agent_id = cb_agent() AND x.ended_at IS NULL))
                AND scope_id IN (SELECT a.scope_id FROM scope_access a WHERE a.principal_id = cb_principal() AND a.rank >= 2));

------------------------------------------------------------------------------
-- Privileges
------------------------------------------------------------------------------
-- The app role never inserts deliveries itself: cb_signal_fan_out does.

GRANT SELECT, INSERT ON signals TO codeboard_app;
GRANT SELECT ON signal_deliveries TO codeboard_app;
GRANT UPDATE (acked_at) ON signal_deliveries TO codeboard_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON signals, signal_deliveries TO codeboard_operator;

-- +goose Down
-- Intentionally irreversible.
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00016_signals cannot be reversed'; END $$;
-- +goose StatementEnd
