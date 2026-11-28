-- +goose Up
-- Signal delivery status for the portal (docs/decisions/web-ui.md,
-- "Live signals and agent activity").
--
-- client-identity.md: "The portal shows a person their agents, sessions and
-- delivery status (delivered, acknowledged), not other agents' message
-- bodies." Deliveries stay private to the recipient agent under RLS
-- (00016): a principal-only call sees none of them, and that does not
-- change. Instead, this SECURITY DEFINER function returns delivery
-- metadata, and never a subject or body, for:
--
--   * a signed-in browser session only (cb_auth_method() = 'portal') with
--     no agent acting (cb_agent() IS NULL). A personal access token is what
--     every one of a person's agents holds, so a PAT call must not see the
--     other agents' traffic; neither may an agent credential.
--   * deliveries to the caller's own agents (principal_id = cb_principal()),
--   * in scopes the caller can still read (scope_access rank >= 1),
--   * of signals sent in the last 30 days (MaxTTL).
--
-- It reads nothing else and changes nothing.

CREATE INDEX signal_deliveries_principal_idx ON signal_deliveries (principal_id, seq);

-- after_seq > 0 lists deliveries after a cursor, oldest first (the
-- stream). Otherwise it lists the newest, before before_seq when it is
-- positive (paging back). max_rows is clamped to 1-200.
-- +goose StatementBegin
CREATE FUNCTION cb_portal_deliveries(after_seq bigint, before_seq bigint, max_rows integer)
RETURNS TABLE (seq bigint, signal_id uuid, agent_id uuid, agent_name text, agent_serial text,
               principal_handle text, to_session boolean, target_kind text, scope_path text,
               sender_name text, sender_handle text, sender_agent_name text, sender_agent_serial text,
               sender_agent uuid, delivered_at timestamptz, acked boolean, acked_at timestamptz,
               expires_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT d.seq, d.signal_id, d.agent_id, a.name, a.serial, coalesce(me.handle, ''),
           d.session_id IS NOT NULL, s.target_kind, sc.path,
           sp.display_name, coalesce(sp.handle, ''), coalesce(sa.name, ''), coalesce(sa.serial, ''),
           d.sender_agent, d.delivered_at, d.acked_at IS NOT NULL,
           coalesce(d.acked_at, 'epoch'::timestamptz), s.expires_at
    FROM public.signal_deliveries d
    JOIN public.signals s ON s.id = d.signal_id
    JOIN public.agents a ON a.id = d.agent_id AND a.principal_id = d.principal_id
    JOIN public.principals me ON me.id = d.principal_id
    JOIN public.scopes sc ON sc.id = d.scope_id
    JOIN public.principals sp ON sp.id = d.sender_principal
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
REVOKE EXECUTE ON FUNCTION cb_portal_deliveries(bigint, bigint, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cb_portal_deliveries(bigint, bigint, integer) TO codeboard_app;

-- +goose Down
-- Intentionally irreversible.
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'migration 00026_portal_signal_activity cannot be reversed'; END $$;
-- +goose StatementEnd
