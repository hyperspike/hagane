-- +goose Up
-- Projects and repos, many to many (PL8, docs/design/planning.md §11), and
-- boards with editable columns.
--
-- A project is linked to repos of its own owner, as GitHub's
-- linkProjectV2ToRepository does, and a repo lists the linked projects
-- its reader may read. Linking takes project.admin on the project and
-- repo.settings.write on the repo; the policies say so, and the trigger
-- keeps a link to one owner. A repo deleted or moved to another owner
-- loses its links; a project deleted loses its own.
--
-- A new project starts with a board by Status, then a table. A view keeps
-- its board's column limits (WIP: a count it warns past, never refuses)
-- and its hidden columns, by option or iteration id, or "none" for the
-- column of items without a value.
CREATE TABLE project_repos (
  project_id uuid NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  repo_id    uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  linked_by  uuid REFERENCES principals(id) ON DELETE SET NULL,
  linked_at  timestamptz NOT NULL,
  PRIMARY KEY (project_id, repo_id)
);
CREATE INDEX project_repos_repo ON project_repos (repo_id);

-- A link is of a live repo of the project's owner, and a project has at
-- most 100. The repo's row is held while it is checked (a move to another
-- owner waits), then the project's, so two links at once can't both be
-- the 101st.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_repo_check() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE ro uuid; po uuid;
BEGIN
  SELECT x.org_id INTO ro FROM repos x WHERE x.id = NEW.repo_id AND x.deleted_at IS NULL FOR SHARE;
  SELECT j.org_id INTO po FROM projects j WHERE j.id = NEW.project_id FOR NO KEY UPDATE;
  IF ro IS NULL OR po IS NULL OR ro <> po THEN
    RAISE EXCEPTION 'a project links only repos of its own owner' USING ERRCODE = 'check_violation', CONSTRAINT = 'project_repos_owner';
  END IF;
  IF (SELECT count(*) FROM project_repos l WHERE l.project_id = NEW.project_id) >= 100 THEN
    RAISE EXCEPTION 'a project links at most 100 repos' USING ERRCODE = 'check_violation', CONSTRAINT = 'project_repos_limit';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_repos_check BEFORE INSERT ON project_repos FOR EACH ROW EXECUTE FUNCTION hagane_project_repo_check();

-- A repo deleted, or moved to another owner, loses its links: a restored
-- one has none.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_repos_gone() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  DELETE FROM project_repos l WHERE l.repo_id = NEW.id;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER repos_project_links AFTER UPDATE OF org_id, deleted_at ON repos FOR EACH ROW
  WHEN (OLD.org_id IS DISTINCT FROM NEW.org_id OR (OLD.deleted_at IS NULL AND NEW.deleted_at IS NOT NULL))
  EXECUTE FUNCTION hagane_project_repos_gone();

-- Read by those who read both; made and taken away by those who are the
-- project's admins and change the repo's settings.
ALTER TABLE project_repos ENABLE ROW LEVEL SECURITY;
CREATE POLICY project_repos_read ON project_repos FOR SELECT TO hagane_app
  USING ('project.read' = ANY(hagane_request_project_perms(project_id))
    AND 'repo.metadata.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY project_repos_insert ON project_repos FOR INSERT TO hagane_app
  WITH CHECK ('project.admin' = ANY(hagane_request_project_perms(project_id))
    AND 'repo.settings.write' = ANY(hagane_request_repo_perms(repo_id))
    AND linked_by IS NOT DISTINCT FROM hagane_current_principal());
-- Either side may take a link away: the project's admins from the
-- project, the repo's settings writers from the repo (Dan, 2026-12-25).
CREATE POLICY project_repos_delete ON project_repos FOR DELETE TO hagane_app
  USING ('project.admin' = ANY(hagane_request_project_perms(project_id))
    OR 'repo.settings.write' = ANY(hagane_request_repo_perms(repo_id)));
GRANT SELECT, INSERT, DELETE ON project_repos TO hagane_app;

-- A view's board columns: limits by option or iteration id ("none" for
-- the items without a value), and the columns it hides, both of the field
-- columns_field. Once the board is of another field (its column_field
-- changed, or the Status it fell back to deleted) they are read as none.
ALTER TABLE project_views
  ADD COLUMN column_limits jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(column_limits) = 'object'),
  ADD COLUMN hidden_columns text[] NOT NULL DEFAULT '{}' CHECK (cardinality(hidden_columns) <= 101),
  ADD COLUMN columns_field uuid REFERENCES project_fields(id) ON DELETE SET NULL;

