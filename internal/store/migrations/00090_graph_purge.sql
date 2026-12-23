-- +goose Up
-- Removing a deleted repo's graphs (S5; docs/design/s5-graph.md, §3.2).
-- The purge worker removes a repo's graphs as it purges the repo, and
-- sweeps the graph database for repos Hagane no longer has: purged while
-- the graph database was away, or before this migration. A repo moved to
-- another org has its graphs rebuilt there, every branch at once.

-- Which of ids Hagane still has, with their orgs. Soft-deleted repos count:
-- they may be restored, and their graphs are unreadable meanwhile because
-- the repo is.
-- +goose StatementBegin
CREATE FUNCTION hagane_graph_repos_present(ids uuid[]) RETURNS TABLE (id uuid, org_id uuid)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT r.id, r.org_id FROM repos r WHERE r.id = ANY (ids);
END $$;

-- Queues builds of a repo's branches at the commits given, unless a build
-- of the branch is queued already: a moved repo's graphs, purged from its
-- old org, are rebuilt in its new one.
CREATE FUNCTION hagane_graph_requeue(rid uuid, branches text[], commits text[], now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO graph_builds (repo_id, branch, commit_id, queued_at, not_before)
  SELECT rid, b.branch, b.commit_id, now_at, now_at
  FROM unnest(branches, commits) AS b (branch, commit_id)
  JOIN repos r ON r.id = rid AND r.deleted_at IS NULL
  WHERE b.commit_id <> ''
  ON CONFLICT (repo_id, branch) DO NOTHING;
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_graph_repos_present(uuid[]), hagane_graph_requeue(uuid, text[], text[], timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_graph_repos_present(uuid[]), hagane_graph_requeue(uuid, text[], text[], timestamptz)
  TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_graph_requeue(uuid, text[], text[], timestamptz);
DROP FUNCTION hagane_graph_repos_present(uuid[]);
