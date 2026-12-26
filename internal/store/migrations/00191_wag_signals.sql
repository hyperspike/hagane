-- +goose Up
-- WAG slice 3 (docs/design/wag.md §4): an outside agent's trust-boundary
-- taint, read for its page and cleared by whoever manages it. Its run is
-- run:<principal>:wag:<agent_id> (agent_boundary.go's runKey), shared by
-- its renewed tokens, so a day's taint outlives any one of them.

-- +goose StatementBegin
-- The taint of bound outside agents ps, for whoever may see their
-- bindings (as hagane_wag_bindings): the untrusted content their run read
-- and when its state was last changed; none for a clean run.
CREATE FUNCTION hagane_wag_taint(ps uuid[], at timestamptz)
RETURNS TABLE (principal_id uuid, untrusted text, owners int, updated_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT b.principal_id, r.untrusted, (SELECT count(*)::int FROM agent_run_private x WHERE x.run = r.run), r.updated_at
  FROM agent_wag_bindings b JOIN principals pr ON pr.id = b.principal_id
  JOIN agent_runs r ON r.run = 'run:' || b.principal_id || ':wag:' || b.agent_id
  WHERE b.principal_id = ANY(ps) AND pr.deleted_at IS NULL AND r.untrusted <> '' AND r.updated_at > at - interval '24 hours'
    AND (hagane_can_manage(pr.id) OR (pr.org_id IS NOT NULL AND
      CASE pr.kind WHEN 'agent' THEN 'org.agents.read' ELSE 'org.bots.read' END
        = ANY(hagane_principal_org_perms(hagane_current_principal(), pr.org_id))))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Clears bound outside agent p's run state: its taint, the owners whose
-- data it read, and its fan-out count. For whoever manages p (its
-- sponsor, or an org owner). '' (cleared), 'clean' (nothing to clear),
-- or a problem: forbidden, unbound.
CREATE FUNCTION hagane_wag_clear_taint(p uuid) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE pr principals; aid text;
BEGIN
  SELECT * INTO pr FROM principals WHERE id = p AND deleted_at IS NULL;
  IF pr.id IS NULL OR NOT hagane_can_manage(p) THEN
    RETURN 'forbidden';
  END IF;
  SELECT b.agent_id INTO aid FROM agent_wag_bindings b WHERE b.principal_id = p;
  IF aid IS NULL THEN
    RETURN 'unbound';
  END IF;
  DELETE FROM agent_runs r WHERE r.run = 'run:' || p || ':wag:' || aid;
  IF NOT FOUND THEN
    RETURN 'clean';
  END IF;
  RETURN '';
END $$;
-- +goose StatementEnd

-- Audit streams may carry auth.grant signals.
ALTER TABLE audit_streams DROP CONSTRAINT audit_streams_classes_check;
ALTER TABLE audit_streams
  ADD CONSTRAINT audit_streams_classes_check CHECK (cardinality(classes) > 0
    AND classes <@ ARRAY['audit', 'git.access', 'git.refused', 'lfs.download', 'registry.pull', 'archive.download', 'api.refused',
      'credential.use', 'security.finding', 'auth.grant']);

REVOKE ALL ON FUNCTION hagane_wag_taint(uuid[], timestamptz), hagane_wag_clear_taint(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_wag_taint(uuid[], timestamptz), hagane_wag_clear_taint(uuid) TO hagane_app;

-- +goose Down
UPDATE audit_streams SET classes = array_remove(classes, 'auth.grant') WHERE 'auth.grant' = ANY(classes);
DELETE FROM audit_streams WHERE cardinality(classes) = 0;
ALTER TABLE audit_streams DROP CONSTRAINT audit_streams_classes_check;
ALTER TABLE audit_streams
  ADD CONSTRAINT audit_streams_classes_check CHECK (cardinality(classes) > 0
    AND classes <@ ARRAY['audit', 'git.access', 'git.refused', 'lfs.download', 'registry.pull', 'archive.download', 'api.refused',
      'credential.use', 'security.finding']);
DROP FUNCTION hagane_wag_clear_taint(uuid);
DROP FUNCTION hagane_wag_taint(uuid[], timestamptz);
