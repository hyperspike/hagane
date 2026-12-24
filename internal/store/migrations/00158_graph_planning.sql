-- +goose Up
-- Issues and projects in the code graph (docs/design/planning.md §6, PL5).
--
-- The graph of each repo's default branch has a synthetic file,
-- .hagane/planning, with the repo's issues, their projects and iterations,
-- the links between them, and the code their merged pull requests changed.
-- Builds never write it. The graph queue follows the change log (events)
-- into graph_planning, one row a repo, a build of the default branch
-- queues a row too, and a worker of its own rewrites that file alone,
-- without rebuilding the code.
--
-- What enters (hagane_graph_planning): the repo's issues, not deleted and
-- never confidential; public projects with items of them; private projects
-- of the repo's own org; never another owner's private ones. A link to an
-- issue of another repo is named only when that repo is public and the
-- issue isn't confidential, as PL1's events name it.
--
-- Who reads a private project's part of the graph is decided per request
-- (hagane_graph_readable_projects), through hagane_effective_project_perms,
-- and the graph database filters on it (codeboard 00069).
CREATE TABLE graph_planning (
  repo_id      uuid PRIMARY KEY REFERENCES repos ON DELETE CASCADE,
  queued_at    timestamptz NOT NULL,
  not_before   timestamptz NOT NULL,
  leased_until timestamptz,
  attempts     int NOT NULL DEFAULT 0,
  last_error   text NOT NULL DEFAULT '',
  -- Partial rewrites in a row: each read some merges' diffs and left the
  -- rest for the next (hagane_graph_planning_partial).
  partials     int NOT NULL DEFAULT 0
);
CREATE INDEX graph_planning_due ON graph_planning (not_before);
ALTER TABLE graph_planning ENABLE ROW LEVEL SECURITY;

-- What a merge commit changed, against its first parent: its paths, and
-- per path the new side's lines it touched (at most 5000 in all). A merged
-- commit never changes, so its diff is read from gitdb once, and every
-- later rewrite places these lines in the code as it is then. Keyed by
-- repo, since an import names its pull requests' commits.
CREATE TABLE graph_merge_changes (
  repo_id   uuid NOT NULL REFERENCES repos ON DELETE CASCADE,
  commit_id text NOT NULL,
  paths     text[] NOT NULL,
  lines     jsonb NOT NULL,
  read_at   timestamptz NOT NULL,
  PRIMARY KEY (repo_id, commit_id)
);
ALTER TABLE graph_merge_changes ENABLE ROW LEVEL SECURITY;

