-- +goose Up
-- Splitting demand between scale sets whose labels overlap
-- (docs/design/runner-autoscaling.md, "Overlapping scale sets"). A scaler
-- names its scale set and the peers it knows of; each job is counted for
-- the one scale set that fits it most specifically:
--
--   1. a repo's scale set before an org's;
--   2. then the one with the fewest labels (the fewest beyond the job's);
--   3. then the lowest name, byte by byte, so every scaler agrees on a tie.
--
-- A job a peer ranks before this scale set for is ceded: not counted here.

DROP FUNCTION hagane_runner_demand(uuid, uuid, text, text[]);
-- +goose StatementBegin
-- 00292's, with the scale set's name and its peers: peer_names[i]'s
-- runners belong to the repo called peer_repos[i] of the scope's org (''
-- for the org itself) and carry the comma-joined names peer_labels[i].
CREATE FUNCTION hagane_runner_demand(oid uuid, rid uuid, cls text, labels_ text[], self_name text,
                                     peer_names text[], peer_repos text[], peer_labels text[])
RETURNS TABLE (runs_on text[], queued bigint, held bigint, running bigint, oldest_queued_at timestamptz, ceded bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); eid uuid; org_ uuid := oid;
  self_scope int := CASE WHEN rid IS NULL THEN 1 ELSE 0 END;
  self_card int := coalesce(cardinality(labels_), 2147483647);
BEGIN
  IF rid IS NOT NULL THEN
    SELECT p.enterprise_id, p.org_id INTO eid, org_ FROM repos p WHERE p.id = rid AND p.deleted_at IS NULL;
  ELSE
    SELECT o.enterprise_id INTO eid FROM orgs o WHERE o.id = oid AND o.deleted_at IS NULL;
  END IF;
  IF eid IS NULL OR NOT hagane_runners_scope_ok(me, eid, CASE WHEN rid IS NULL THEN oid END, rid) THEN
    RETURN;
  END IF;
  RETURN QUERY
  WITH peers AS (
    SELECT n.name, n.scope, n.labels, p.id AS repo_id
    FROM (SELECT x.name, CASE WHEN x.repo = '' THEN 1 ELSE 0 END AS scope, x.repo,
                 string_to_array(x.labels, ',') AS labels
          FROM unnest(coalesce(peer_names, '{}'), coalesce(peer_repos, '{}'), coalesce(peer_labels, '{}')) AS x(name, repo, labels)
          WHERE x.name IS NOT NULL AND x.labels IS NOT NULL) n
    LEFT JOIN repos p ON n.repo <> '' AND p.org_id = org_ AND lower(p.name) = lower(n.repo) AND p.deleted_at IS NULL
    -- A peer in a repo that isn't there fits nothing.
    WHERE n.repo = '' OR p.id IS NOT NULL
  ), jobs AS (
    SELECT (SELECT array_agg(DISTINCT l ORDER BY l) FROM unnest(j.runs_on) l) AS runs_on, j.status, j.queued_at,
           j.status = 'queued' AND hagane_job_takeable(j) AS ok,
           EXISTS (SELECT 1 FROM peers pr
                   WHERE pr.labels @> j.runs_on AND (pr.repo_id IS NULL OR pr.repo_id = j.repo_id)
                     AND (pr.scope, cardinality(pr.labels), pr.name COLLATE "C") < (self_scope, self_card, coalesce(self_name, '') COLLATE "C")) AS ceded
    FROM workflow_jobs j
    WHERE j.status IN ('queued', 'running') AND j.enterprise_id = eid AND j.class = cls AND cardinality(j.runs_on) > 0
      AND (labels_ IS NULL OR j.runs_on <@ labels_)
      AND (CASE WHEN rid IS NOT NULL THEN j.repo_id = rid
                ELSE j.repo_id IN (SELECT p.id FROM repos p WHERE p.org_id = oid) END)
  )
  SELECT s.runs_on, count(*) FILTER (WHERE s.status = 'queued' AND s.ok AND NOT s.ceded),
         count(*) FILTER (WHERE s.status = 'queued' AND NOT s.ok AND NOT s.ceded),
         count(*) FILTER (WHERE s.status = 'running' AND NOT s.ceded),
         min(s.queued_at) FILTER (WHERE s.status = 'queued' AND s.ok AND NOT s.ceded),
         count(*) FILTER (WHERE s.status = 'queued' AND s.ok AND s.ceded)
  FROM jobs s
  GROUP BY s.runs_on
  ORDER BY count(*) FILTER (WHERE s.status = 'queued' AND NOT s.ceded) DESC, s.runs_on
  LIMIT 100;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_runner_demand(uuid, uuid, text, text[], text, text[], text[], text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_runner_demand(uuid, uuid, text, text[], text, text[], text[], text[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_runner_demand(uuid, uuid, text, text[], text, text[], text[], text[]);
-- +goose StatementBegin
CREATE FUNCTION hagane_runner_demand(oid uuid, rid uuid, cls text, labels_ text[])
RETURNS TABLE (runs_on text[], queued bigint, held bigint, running bigint, oldest_queued_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE me uuid := hagane_current_principal(); eid uuid;
BEGIN
  IF rid IS NOT NULL THEN
    SELECT p.enterprise_id INTO eid FROM repos p WHERE p.id = rid AND p.deleted_at IS NULL;
  ELSE
    SELECT o.enterprise_id INTO eid FROM orgs o WHERE o.id = oid AND o.deleted_at IS NULL;
  END IF;
  IF eid IS NULL OR NOT hagane_runners_scope_ok(me, eid, CASE WHEN rid IS NULL THEN oid END, rid) THEN
    RETURN;
  END IF;
  RETURN QUERY
  SELECT s.runs_on, count(*) FILTER (WHERE s.status = 'queued' AND s.ok), count(*) FILTER (WHERE s.status = 'queued' AND NOT s.ok),
         count(*) FILTER (WHERE s.status = 'running'), min(s.queued_at) FILTER (WHERE s.status = 'queued' AND s.ok)
  FROM (SELECT (SELECT array_agg(DISTINCT l ORDER BY l) FROM unnest(j.runs_on) l) AS runs_on, j.status, j.queued_at,
               j.status = 'queued' AND hagane_job_takeable(j) AS ok
        FROM workflow_jobs j
        WHERE j.status IN ('queued', 'running') AND j.enterprise_id = eid AND j.class = cls AND cardinality(j.runs_on) > 0
          AND (labels_ IS NULL OR j.runs_on <@ labels_)
          AND (CASE WHEN rid IS NOT NULL THEN j.repo_id = rid
                    ELSE j.repo_id IN (SELECT p.id FROM repos p WHERE p.org_id = oid) END)) s
  GROUP BY s.runs_on
  ORDER BY count(*) FILTER (WHERE s.status = 'queued') DESC, s.runs_on
  LIMIT 100;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_runner_demand(uuid, uuid, text, text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_runner_demand(uuid, uuid, text, text[]) TO hagane_app;
