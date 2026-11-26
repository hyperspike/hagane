-- +goose Up
-- Agent retirement sweep (docs/decisions/client-identity.md, "Retirement").
--
-- serve runs cb_sweep_agents hourly. It works across principals, so it
-- runs as the owner, with its rules fixed here rather than chosen by the
-- caller: the session lifetime is constant, and the idle period can be
-- lengthened but never set below 7 days. Even a buggy or hostile caller
-- can therefore only retire agents that are both idle for a week and
-- without a live session, which is what the decision allows anyway.

-- +goose StatementBegin
CREATE FUNCTION cb_sweep_agents(retire_after interval) RETURNS jsonb
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    -- Must match agents.SessionTTL.
    ttl constant interval := interval '5 minutes';
    ended bigint;
    eph   bigint;
    idle  bigint;
BEGIN
    IF retire_after IS NULL OR retire_after < interval '7 days' THEN
        RAISE EXCEPTION 'retire_after must be at least 7 days' USING ERRCODE = 'invalid_parameter_value';
    END IF;
    -- One replica sweeps at a time; the others skip this round.
    IF NOT pg_try_advisory_xact_lock(hashtext('cb_sweep_agents')) THEN
        RETURN jsonb_build_object('skipped', true);
    END IF;

    -- Sessions that lapsed without ending (a client that was killed) end
    -- when they lapsed.
    UPDATE public.agent_sessions SET ended_at = last_seen_at + ttl
    WHERE ended_at IS NULL AND last_seen_at < now() - ttl;
    GET DIAGNOSTICS ended = ROW_COUNT;

    -- Ephemeral agents whose last session is gone. One registered without a
    -- session gets one session lifetime to start one.
    WITH r AS (
        UPDATE public.agents a SET retired_at = now()
        WHERE a.ephemeral AND a.retired_at IS NULL AND a.created_at < now() - ttl
          AND NOT EXISTS (SELECT 1 FROM public.agent_sessions s WHERE s.agent_id = a.id AND s.ended_at IS NULL)
        RETURNING a.id)
    INSERT INTO public.audit_events (actor_id, action, target_type, target_id, details)
    SELECT NULL, 'agent.retired', 'agent', r.id::text, '{"reason": "ephemeral"}'::jsonb FROM r;
    GET DIAGNOSTICS eph = ROW_COUNT;

    -- Agents idle for the retirement period with no live session.
    WITH r AS (
        UPDATE public.agents a SET retired_at = now()
        WHERE NOT a.ephemeral AND a.retired_at IS NULL AND a.last_seen_at < now() - retire_after
          AND NOT EXISTS (SELECT 1 FROM public.agent_sessions s WHERE s.agent_id = a.id AND s.ended_at IS NULL)
        RETURNING a.id, a.last_seen_at)
    INSERT INTO public.audit_events (actor_id, action, target_type, target_id, details)
    SELECT NULL, 'agent.retired', 'agent', r.id::text,
           jsonb_build_object('reason', 'idle', 'last_seen_at', r.last_seen_at) FROM r;
    GET DIAGNOSTICS idle = ROW_COUNT;

    RETURN jsonb_build_object('sessions_ended', ended, 'ephemeral_retired', eph, 'idle_retired', idle);
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_sweep_agents(interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_sweep_agents(interval) TO codeboard_app, codeboard_operator;

-- Counts for the retirement review (process metrics only, never shown to
-- users): live agents by idle age, and unacknowledged deliveries waiting
-- on agents idle for more than 7, 30 and 60 days. They are totals across
-- tenants, like pgGraph's status functions, so only serve's metrics
-- endpoint (never routed by the ingress) reports them.
-- +goose StatementBegin
CREATE FUNCTION cb_agent_stats() RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT jsonb_build_object(
        'live_agents', (SELECT count(*) FROM public.agents WHERE retired_at IS NULL),
        'idle_7d', (SELECT count(*) FROM public.agents WHERE retired_at IS NULL AND last_seen_at < now() - interval '7 days'),
        'idle_30d', (SELECT count(*) FROM public.agents WHERE retired_at IS NULL AND last_seen_at < now() - interval '30 days'),
        'idle_60d', (SELECT count(*) FROM public.agents WHERE retired_at IS NULL AND last_seen_at < now() - interval '60 days'),
        'waiting_7d', count(*) FILTER (WHERE a.last_seen_at < now() - interval '7 days'),
        'waiting_30d', count(*) FILTER (WHERE a.last_seen_at < now() - interval '30 days'),
        'waiting_60d', count(*) FILTER (WHERE a.last_seen_at < now() - interval '60 days'))
    FROM public.signal_deliveries d
    JOIN public.signals s ON s.id = d.signal_id
    JOIN public.agents a ON a.id = d.agent_id
    WHERE d.acked_at IS NULL AND s.expires_at > now() AND a.retired_at IS NULL
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION cb_agent_stats() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_agent_stats() TO codeboard_app, codeboard_operator;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00017_agent_sweep cannot be reversed'; END $$;
-- +goose StatementEnd