-- The queue, as 00075 has it, now also of the repos whose planning
-- changed. It counts both.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_graph_queue(lim int, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c record; top bigint; k int; n int := 0;
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO graph_cursors (enterprise_id, seq) SELECT e.id, 0 FROM enterprises e ON CONFLICT DO NOTHING;
  FOR c IN SELECT g.enterprise_id, g.seq FROM graph_cursors g ORDER BY g.enterprise_id FOR UPDATE SKIP LOCKED LOOP
    SELECT max(x.seq) INTO top FROM (
      SELECT v.seq FROM events v WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq ORDER BY v.seq LIMIT lim) x;
    CONTINUE WHEN top IS NULL;
    INSERT INTO graph_builds AS g (repo_id, branch, commit_id, queued_at, not_before)
    SELECT DISTINCT ON (v.repo_id, v.payload->>'ref') v.repo_id, substr(v.payload->>'ref', 12),
      CASE WHEN v.type = 'push.deleted' THEN '' ELSE coalesce(v.payload->>'after', '') END, now_at, now_at
    FROM events v JOIN repos r ON r.id = v.repo_id AND r.deleted_at IS NULL
    WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq AND v.seq <= top
      AND v.type IN ('push.created', 'push.updated', 'push.deleted') AND left(v.payload->>'ref', 11) = 'refs/heads/'
    ORDER BY v.repo_id, v.payload->>'ref', v.seq DESC
    ON CONFLICT (repo_id, branch) DO UPDATE SET commit_id = excluded.commit_id, queued_at = excluded.queued_at,
      not_before = excluded.not_before, attempts = 0, last_error = '', failed_at = NULL;
    GET DIAGNOSTICS k = ROW_COUNT;
    n := n + k;
    -- The repos whose planning changed: the event's own, for an issue's,
    -- a pull request's, a project item's, a label's or a repo's event;
    -- every repo with items in a project, for the project's own; and the
    -- repos whose issues link to (or are the parent or a sub-issue of) the
    -- event's issue, or any issue of the event's repo for a repo's event,
    -- since their planning files name it (owner/repo#N) by its state, and
    -- leave it out once it is confidential, deleted or of a private repo.
    WITH ev AS MATERIALIZED (
      SELECT v.type, v.repo_id, v.project_id, v.payload FROM events v
      WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq AND v.seq <= top
        AND (v.repo_id IS NOT NULL OR v.project_id IS NOT NULL)
    ),
    touched AS MATERIALIZED (
      SELECT i.id, i.repo_id, i.parent_id FROM ev v
      JOIN issues i ON i.id = CASE WHEN v.payload->'issue'->>'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                                  THEN (v.payload->'issue'->>'id')::uuid END
        AND i.repo_id = v.repo_id
      WHERE v.type LIKE 'issue.%'
      UNION
      SELECT i.id, i.repo_id, i.parent_id FROM ev v JOIN issues i ON i.repo_id = v.repo_id
      WHERE v.type LIKE 'repo.%'
    )
    INSERT INTO graph_planning AS g (repo_id, queued_at, not_before)
    SELECT DISTINCT x.repo_id, now_at, now_at FROM (
      SELECT v.repo_id FROM ev v
      WHERE v.type LIKE 'issue.%' OR v.type LIKE 'project\_item.%' OR v.type LIKE 'label.%' OR v.type LIKE 'repo.%'
         OR v.type IN ('pull.merged', 'pull.closed', 'pull.reopened', 'pull.edited')
      UNION
      SELECT pi.repo_id FROM ev v JOIN project_items pi ON pi.project_id = v.project_id AND pi.repo_id IS NOT NULL
      WHERE v.project_id IS NOT NULL AND v.type LIKE 'project.%'
      UNION
      SELECT o.repo_id FROM touched t JOIN issue_links k ON k.source_id = t.id JOIN issues o ON o.id = k.target_id
      WHERE o.repo_id <> t.repo_id
      UNION
      SELECT o.repo_id FROM touched t JOIN issue_links k ON k.target_id = t.id JOIN issues o ON o.id = k.source_id
      WHERE o.repo_id <> t.repo_id
      UNION
      SELECT o.repo_id FROM touched t JOIN issues o ON o.parent_id = t.id WHERE o.repo_id <> t.repo_id
      UNION
      SELECT o.repo_id FROM touched t JOIN issues o ON o.id = t.parent_id WHERE o.repo_id <> t.repo_id
    ) x JOIN repos r ON r.id = x.repo_id AND r.deleted_at IS NULL
    ON CONFLICT (repo_id) DO UPDATE SET queued_at = excluded.queued_at, not_before = excluded.not_before,
      attempts = 0, last_error = '';
    GET DIAGNOSTICS k = ROW_COUNT;
    n := n + k;
    UPDATE graph_cursors SET seq = top WHERE enterprise_id = c.enterprise_id;
  END LOOP;
  RETURN n;
END $$;
-- +goose StatementEnd

-- Claims the planning rewrite due first, leasing it for lease. A deleted
-- repo's go.
-- +goose StatementBegin
CREATE FUNCTION hagane_graph_planning_claim(now_at timestamptz, lease interval)
RETURNS TABLE (repo_id uuid, org_id uuid, gitdb_id bigint, owner text, name text, branch text, queued_at timestamptz,
  attempts int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM graph_planning b USING repos r WHERE r.id = b.repo_id AND r.deleted_at IS NOT NULL;
  RETURN QUERY UPDATE graph_planning g SET leased_until = now_at + lease, attempts = g.attempts + 1
  FROM (SELECT b.repo_id FROM graph_planning b
        WHERE b.not_before <= now_at AND (b.leased_until IS NULL OR b.leased_until < now_at)
        ORDER BY b.not_before LIMIT 1 FOR UPDATE SKIP LOCKED) x, repos r, orgs o
  WHERE g.repo_id = x.repo_id AND r.id = g.repo_id AND o.id = r.org_id
  RETURNING g.repo_id, r.org_id, coalesce(r.gitdb_id, 0), o.login, r.name, r.default_branch, g.queued_at, g.attempts;
END $$;
-- +goose StatementEnd

-- Records a claimed rewrite's outcome. One queued since the claim keeps
-- the row, to run as queued. A failure is tried again with backoff, at
-- most an hour apart, and never given up: a rewrite is what takes a
-- confidential or deleted issue out of the graph.
-- +goose StatementBegin
CREATE FUNCTION hagane_graph_planning_done(rid uuid, queued timestamptz, err text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF err = '' THEN
    DELETE FROM graph_planning WHERE repo_id = rid AND queued_at = queued;
  ELSE
    UPDATE graph_planning SET leased_until = NULL, last_error = left(err, 1000),
      not_before = now_at + least(interval '1 hour', interval '30 seconds' * power(2, least(attempts, 10) - 1))
    WHERE repo_id = rid AND queued_at = queued;
  END IF;
  UPDATE graph_planning SET leased_until = NULL WHERE repo_id = rid AND queued_at <> queued;
END $$;
-- +goose StatementEnd

-- Queues a rewrite of repo rid's planning, due after delay, and with
-- linked those of the repos whose issues link to rid's: after a build of
-- the default branch (branch_, when it is the default; null for any), a
-- partial rewrite, a change of the default branch, or before the repo is
-- deleted. A worker may, and a request that may change the repo's
-- settings or contents, or delete it.
-- +goose StatementBegin
CREATE FUNCTION hagane_graph_planning_queue(rid uuid, branch_ text, now_at timestamptz, delay interval, linked boolean) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE perms text[];
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    perms := hagane_request_repo_perms(rid);
    -- No permissions at all (NULL) is not allowed either.
    IF NOT coalesce('repo.settings.write' = ANY(perms) OR 'repo.contents.write' = ANY(perms) OR 'repo.delete' = ANY(perms),
                    false) THEN
      RAISE EXCEPTION 'not allowed' USING ERRCODE = 'insufficient_privilege';
    END IF;
  END IF;
  IF branch_ IS NOT NULL AND NOT EXISTS (SELECT 1 FROM repos WHERE id = rid AND default_branch = branch_) THEN
    RETURN;
  END IF;
  INSERT INTO graph_planning AS g (repo_id, queued_at, not_before)
  SELECT x.repo_id, now_at, now_at + delay FROM (
    SELECT rid AS repo_id
    UNION
    SELECT o.repo_id FROM issues b JOIN issue_links k ON k.source_id = b.id JOIN issues o ON o.id = k.target_id
    WHERE linked AND b.repo_id = rid AND o.repo_id <> rid
    UNION
    SELECT o.repo_id FROM issues b JOIN issue_links k ON k.target_id = b.id JOIN issues o ON o.id = k.source_id
    WHERE linked AND b.repo_id = rid AND o.repo_id <> rid
    UNION
    SELECT o.repo_id FROM issues b JOIN issues o ON o.parent_id = b.id WHERE linked AND b.repo_id = rid AND o.repo_id <> rid
    UNION
    SELECT o.repo_id FROM issues b JOIN issues o ON o.id = b.parent_id WHERE linked AND b.repo_id = rid AND o.repo_id <> rid
  ) x JOIN repos r ON r.id = x.repo_id
  ON CONFLICT (repo_id) DO UPDATE SET queued_at = excluded.queued_at,
    -- A row waiting keeps the sooner time; one being written waits delay.
    not_before = CASE WHEN g.leased_until IS NULL OR g.leased_until < now_at THEN least(g.not_before, excluded.not_before)
                      ELSE excluded.not_before END,
    attempts = 0, last_error = '';
END $$;
-- +goose StatementEnd

-- A rewrite that left diffs to read queues the rest after delay, unless
-- most partial rewrites in a row have run: then it says false, and the
-- rest waits for the repo's next change. A rewrite that isn't partial
-- starts the count again.
-- +goose StatementBegin
CREATE FUNCTION hagane_graph_planning_partial(rid uuid, now_at timestamptz, delay interval, most int, partial boolean) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  PERFORM hagane_worker_only();
  IF NOT partial THEN
    UPDATE graph_planning SET partials = 0 WHERE repo_id = rid;
    RETURN false;
  END IF;
  SELECT partials INTO n FROM graph_planning WHERE repo_id = rid FOR UPDATE;
  IF coalesce(n, 0) >= most THEN
    RETURN false;
  END IF;
  INSERT INTO graph_planning AS g (repo_id, queued_at, not_before, partials) VALUES (rid, now_at, now_at + delay, 1)
  ON CONFLICT (repo_id) DO UPDATE SET queued_at = excluded.queued_at, partials = g.partials + 1,
    not_before = CASE WHEN g.leased_until IS NULL OR g.leased_until < now_at THEN least(g.not_before, excluded.not_before)
                      ELSE excluded.not_before END;
  RETURN true;
END $$;
-- +goose StatementEnd

-- The merge changes stored for rid's commits, and storing one.
-- +goose StatementBegin
CREATE FUNCTION hagane_graph_merge_changes(rid uuid, commits text[]) RETURNS TABLE (commit_id text, paths text[], lines jsonb)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT c.commit_id, c.paths, c.lines FROM graph_merge_changes c
  WHERE c.repo_id = rid AND c.commit_id = ANY(commits);
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_graph_merge_change_put(rid uuid, commit_ text, paths_ text[], lines_ jsonb, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO graph_merge_changes (repo_id, commit_id, paths, lines, read_at) VALUES (rid, commit_, paths_, lines_, now_at)
  ON CONFLICT (repo_id, commit_id) DO NOTHING;
END $$;
-- +goose StatementEnd

-- What the builder writes into the planning file of repo rid's branch_,
-- as one document; null unless branch_ is the repo's default branch. At
-- most 5000 issues, open ones first, then the most recently updated. The
-- other end of a link is looked up only for the links the issues have.
-- +goose StatementBegin
CREATE FUNCTION hagane_graph_planning(rid uuid, branch_ text) RETURNS jsonb
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  r record;
  out jsonb;
BEGIN
  PERFORM hagane_worker_only();
  SELECT x.id, x.org_id, x.name, x.default_branch, o.login INTO r
  FROM repos x JOIN orgs o ON o.id = x.org_id AND o.deleted_at IS NULL WHERE x.id = rid AND x.deleted_at IS NULL;
  IF NOT FOUND OR r.default_branch <> branch_ THEN
    RETURN NULL;
  END IF;
  WITH iss AS MATERIALIZED (
    SELECT i.* FROM issues i
    WHERE i.repo_id = rid AND i.kind = 'issue' AND i.deleted_at IS NULL AND NOT i.confidential
    ORDER BY (i.state = 'open') DESC, i.updated_at DESC, i.number DESC
    LIMIT 5000
  ),
  -- Each link of an issue in the graph, from its side.
  links AS MATERIALIZED (
    SELECT i.id AS issue_id, 'blocked_by' AS role, k.source_id AS other
    FROM iss i JOIN issue_links k ON k.target_id = i.id AND k.kind = 'blocks'
    UNION ALL
    SELECT i.id, 'blocking', k.target_id FROM iss i JOIN issue_links k ON k.source_id = i.id AND k.kind = 'blocks'
    UNION ALL
    SELECT i.id, 'related', k.target_id FROM iss i JOIN issue_links k ON k.source_id = i.id AND k.kind = 'relates_to'
    UNION ALL
    SELECT i.id, 'related', k.source_id FROM iss i JOIN issue_links k ON k.target_id = i.id AND k.kind = 'relates_to'
    UNION ALL
    SELECT i.id, 'parent', i.parent_id FROM iss i WHERE i.parent_id IS NOT NULL
  ),
  -- The other ends: an issue in the graph (number), or one of a live
  -- public repo that isn't deleted or confidential (ref). Links never
  -- leave the owner (00140). Any other end is left out.
  ends AS MATERIALIZED (
    SELECT o.id, CASE WHEN o.repo_id = rid THEN jsonb_build_object('number', o.number, 'state', o.state)
                      ELSE jsonb_build_object('ref', o2.login || '/' || r2.name || '#' || o.number, 'state', o.state) END AS j
    FROM (SELECT DISTINCT l.other FROM links l) l
    JOIN issues o ON o.id = l.other AND o.kind = 'issue' AND o.deleted_at IS NULL AND NOT o.confidential
    JOIN repos r2 ON r2.id = o.repo_id AND r2.deleted_at IS NULL
    JOIN orgs o2 ON o2.id = r2.org_id AND o2.deleted_at IS NULL
    WHERE (o.repo_id = rid AND o.id IN (SELECT id FROM iss)) OR (o.repo_id <> rid AND r2.visibility = 'public')
  ),
  link_j AS (
    SELECT l.issue_id, l.role, jsonb_agg(e.j ORDER BY e.j) AS j
    FROM links l JOIN ends e ON e.id = l.other WHERE l.role <> 'parent'
    GROUP BY l.issue_id, l.role
  ),
  projs AS MATERIALIZED (
    SELECT DISTINCT j.id, j.number, j.title, j.public, j.closed_at, po.login AS owner
    FROM project_items pi JOIN iss i ON i.id = pi.issue_id
    JOIN projects j ON j.id = pi.project_id JOIN orgs po ON po.id = j.org_id AND po.deleted_at IS NULL
    WHERE pi.archived_at IS NULL AND (j.public OR j.org_id = r.org_id)
  ),
  items AS (
    SELECT pi.id AS item_id, pi.issue_id, p.* FROM project_items pi JOIN projs p ON p.id = pi.project_id
    JOIN iss i ON i.id = pi.issue_id
    WHERE pi.archived_at IS NULL
  ),
  issue_projects AS (
    SELECT it.issue_id, jsonb_agg(jsonb_build_object(
      'project_id', it.id, 'project', it.owner || '/' || it.number, 'title', it.title,
      'status', (SELECT o->>'name' FROM project_item_values v JOIN project_fields f ON f.id = v.field_id
                 CROSS JOIN LATERAL jsonb_array_elements(f.options) o
                 WHERE v.item_id = it.item_id AND f.kind = 'single_select' AND lower(f.name) = 'status'
                   AND o->>'id' = v.option_id::text LIMIT 1),
      'iterations', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', x->>'id', 'field', f.name, 'title', x->>'title',
                       'start_date', x->>'start_date', 'duration', (x->>'duration')::int) ORDER BY f.position, f.name), '[]')
                     FROM project_item_values v JOIN project_fields f ON f.id = v.field_id AND f.kind = 'iteration'
                     CROSS JOIN LATERAL jsonb_array_elements(f.iteration->'iterations') x
                     WHERE v.item_id = it.item_id AND x->>'id' = v.iteration_id::text)
    ) ORDER BY it.owner, it.number) AS j
    FROM items it GROUP BY it.issue_id
  ),
  merges AS (
    SELECT ir.target_issue AS issue_id, jsonb_agg(DISTINCT jsonb_build_object('pull', pis.number, 'commit', p.merge_commit_sha,
      'method', coalesce(p.merge_method, 'merge'))) AS j
    FROM issue_refs ir JOIN iss i ON i.id = ir.target_issue
    JOIN pulls p ON p.issue_id = ir.source_issue
    JOIN issues pis ON pis.id = p.issue_id AND pis.deleted_at IS NULL
    WHERE ir.closes AND p.repo_id = rid AND p.merged_at IS NOT NULL AND p.base_ref = r.default_branch
    GROUP BY ir.target_issue
  )
  SELECT jsonb_build_object(
    'owner', r.login, 'repo', r.name,
    'projects', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', p.id, 'owner', p.owner, 'number', p.number,
        'title', p.title, 'public', p.public, 'closed', p.closed_at IS NOT NULL) ORDER BY p.owner, p.number), '[]') FROM projs p),
    'issues', (SELECT coalesce(jsonb_agg(jsonb_build_object(
        'number', i.number, 'title', i.title, 'state', i.state, 'state_reason', i.state_reason,
        'type', t.name,
        'labels', (SELECT coalesce(jsonb_agg(l.name ORDER BY l.name), '[]') FROM issue_labels il JOIN labels l ON l.id = il.label_id
                   WHERE il.issue_id = i.id),
        'fields', (SELECT coalesce(jsonb_object_agg(f.name, coalesce(to_jsonb(v.text_value), to_jsonb(v.number_value),
                     to_jsonb(v.date_value::text), (SELECT o->'name' FROM jsonb_array_elements(f.options) o
                                                     WHERE o->>'id' = v.option_id::text LIMIT 1))), '{}')
                   FROM issue_field_values v JOIN issue_fields f ON f.id = v.field_id AND f.archived_at IS NULL
                   WHERE v.issue_id = i.id),
        'parent', pe.j,
        'blocked_by', coalesce(bb.j, '[]'), 'blocking', coalesce(bk.j, '[]'), 'related', coalesce(rl.j, '[]'),
        'projects', coalesce(ip.j, '[]'),
        'merges', coalesce(m.j, '[]')
      ) ORDER BY i.number), '[]')
      FROM iss i
      LEFT JOIN issue_types t ON t.id = i.type_id
      LEFT JOIN ends pe ON pe.id = i.parent_id
      LEFT JOIN link_j bb ON bb.issue_id = i.id AND bb.role = 'blocked_by'
      LEFT JOIN link_j bk ON bk.issue_id = i.id AND bk.role = 'blocking'
      LEFT JOIN link_j rl ON rl.issue_id = i.id AND rl.role = 'related'
      LEFT JOIN issue_projects ip ON ip.issue_id = i.id
      LEFT JOIN merges m ON m.issue_id = i.id)
  ) INTO out;
  RETURN out;