-- A field's version, raised by every change of its name, options or
-- iterations, whoever writes it: updateProjectField's expected_version
-- refuses a whole list read before another's change.
ALTER TABLE project_fields ADD COLUMN version bigint NOT NULL DEFAULT 1;
-- +goose StatementBegin
CREATE FUNCTION hagane_project_field_version() RETURNS trigger
LANGUAGE plpgsql SET search_path = public, pg_temp AS $$
BEGIN
  NEW.version := OLD.version + 1;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_fields_version BEFORE UPDATE OF name, options, iteration ON project_fields FOR EACH ROW
  WHEN (OLD.name IS DISTINCT FROM NEW.name OR OLD.options IS DISTINCT FROM NEW.options OR OLD.iteration IS DISTINCT FROM NEW.iteration)
  EXECUTE FUNCTION hagane_project_field_version();

-- An option or iteration taken off a field comes off the views' limits
-- and hidden columns too.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_view_columns_gone() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE gone text[];
BEGIN
  gone := ARRAY(
    (SELECT o->>'id' FROM jsonb_array_elements(OLD.options) o
     UNION SELECT x->>'id' FROM jsonb_array_elements(coalesce(OLD.iteration->'iterations', '[]')) x)
    EXCEPT
    (SELECT o->>'id' FROM jsonb_array_elements(NEW.options) o
     UNION SELECT x->>'id' FROM jsonb_array_elements(coalesce(NEW.iteration->'iterations', '[]')) x));
  IF cardinality(gone) > 0 THEN
    UPDATE project_views w SET column_limits = w.column_limits - gone,
      hidden_columns = ARRAY(SELECT h FROM unnest(w.hidden_columns) h WHERE h <> ALL(gone))
    WHERE w.project_id = NEW.project_id AND (w.column_limits ?| gone OR w.hidden_columns && gone);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_fields_view_columns AFTER UPDATE OF options, iteration ON project_fields FOR EACH ROW
  WHEN (OLD.options IS DISTINCT FROM NEW.options OR OLD.iteration IS DISTINCT FROM NEW.iteration)
  EXECUTE FUNCTION hagane_project_view_columns_gone();

-- What a new project has: as in 00156, with a board by Status first and a
-- table second.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_project_defaults() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  sid uuid := gen_random_uuid(); todo uuid := gen_random_uuid(); doing uuid := gen_random_uuid(); done uuid := gen_random_uuid();
  at_ timestamptz := NEW.created_at;
BEGIN
  INSERT INTO project_fields (id, project_id, name, kind, options, position, created_at, updated_at) VALUES
    (sid, NEW.id, 'Status', 'single_select', jsonb_build_array(
      jsonb_build_object('id', todo, 'name', 'Todo', 'color', 'green', 'description', 'This item hasn''t been started'),
      jsonb_build_object('id', doing, 'name', 'In progress', 'color', 'yellow', 'description', 'This is actively being worked on'),
      jsonb_build_object('id', done, 'name', 'Done', 'color', 'purple', 'description', 'This has been completed')), 0, at_, at_);
  INSERT INTO project_views (project_id, number, name, layout, column_field, fields, position, created_at, updated_at) VALUES
    (NEW.id, 1, 'Board', 'board', sid::text, ARRAY['title', 'assignees', 'labels'], 0, at_, at_),
    (NEW.id, 2, 'Table', 'table', NULL, ARRAY['title', 'assignees', sid::text], 1, at_, at_);
  INSERT INTO project_workflows (project_id, kind, enabled, field_id, option_id, option_ids, updated_at) VALUES
    (NEW.id, 'item_added', true, sid, todo, '{}', at_),
    (NEW.id, 'item_closed', true, sid, done, '{}', at_),
    (NEW.id, 'pull_merged', true, sid, done, '{}', at_),
    (NEW.id, 'item_reopened', true, sid, doing, '{}', at_),
    (NEW.id, 'auto_add', false, NULL, NULL, '{}', at_),
    (NEW.id, 'auto_archive', false, NULL, NULL, '{}', at_),
    (NEW.id, 'status_closes', false, sid, NULL, ARRAY[done], at_);
  IF NEW.creator_id IS NOT NULL AND EXISTS (SELECT 1 FROM orgs o WHERE o.id = NEW.org_id AND o.personal_principal_id IS NULL) THEN
    INSERT INTO project_collaborators (project_id, principal_id, role, created_at) VALUES (NEW.id, NEW.creator_id, 'admin', at_);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- An import links the project it made or matched to its repo, when the
