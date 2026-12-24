-- +goose Up
-- Issues and projects in the code graph (docs/design/planning.md §6, PL5).
--
-- The graph of each repo's default branch has a synthetic file,
-- .hagane/planning, with the repo's issues, their projects and iterations,
-- the links between them, and the code their merged pull requests changed.
-- The builder writes it with every build of the default branch, and on its
-- own when issues and projects change: the graph queue follows the change
-- log (events) into graph_planning, one row a repo, and a worker rewrites
-- that file alone, without rebuilding the code.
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
  last_error   text NOT NULL DEFAULT ''
);
CREATE INDEX graph_planning_due ON graph_planning (not_before);
ALTER TABLE graph_planning ENABLE ROW LEVEL SECURITY;

-- The queue (00074), now also of the repos whose planning changed: an
-- issue's or pull request's event, a project item's, a label's, and a
-- project's own, for every repo with items in it. It counts both.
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
      not_before = excluded.not_before, attempts = 0, last_error = '';
    GET DIAGNOSTICS k = ROW_COUNT;
    n := n + k;
    INSERT INTO graph_planning AS g (repo_id, queued_at, not_before)
    SELECT DISTINCT x.repo_id, now_at, now_at FROM (
      SELECT v.repo_id FROM events v
      WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq AND v.seq <= top AND v.repo_id IS NOT NULL
        AND (v.type LIKE 'issue.%' OR v.type LIKE 'project\_item.%' OR v.type LIKE 'label.%'
             OR v.type IN ('pull.merged', 'pull.closed', 'pull.reopened', 'pull.edited'))
      UNION
      SELECT pi.repo_id FROM events v JOIN project_items pi ON pi.project_id = v.project_id AND pi.repo_id IS NOT NULL
      WHERE v.enterprise_id = c.enterprise_id AND v.seq > c.seq AND v.seq <= top AND v.project_id IS NOT NULL
        AND v.type LIKE 'project.%'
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
-- the row, to run again at once.
-- +goose StatementBegin
CREATE FUNCTION hagane_graph_planning_done(rid uuid, queued timestamptz, err text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  IF err = '' THEN
    DELETE FROM graph_planning WHERE repo_id = rid AND queued_at = queued;
  ELSE
    UPDATE graph_planning SET leased_until = NULL, last_error = left(err, 1000),
      not_before = CASE WHEN attempts >= 6 THEN 'infinity'::timestamptz
                        ELSE now_at + least(interval '1 hour', interval '30 seconds' * power(2, attempts - 1)) END
    WHERE repo_id = rid AND queued_at = queued;
  END IF;
  UPDATE graph_planning SET leased_until = NULL WHERE repo_id = rid AND queued_at <> queued;
END $$;
-- +goose StatementEnd

-- What the builder writes into the planning file of repo rid's branch_,
-- as one document; null unless branch_ is the repo's default branch. At
-- most 5000 issues, open ones first, then the most recently updated.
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
  -- An issue another repo's graph may name: of a live public repo, not
  -- deleted or confidential. Links never leave the owner (00140).
  named AS (
    SELECT i.id, i.number, i.state, o2.login || '/' || r2.name || '#' || i.number AS ref
    FROM issues i JOIN repos r2 ON r2.id = i.repo_id AND r2.deleted_at IS NULL AND r2.visibility = 'public'
    JOIN orgs o2 ON o2.id = r2.org_id AND o2.deleted_at IS NULL
    WHERE i.kind = 'issue' AND i.deleted_at IS NULL AND NOT i.confidential AND i.repo_id <> rid
  ),
  -- The other end of a link: in the graph (number) or named (ref).
  ends AS (
    SELECT i.id, jsonb_build_object('number', i.number, 'state', i.state) AS j FROM iss i
    UNION ALL
    SELECT n.id, jsonb_build_object('ref', n.ref, 'state', n.state) FROM named n
  ),
  projs AS MATERIALIZED (
    SELECT DISTINCT j.id, j.number, j.title, j.public, j.closed_at, po.login AS owner
    FROM project_items pi JOIN iss i ON i.id = pi.issue_id
    JOIN projects j ON j.id = pi.project_id JOIN orgs po ON po.id = j.org_id AND po.deleted_at IS NULL
    WHERE pi.archived_at IS NULL AND (j.public OR j.org_id = r.org_id)
  ),
  items AS (
    SELECT pi.id AS item_id, pi.issue_id, p.* FROM project_items pi JOIN projs p ON p.id = pi.project_id
    WHERE pi.archived_at IS NULL AND pi.issue_id IN (SELECT id FROM iss)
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
    FROM issue_refs ir JOIN pulls p ON p.issue_id = ir.source_issue
    JOIN issues pis ON pis.id = p.issue_id AND pis.deleted_at IS NULL
    WHERE ir.closes AND ir.target_issue IN (SELECT id FROM iss) AND p.repo_id = rid AND p.merged_at IS NOT NULL
      AND p.base_ref = r.default_branch
    GROUP BY ir.target_issue
  )
  SELECT jsonb_build_object(
    'owner', r.login, 'repo', r.name,
    'projects', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', p.id, 'owner', p.owner, 'number', p.number,
        'title', p.title, 'public', p.public, 'closed', p.closed_at IS NOT NULL) ORDER BY p.owner, p.number), '[]') FROM projs p),
    'issues', (SELECT coalesce(jsonb_agg(jsonb_build_object(
        'number', i.number, 'title', i.title, 'state', i.state, 'state_reason', i.state_reason,
        'type', (SELECT t.name FROM issue_types t WHERE t.id = i.type_id),
        'labels', (SELECT coalesce(jsonb_agg(l.name ORDER BY l.name), '[]') FROM issue_labels il JOIN labels l ON l.id = il.label_id
                   WHERE il.issue_id = i.id),
        'fields', (SELECT coalesce(jsonb_object_agg(f.name, coalesce(to_jsonb(v.text_value), to_jsonb(v.number_value),
                     to_jsonb(v.date_value::text), (SELECT o->'name' FROM jsonb_array_elements(f.options) o
                                                     WHERE o->>'id' = v.option_id::text LIMIT 1))), '{}')
                   FROM issue_field_values v JOIN issue_fields f ON f.id = v.field_id AND f.archived_at IS NULL
                   WHERE v.issue_id = i.id),
        'parent', (SELECT e.j FROM ends e WHERE e.id = i.parent_id),
        'blocked_by', (SELECT coalesce(jsonb_agg(e.j ORDER BY e.j), '[]') FROM issue_links k JOIN ends e ON e.id = k.source_id
                       WHERE k.target_id = i.id AND k.kind = 'blocks'),
        'blocking', (SELECT coalesce(jsonb_agg(e.j ORDER BY e.j), '[]') FROM issue_links k JOIN ends e ON e.id = k.target_id
                     WHERE k.source_id = i.id AND k.kind = 'blocks'),
        'related', (SELECT coalesce(jsonb_agg(e.j ORDER BY e.j), '[]') FROM issue_links k
                    JOIN ends e ON e.id = CASE WHEN k.source_id = i.id THEN k.target_id ELSE k.source_id END
                    WHERE (k.source_id = i.id OR k.target_id = i.id) AND k.kind = 'relates_to'),
        'projects', coalesce((SELECT ip.j FROM issue_projects ip WHERE ip.issue_id = i.id), '[]'),
        'merges', coalesce((SELECT m.j FROM merges m WHERE m.issue_id = i.id), '[]')
      ) ORDER BY i.number), '[]') FROM iss i)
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

REVOKE ALL ON FUNCTION hagane_graph_planning_claim(timestamptz, interval),
  hagane_graph_planning_done(uuid, timestamptz, text, timestamptz), hagane_graph_planning(uuid, text),
  hagane_graph_readable_projects(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_graph_planning_claim(timestamptz, interval),
  hagane_graph_planning_done(uuid, timestamptz, text, timestamptz), hagane_graph_planning(uuid, text),
  hagane_graph_readable_projects(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_graph_readable_projects(uuid);
DROP FUNCTION hagane_graph_planning(uuid, text);
DROP FUNCTION hagane_graph_planning_done(uuid, timestamptz, text, timestamptz);
DROP FUNCTION hagane_graph_planning_claim(timestamptz, interval);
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
      not_before = excluded.not_before, attempts = 0, last_error = '';
    GET DIAGNOSTICS k = ROW_COUNT;
    n := n + k;
    UPDATE graph_cursors SET seq = top WHERE enterprise_id = c.enterprise_id;
  END LOOP;
  RETURN n;
END $$;
-- +goose StatementEnd
DROP TABLE graph_planning;