END $$;
-- +goose StatementEnd

-- The projects whose part of repo rid's graph the request may read: those
-- with items of the repo's issues that it holds project.read on, through
-- hagane_effective_project_perms. None unless it reads the repo's code.
-- +goose StatementBegin
CREATE FUNCTION hagane_graph_readable_projects(rid uuid) RETURNS uuid[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(array_agg(x.project_id ORDER BY x.project_id), '{}')
  FROM hagane_request_projects_perms(ARRAY(SELECT DISTINCT pi.project_id FROM project_items pi
                                           WHERE pi.repo_id = rid AND pi.issue_id IS NOT NULL)) x
  WHERE 'project.read' = ANY(x.perms) AND 'repo.contents.read' = ANY(hagane_request_repo_perms(rid))
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_graph_planning_partial(uuid, timestamptz, interval, int, boolean),
  hagane_graph_merge_changes(uuid, text[]), hagane_graph_merge_change_put(uuid, text, text[], jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_graph_planning_partial(uuid, timestamptz, interval, int, boolean),
  hagane_graph_merge_changes(uuid, text[]), hagane_graph_merge_change_put(uuid, text, text[], jsonb, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_graph_planning_claim(timestamptz, interval),
  hagane_graph_planning_done(uuid, timestamptz, text, timestamptz), hagane_graph_planning(uuid, text),
  hagane_graph_planning_queue(uuid, text, timestamptz, interval, boolean), hagane_graph_readable_projects(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_graph_planning_claim(timestamptz, interval),
  hagane_graph_planning_done(uuid, timestamptz, text, timestamptz), hagane_graph_planning(uuid, text),
  hagane_graph_planning_queue(uuid, text, timestamptz, interval, boolean), hagane_graph_readable_projects(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_graph_merge_change_put(uuid, text, text[], jsonb, timestamptz);
DROP FUNCTION hagane_graph_merge_changes(uuid, text[]);
DROP FUNCTION hagane_graph_planning_partial(uuid, timestamptz, interval, int, boolean);
DROP FUNCTION hagane_graph_readable_projects(uuid);
DROP FUNCTION hagane_graph_planning(uuid, text);
DROP FUNCTION hagane_graph_planning_queue(uuid, text, timestamptz, interval, boolean);
DROP FUNCTION hagane_graph_planning_done(uuid, timestamptz, text, timestamptz);
DROP FUNCTION hagane_graph_planning_claim(timestamptz, interval);
-- 00075's queue.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_graph_queue(lim int, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE c record; top bigint; k int; n int := 0;
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO graph_cursors (enterprise_id, seq) SELECT e.id, 0 FROM enterprises e ON CONFLICT DO NOTHING;
  FOR c IN SELECT g.enterprise_id, g.seq FROM graph_cursors g ORDER BY g.enterprise_id FOR UPDATE SKIP LOCKED LOOP
    SELECT max(x.seq) INTO top FROM (
      SELECT v.seq FROM events v WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq ORDER BY v.seq LIMIT lim) x;
    CONTINUE WHEN top IS NULL;
    INSERT INTO graph_builds AS g (repo_id, branch, commit_id, queued_at, not_before)
    SELECT DISTINCT ON (v.repo_id, v.payload->>'ref') v.repo_id, substr(v.payload->>'ref', 12),
      CASE WHEN v.type = 'push.deleted' THEN '' ELSE coalesce(v.payload->>'after', '') END, now_at, now_at
    FROM events v JOIN repos r ON r.id = v.repo_id AND r.deleted_at IS NULL
    WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq AND v.seq <= top
      AND v.type IN ('push.created', 'push.updated', 'push.deleted') AND left(v.payload->>'ref', 11) = 'refs/heads/'
    ORDER BY v.repo_id, v.payload->>'ref', v.seq DESC
    ON CONFLICT (repo_id, branch) DO UPDATE SET commit_id = excluded.commit_id, queued_at = excluded.queued_at,
      not_before = excluded.not_before, attempts = 0, last_error = '', failed_at = NULL;
    GET DIAGNOSTICS k = ROW_COUNT;
    n := n + k;
    UPDATE graph_cursors SET seq = top WHERE enterprise_id = c.enterprise_id;
  END LOOP;
  RETURN n;
END $$;
-- +goose StatementEnd
DROP TABLE graph_merge_changes;
DROP TABLE graph_planning;