-- source has them linked, under its lease; only within one owner, and only
-- when whoever started the import may link them, as linkProjectRepo asks:
-- project.admin on the project (one an earlier import made may since be
-- out of their hands) and repo.settings.write on the repo. A project that
-- already has 100 links gets no more. 'lost' without the lease, else 'ok'
-- or 'no_permission'.
-- +goose StatementBegin
CREATE FUNCTION hagane_import_project_link(irid uuid, held uuid, pid uuid, now_at timestamptz) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held); starter uuid;
BEGIN
  IF r.id IS NULL THEN RETURN 'lost'; END IF;
  IF NOT EXISTS (SELECT 1 FROM import_projects y WHERE y.import_id = r.import_id AND y.project_id = pid) THEN
    RAISE EXCEPTION 'project % is no project of this import', pid USING ERRCODE = 'insufficient_privilege';
  END IF;
  SELECT i.created_by INTO starter FROM imports i WHERE i.id = r.import_id;
  IF starter IS NULL OR NOT 'project.admin' = ANY(hagane_effective_project_perms(starter, NULL, pid))
     -- Their own grants on the repo: while it is importing, what they
     -- get through it is reading only (00111), which says nothing here.
     OR NOT 'repo.settings.write' = ANY(hagane_own_repo_perms(starter, r.repo_id)) THEN
    RETURN 'no_permission';
  END IF;
  BEGIN
    INSERT INTO project_repos (project_id, repo_id, linked_by, linked_at)
    SELECT pid, x.id, starter, now_at
    FROM repos x JOIN projects j ON j.id = pid AND j.org_id = x.org_id
    WHERE x.id = r.repo_id AND x.deleted_at IS NULL
    ON CONFLICT DO NOTHING;
  EXCEPTION WHEN check_violation THEN
    NULL;
  END;
  RETURN 'ok';
END $$;
-- +goose StatementEnd

-- Taking a link away, by either side: the project's admins, or the repo's
-- settings writers, even when they can't read the other side, which this
-- reads past the policies for. The repo's name when a link went, else
-- NULL.
-- +goose StatementBegin
CREATE FUNCTION hagane_project_repo_unlink(pid uuid, rid uuid) RETURNS text
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF NOT ('project.admin' = ANY(hagane_request_project_perms(pid))
      OR 'repo.settings.write' = ANY(hagane_request_repo_perms(rid))) THEN
    RETURN NULL;
  END IF;
  DELETE FROM project_repos WHERE project_id = pid AND repo_id = rid;
  IF NOT FOUND THEN RETURN NULL; END IF;
  RETURN (SELECT x.name FROM repos x WHERE x.id = rid);
END $$;
-- +goose StatementEnd

