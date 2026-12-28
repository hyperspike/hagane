-- +goose Up
-- The health page (docs/design/org-quotas-and-health.md, part 2): what the
-- cell's database, processes and enterprise look like, for the
-- enterprise's owners (enterprise.health.read). Read when asked; nothing
-- is stored. The database's figures are the cell's, as the licence is;
-- the counts and storage are the enterprise's.

-- +goose StatementBegin
CREATE FUNCTION hagane_health_allowed(eid uuid) RETURNS void
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('enterprise.health.read' = ANY(hagane_request_enterprise_perms(eid)), false) THEN
    RAISE EXCEPTION 'you may not see the cell''s health' USING ERRCODE = 'insufficient_privilege';
  END IF;
END $$;

-- The database: its size, the connections to it and the server's limit,
-- transactions open more than a minute, standbys and their largest replay
-- lag (what the owner of this function may see of pg_stat_replication;
-- without pg_monitor, none), and the newest migration applied.
CREATE FUNCTION hagane_health_database(eid uuid)
RETURNS TABLE (size_bytes bigint, connections int, max_connections int, long_transactions int, standbys int,
  standby_lag_seconds double precision, applied bigint, postgres int)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_health_allowed(eid);
  RETURN QUERY SELECT pg_database_size(current_database())::bigint,
    (SELECT count(*)::int FROM pg_stat_activity a WHERE a.datname = current_database() AND a.backend_type = 'client backend'),
    current_setting('max_connections')::int,
    (SELECT count(*)::int FROM pg_stat_activity a WHERE a.datname = current_database() AND a.backend_type = 'client backend'
       AND a.xact_start < now() - interval '1 minute'),
    (SELECT count(*)::int FROM pg_stat_replication),
    (SELECT coalesce(max(extract(epoch FROM r.replay_lag)), 0)::double precision FROM pg_stat_replication r),
    (SELECT coalesce(max(g.version_id), 0)::bigint FROM goose_db_version g WHERE g.is_applied),
    current_setting('server_version_num')::int;
END $$;

-- The processes seen in the last five minutes (00243), oldest release first.
CREATE FUNCTION hagane_health_processes(eid uuid)
RETURNS TABLE (id uuid, kind text, host text, release text, revision text, schema bigint, started_at timestamptz, seen_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_health_allowed(eid);
  RETURN QUERY SELECT p.id, p.kind, p.host, p.release, p.revision, p.schema, p.started_at, p.seen_at
    FROM processes p WHERE p.seen_at > clock_timestamp() - interval '5 minutes' ORDER BY p.schema, p.started_at;
END $$;

-- The enterprise's people, bots, agents, orgs and repos, live (not deleted).
CREATE FUNCTION hagane_health_counts(eid uuid)
RETURNS TABLE (users bigint, bots bigint, agents bigint, orgs bigint, repos bigint, deleted_repos bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_health_allowed(eid);
  RETURN QUERY SELECT
    (SELECT count(*) FROM principals p WHERE p.enterprise_id = eid AND p.kind = 'user' AND p.deleted_at IS NULL),
    (SELECT count(*) FROM principals p WHERE p.enterprise_id = eid AND p.kind = 'bot' AND p.deleted_at IS NULL),
    (SELECT count(*) FROM principals p WHERE p.enterprise_id = eid AND p.kind = 'agent' AND p.deleted_at IS NULL),
    (SELECT count(*) FROM orgs o WHERE o.enterprise_id = eid AND o.deleted_at IS NULL),
    (SELECT count(*) FROM repos r WHERE r.enterprise_id = eid AND r.deleted_at IS NULL),
    (SELECT count(*) FROM repos r WHERE r.enterprise_id = eid AND r.deleted_at IS NOT NULL);
END $$;

-- The enterprise's orgs' storage, by category (00510's counters): on the
-- health page, and the enterprise's storage settings.
CREATE FUNCTION hagane_health_storage(eid uuid) RETURNS TABLE (category text, bytes bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT coalesce('enterprise.storage.read' = ANY(hagane_request_enterprise_perms(eid)), false) THEN
    PERFORM hagane_health_allowed(eid);
  END IF;
  RETURN QUERY SELECT c, coalesce((SELECT sum(greatest(u.bytes, 0)) FROM org_storage_usage u JOIN orgs o ON o.id = u.org_id
      WHERE o.enterprise_id = eid AND u.category = c), 0)::bigint
    FROM unnest(hagane_storage_categories()) c;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_health_allowed(uuid), hagane_health_database(uuid), hagane_health_processes(uuid),
  hagane_health_counts(uuid), hagane_health_storage(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_health_database(uuid), hagane_health_processes(uuid),
  hagane_health_counts(uuid), hagane_health_storage(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_health_storage(uuid);
DROP FUNCTION hagane_health_counts(uuid);
DROP FUNCTION hagane_health_processes(uuid);
DROP FUNCTION hagane_health_database(uuid);
DROP FUNCTION hagane_health_allowed(uuid);