-- The code graph (PL5, 00158): a linked project enters the repo's graph as
-- a project node, with items there or not, and is read as the rest are.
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
    -- every repo with items in a project, or linked to it (00173), for the
    -- project's own, and a link's repo for a link's; and the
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
         OR v.type IN ('pull.merged', 'pull.closed', 'pull.reopened', 'pull.edited', 'project.repo_linked', 'project.repo_unlinked')
      UNION
      SELECT pi.repo_id FROM ev v JOIN project_items pi ON pi.project_id = v.project_id AND pi.repo_id IS NOT NULL
      WHERE v.project_id IS NOT NULL AND v.type LIKE 'project.%'
      UNION
      SELECT l.repo_id FROM ev v JOIN project_repos l ON l.project_id = v.project_id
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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_graph_planning(rid uuid, branch_ text) RETURNS jsonb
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
    UNION
    -- Linked to the repo (00173), with items here or not: always of the
    -- repo's own org.
    SELECT j.id, j.number, j.title, j.public, j.closed_at, po.login
    FROM project_repos l JOIN projects j ON j.id = l.project_id JOIN orgs po ON po.id = j.org_id AND po.deleted_at IS NULL
    WHERE l.repo_id = rid AND (j.public OR j.org_id = r.org_id)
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
        'title', p.title, 'public', p.public, 'closed', p.closed_at IS NOT NULL,
        'linked', EXISTS (SELECT 1 FROM project_repos l WHERE l.repo_id = rid AND l.project_id = p.id)) ORDER BY p.owner, p.number), '[]') FROM projs p),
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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_graph_readable_projects(rid uuid) RETURNS uuid[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(array_agg(x.project_id ORDER BY x.project_id), '{}')
  FROM hagane_request_projects_perms(ARRAY(SELECT DISTINCT pi.project_id FROM project_items pi
                                           WHERE pi.repo_id = rid AND pi.issue_id IS NOT NULL
                                           UNION SELECT l.project_id FROM project_repos l WHERE l.repo_id = rid)) x
  WHERE 'project.read' = ANY(x.perms) AND 'repo.contents.read' = ANY(hagane_request_repo_perms(rid))
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_project_repo_check(), hagane_project_repos_gone(), hagane_project_view_columns_gone(), hagane_project_field_version(),
  hagane_import_project_link(uuid, uuid, uuid, timestamptz), hagane_project_repo_unlink(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_project_link(uuid, uuid, uuid, timestamptz), hagane_project_repo_unlink(uuid, uuid) TO hagane_app;

-- +goose Down
-- 00158's.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_graph_readable_projects(rid uuid) RETURNS uuid[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT coalesce(array_agg(x.project_id ORDER BY x.project_id), '{}')
  FROM hagane_request_projects_perms(ARRAY(SELECT DISTINCT pi.project_id FROM project_items pi
                                           WHERE pi.repo_id = rid AND pi.issue_id IS NOT NULL)) x
  WHERE 'project.read' = ANY(x.perms) AND 'repo.contents.read' = ANY(hagane_request_repo_perms(rid))
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_graph_planning(rid uuid, branch_ text) RETURNS jsonb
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
DROP FUNCTION hagane_project_repo_unlink(uuid, uuid);
DROP FUNCTION hagane_import_project_link(uuid, uuid, uuid, timestamptz);
-- 00156's.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_project_defaults() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  sid uuid := gen_random_uuid(); todo uuid := gen_random_uuid(); doing uuid := gen_random_uuid(); done uuid := gen_random_uuid();
  at_ timestamptz := NEW.created_at;
BEGIN
  INSERT INTO project_fields (id, project_id, name, kind, options, position, created_at, updated_at) VALUES
    (sid, NEW.id, 'Status', 'single_select', jsonb_build_array(
      jsonb_build_object('id', todo, 'name', 'Todo', 'color', 'green', 'description', 'This item hasn''t been started'),
      jsonb_build_object('id', doing, 'name', 'In progress', 'color', 'yellow', 'description', 'This is actively being worked on'),
      jsonb_build_object('id', done, 'name', 'Done', 'color', 'purple', 'description', 'This has been completed')), 0, at_, at_);
  INSERT INTO project_views (project_id, number, name, layout, fields, created_at, updated_at)
  VALUES (NEW.id, 1, 'View 1', 'table', ARRAY['title', 'assignees', sid::text], at_, at_);
  INSERT INTO project_workflows (project_id, kind, enabled, field_id, option_id, option_ids, updated_at) VALUES
    (NEW.id, 'item_added', true, sid, todo, '{}', at_),
    (NEW.id, 'item_closed', true, sid, done, '{}', at_),
    (NEW.id, 'pull_merged', true, sid, done, '{}', at_),
    (NEW.id, 'item_reopened', true, sid, doing, '{}', at_),
    (NEW.id, 'auto_add', false, NULL, NULL, '{}', at_),
    (NEW.id, 'auto_archive', false, NULL, NULL, '{}', at_),
    (NEW.id, 'status_closes', false, sid, NULL, ARRAY[done], at_);
  IF NEW.creator_id IS NOT NULL AND EXISTS (SELECT 1 FROM orgs o WHERE o.id = NEW.org_id AND o.personal_principal_id IS NULL) THEN
    INSERT INTO project_collaborators (project_id, principal_id, role, created_at) VALUES (NEW.id, NEW.creator_id, 'admin', at_);
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
DROP TRIGGER project_fields_view_columns ON project_fields;
DROP FUNCTION hagane_project_view_columns_gone();
DROP TRIGGER project_fields_version ON project_fields;
DROP FUNCTION hagane_project_field_version();
ALTER TABLE project_fields DROP COLUMN version;
ALTER TABLE project_views DROP COLUMN columns_field, DROP COLUMN hidden_columns, DROP COLUMN column_limits;
DROP TRIGGER repos_project_links ON repos;
DROP TABLE project_repos;
DROP FUNCTION hagane_project_repos_gone();
DROP FUNCTION hagane_project_repo_check();
