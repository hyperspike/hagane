-- +goose Up
-- Importing issues (docs/design/importers.md §4-§6, M2): labels,
-- milestones, issues, comments and reactions, and who wrote them.

-- A person at a source. Not a user here: keyed by the source's own number
-- for them, never by login, which can be renamed or taken by another.
CREATE TABLE import_identities (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  enterprise_id uuid NOT NULL REFERENCES enterprises ON DELETE CASCADE,
  host          text NOT NULL,
  source_id     text NOT NULL,
  login         text NOT NULL CHECK (length(login) BETWEEN 1 AND 100),
  url           text NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL,
  updated_at    timestamptz NOT NULL,
  UNIQUE (enterprise_id, host, source_id)
);
ALTER TABLE import_identities ENABLE ROW LEVEL SECURITY;

-- Who wrote an imported row. author_id stays NULL, so it is no one's here.
ALTER TABLE issues ADD COLUMN import_author_id uuid REFERENCES import_identities ON DELETE SET NULL,
  ADD COLUMN import_closed_by uuid REFERENCES import_identities ON DELETE SET NULL,
  -- When it was written here. Its updated_at is the source's, which may be
  -- years behind the embedder's cursor.
  ADD COLUMN imported_at timestamptz;
ALTER TABLE issue_comments ADD COLUMN import_author_id uuid REFERENCES import_identities ON DELETE SET NULL;
ALTER TABLE issue_refs ADD COLUMN import_actor_id uuid REFERENCES import_identities ON DELETE SET NULL;
ALTER TABLE reactions ALTER COLUMN principal_id DROP NOT NULL,
  ADD COLUMN import_identity_id uuid REFERENCES import_identities ON DELETE CASCADE,
  ADD CONSTRAINT reactions_whose CHECK (num_nonnulls(principal_id, import_identity_id) = 1);
DROP INDEX reactions_one;
CREATE UNIQUE INDEX reactions_one ON reactions (issue_id, coalesce(comment_id, '00000000-0000-0000-0000-000000000000'), coalesce(principal_id, import_identity_id), content);
CREATE INDEX issues_import_author ON issues (import_author_id) WHERE import_author_id IS NOT NULL;
CREATE INDEX issue_comments_import_author ON issue_comments (import_author_id) WHERE import_author_id IS NOT NULL;
CREATE INDEX issue_refs_import_actor ON issue_refs (import_actor_id) WHERE import_actor_id IS NOT NULL;
CREATE INDEX reactions_import_identity ON reactions (import_identity_id) WHERE import_identity_id IS NOT NULL;

-- Who was assigned there. Nobody is here until they are mapped.
CREATE TABLE import_assignees (
  issue_id    uuid NOT NULL REFERENCES issues ON DELETE CASCADE,
  identity_id uuid NOT NULL REFERENCES import_identities ON DELETE CASCADE,
  PRIMARY KEY (issue_id, identity_id)
);
CREATE INDEX import_assignees_identity ON import_assignees (identity_id);
ALTER TABLE import_assignees ENABLE ROW LEVEL SECURITY;

-- What each thing at the source became here, so that a page read twice
-- writes nothing twice.
CREATE TABLE import_items (
  import_repo_id uuid NOT NULL REFERENCES import_repos ON DELETE CASCADE,
  kind       text NOT NULL CHECK (kind IN ('label', 'milestone', 'issue', 'comment')),
  source_id  text NOT NULL,
  row_id     uuid NOT NULL,
  number     bigint,           -- an issue's, NULL once it is gone there; a comment's issue's
  node       text NOT NULL DEFAULT '', -- its id in GraphQL
  changed_at timestamptz,      -- the source's updated_at
  comments   int NOT NULL DEFAULT 0,   -- how many the source says it has
  reactions  int NOT NULL DEFAULT 0,
  run        int NOT NULL,     -- the last run that saw it
  linked     boolean NOT NULL DEFAULT false, -- its references are done
  PRIMARY KEY (import_repo_id, kind, source_id)
);
CREATE INDEX import_items_number ON import_items (import_repo_id, kind, number);
CREATE INDEX import_items_unlinked ON import_items (import_repo_id) WHERE NOT linked AND kind IN ('issue', 'comment');
ALTER TABLE import_items ENABLE ROW LEVEL SECURITY;

ALTER TABLE import_repos DROP CONSTRAINT import_repos_phase_check;
ALTER TABLE import_repos ADD CONSTRAINT import_repos_phase_check
    CHECK (phase IN ('repo', 'git', 'labels', 'issues', 'comments', 'reactions', 'refs', 'scan')),
  ADD COLUMN run int NOT NULL DEFAULT 0,          -- goes up with each start and sync
  ADD COLUMN cursor text NOT NULL DEFAULT '',     -- how far the phase is
  ADD COLUMN last_number bigint NOT NULL DEFAULT 0; -- the highest at the source

DROP INDEX issues_updated_id;
CREATE INDEX issues_embed ON issues (greatest(updated_at, imported_at), id);
DROP FUNCTION hagane_issue_referrers(uuid);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_import_go(oid uuid, iid uuid, again boolean, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  IF coalesce(hagane_import_lock(oid, iid), 'cancelled') IN ('planning', 'finished', 'cancelled') THEN
    RAISE EXCEPTION 'the import can''t run now' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE imports SET started_at = coalesce(started_at, now_at) WHERE id = iid;
  UPDATE import_repos SET phase = CASE WHEN state = 'imported' THEN 'git' ELSE phase END, state = 'importing',
    run = CASE WHEN state = 'failed' THEN run ELSE run + 1 END, cursor = '',
    attempts = 0, last_error = '', not_before = now_at, lease = NULL, leased_until = NULL, updated_at = now_at
  WHERE import_id = iid AND (state IN ('planned', 'failed') OR (again AND state = 'imported'));
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;

CREATE OR REPLACE FUNCTION hagane_import_open(oid uuid, iid uuid, irid uuid, tip text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos;
BEGIN
  IF hagane_import_lock(oid, iid) IS DISTINCT FROM 'imported' THEN
    RAISE EXCEPTION 'the import isn''t ready' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  SELECT * INTO r FROM import_repos x WHERE x.id = irid AND x.import_id = iid AND x.state = 'imported';
  IF NOT FOUND THEN
    RAISE EXCEPTION 'the repo hasn''t arrived' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE repos SET importing = false, import_generation = r.generation, archived = r.archived, updated_at = now_at, version = version + 1
  WHERE id = r.repo_id AND importing AND deleted_at IS NULL;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'the repo isn''t being imported' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  -- Numbers go on after the source's highest, a pull request's too.
  INSERT INTO issue_numbers (repo_id, last)
  SELECT r.repo_id, greatest(r.last_number, (SELECT max(i.number) FROM issues i WHERE i.repo_id = r.repo_id), 0)
  ON CONFLICT (repo_id) DO UPDATE SET last = greatest(issue_numbers.last, excluded.last);
  UPDATE import_repos SET state = 'finished', updated_at = now_at WHERE id = irid;
  UPDATE imports i SET finished_at = now_at
  WHERE i.id = iid AND NOT EXISTS (SELECT 1 FROM import_repos x WHERE x.import_id = iid AND x.state <> 'finished');
  IF tip <> '' THEN
    INSERT INTO graph_builds (repo_id, branch, commit_id, queued_at, not_before)
    SELECT p.id, p.default_branch, tip, now_at, now_at FROM repos p WHERE p.id = r.repo_id
    ON CONFLICT (repo_id, branch) DO UPDATE SET commit_id = excluded.commit_id, not_before = excluded.not_before;
  END IF;
END $$;

CREATE OR REPLACE FUNCTION hagane_import_phase(irid uuid, held uuid, phase_ text, gen bigint, branch text, report_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE repos p SET default_branch = branch FROM import_repos r
  WHERE r.id = irid AND r.lease = held AND r.state = 'importing' AND p.id = r.repo_id AND p.importing AND branch <> '';
  UPDATE import_repos SET default_branch = coalesce(nullif(branch, ''), default_branch), phase = phase_, cursor = '', generation = greatest(generation, gen), report = report || report_, attempts = 1,
    last_error = '', updated_at = now_at
  WHERE id = irid AND lease = held AND state = 'importing';
  RETURN FOUND;
END $$;

-- Imported issues come in the order they were written here.
CREATE OR REPLACE FUNCTION hagane_issues_changed(after_at timestamptz, after_id uuid, until_at timestamptz, lim_ integer)
RETURNS TABLE (id uuid, repo_id uuid, pull boolean, title text, body text, deleted boolean, updated_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT i.id, i.repo_id, i.kind = 'pull', i.title, i.body,
         i.deleted_at IS NOT NULL OR r.id IS NULL OR r.deleted_at IS NOT NULL, greatest(i.updated_at, i.imported_at)
  FROM issues i LEFT JOIN repos r ON r.id = i.repo_id
  WHERE (greatest(i.updated_at, i.imported_at), i.id) > (after_at, after_id) AND greatest(i.updated_at, i.imported_at) < until_at
  ORDER BY greatest(i.updated_at, i.imported_at), i.id
  LIMIT lim_;
END $$;

CREATE OR REPLACE FUNCTION hagane_issue_referrers(target uuid)
RETURNS TABLE (id uuid, at timestamptz, pos bigint, actor_id uuid, import_actor_id uuid, data jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH x AS (
    SELECT DISTINCT ON (f.source_issue) f.*, s.repo_id AS srepo, s.number, s.title, s.kind, s.state
    FROM issue_refs f JOIN issues s ON s.id = f.source_issue AND s.deleted_at IS NULL
      AND (NOT s.confidential OR hagane_request_sees_confidential(s.repo_id, s.id, s.author_id, s.on_behalf_of))
    LEFT JOIN issue_comments c ON c.id = f.source_comment
    LEFT JOIN pull_review_comments l ON l.id = f.source_line
    WHERE f.target_issue = target AND hagane_sees_issue(target) AND c.deleted_at IS NULL AND l.deleted_at IS NULL
      AND 'repo.issues.read' = ANY(hagane_request_repo_perms((SELECT i.repo_id FROM issues i WHERE i.id = target)))
    ORDER BY f.source_issue, f.at, f.pos
  ),
  pm AS (SELECT * FROM hagane_request_repos_perms(ARRAY(SELECT DISTINCT srepo FROM x)))
  SELECT x.id, x.at, x.pos, x.actor_id, x.import_actor_id, jsonb_strip_nulls(jsonb_build_object('repository', o.login || '/' || r.name, 'number', x.number,
    'title', x.title, 'state', x.state, 'pull_request', x.kind = 'pull', 'merged', p.merged_at IS NOT NULL, 'comment_id', x.source_comment,
    'review_id', x.source_review, 'review_comment_id', x.source_line))
  FROM x JOIN pm ON pm.repo_id = x.srepo AND hagane_reads_kind(pm.perms, x.kind)
  JOIN repos r ON r.id = x.srepo AND r.deleted_at IS NULL JOIN orgs o ON o.id = r.org_id
  LEFT JOIN pulls p ON p.issue_id = x.source_issue
$$;

-- Bylines of imported authors, for whoever read a row that names them.
CREATE FUNCTION hagane_import_identity_refs(ids uuid[]) RETURNS TABLE (id uuid, login text, host text, url text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT i.id, i.login, i.host, i.url FROM import_identities i WHERE i.id = ANY(ids)
$$;

-- Who was assigned at the source, on issues the caller may see.
CREATE FUNCTION hagane_import_issue_assignees(ids uuid[]) RETURNS TABLE (issue_id uuid, identity_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.issue_id, a.identity_id FROM import_assignees a JOIN import_identities i ON i.id = a.identity_id
  WHERE a.issue_id = ANY(ids) AND hagane_sees_issue(a.issue_id) ORDER BY lower(i.login)
$$;

-- The row, locked, if the worker still holds it.
CREATE FUNCTION hagane_import_held(irid uuid, held uuid) RETURNS import_repos
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos;
BEGIN
  PERFORM hagane_worker_only();
  SELECT x.* INTO r FROM import_repos x JOIN repos p ON p.id = x.repo_id AND p.importing AND p.deleted_at IS NULL
  WHERE x.id = irid AND x.lease = held AND x.state = 'importing' FOR UPDATE OF x;
  RETURN r;
END $$;

-- The identity of j: {id, login, url}. NULL for an account that is gone.
CREATE FUNCTION hagane_import_identity(iid uuid, j jsonb, now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE i imports; found_ uuid;
BEGIN
  IF coalesce(j->>'id', '') = '' THEN RETURN NULL; END IF;
  SELECT * INTO i FROM imports WHERE id = iid;
  INSERT INTO import_identities AS t (enterprise_id, host, source_id, login, url, created_at, updated_at)
  VALUES (i.enterprise_id, i.host, j->>'id', j->>'login', j->>'url', now_at, now_at)
  ON CONFLICT (enterprise_id, host, source_id) DO UPDATE SET login = excluded.login, url = excluded.url, updated_at = now_at
    WHERE (t.login, t.url) IS DISTINCT FROM (excluded.login, excluded.url);
  SELECT id INTO found_ FROM import_identities WHERE enterprise_id = i.enterprise_id AND host = i.host AND source_id = j->>'id';
  RETURN found_;
END $$;

-- name_, or with a number after it, so that no other of the repo's labels
-- (or milestones) has it, whatever the case.
CREATE FUNCTION hagane_import_free_name(rid uuid, kind_ text, own uuid, name_ text, most int) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int := 1; try text := name_;
BEGIN
  WHILE CASE kind_ WHEN 'label' THEN EXISTS (SELECT 1 FROM labels WHERE repo_id = rid AND lower(name) = lower(try) AND id <> own)
      ELSE EXISTS (SELECT 1 FROM milestones WHERE repo_id = rid AND lower(title) = lower(try) AND id <> own) END LOOP
    n := n + 1;
    try := left(name_, most - length(n::text) - 3) || ' (' || n || ')';
  END LOOP;
  RETURN try;
END $$;

-- The repo's labels are these, and no others: [{id, name, color,
-- description}]. How many, or -1 once the lease is lost.
CREATE FUNCTION hagane_import_labels(irid uuid, held uuid, rows_ jsonb, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos; x jsonb; lid uuid;
BEGIN
  r := hagane_import_held(irid, held);
  IF r.id IS NULL THEN RETURN -1; END IF;
  DELETE FROM labels l USING import_items t WHERE t.import_repo_id = irid AND t.kind = 'label' AND l.id = t.row_id
    AND t.source_id NOT IN (SELECT v->>'id' FROM jsonb_array_elements(rows_) v);
  DELETE FROM import_items t WHERE t.import_repo_id = irid AND t.kind = 'label'
    AND t.source_id NOT IN (SELECT v->>'id' FROM jsonb_array_elements(rows_) v);
  -- Out of each other's way first: two may have swapped names.
  UPDATE labels l SET name = 'import ' || l.id FROM import_items t, jsonb_array_elements(rows_) v
  WHERE t.import_repo_id = irid AND t.kind = 'label' AND l.id = t.row_id AND v->>'id' = t.source_id AND lower(l.name) <> lower(v->>'name');
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT row_id INTO lid FROM import_items WHERE import_repo_id = irid AND kind = 'label' AND source_id = x->>'id';
    IF NOT FOUND THEN
      lid := gen_random_uuid();
      INSERT INTO labels (id, repo_id, name, color, description, created_at, updated_at)
      VALUES (lid, r.repo_id, hagane_import_free_name(r.repo_id, 'label', lid, x->>'name', 50), x->>'color', x->>'description', now_at, now_at);
      INSERT INTO import_items (import_repo_id, kind, source_id, row_id, run) VALUES (irid, 'label', x->>'id', lid, r.run);
    ELSE
      UPDATE labels SET name = hagane_import_free_name(r.repo_id, 'label', lid, x->>'name', 50), color = x->>'color',
        description = x->>'description', updated_at = now_at
      WHERE id = lid AND (name, color, description) IS DISTINCT FROM (x->>'name', x->>'color', x->>'description');
    END IF;
  END LOOP;
  RETURN (SELECT count(*) FROM labels WHERE repo_id = r.repo_id);
END $$;

-- The same for milestones: [{id, title, description, due_on, state,
-- closed_at, created_at, updated_at}].
CREATE FUNCTION hagane_import_milestones(irid uuid, held uuid, rows_ jsonb, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos; x jsonb; mid uuid;
BEGIN
  r := hagane_import_held(irid, held);
  IF r.id IS NULL THEN RETURN -1; END IF;
  DELETE FROM milestones m USING import_items t WHERE t.import_repo_id = irid AND t.kind = 'milestone' AND m.id = t.row_id
    AND t.source_id NOT IN (SELECT v->>'id' FROM jsonb_array_elements(rows_) v);
  DELETE FROM import_items t WHERE t.import_repo_id = irid AND t.kind = 'milestone'
    AND t.source_id NOT IN (SELECT v->>'id' FROM jsonb_array_elements(rows_) v);
  UPDATE milestones m SET title = 'import ' || m.id FROM import_items t, jsonb_array_elements(rows_) v
  WHERE t.import_repo_id = irid AND t.kind = 'milestone' AND m.id = t.row_id AND v->>'id' = t.source_id AND lower(m.title) <> lower(v->>'title');
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT row_id INTO mid FROM import_items WHERE import_repo_id = irid AND kind = 'milestone' AND source_id = x->>'id';
    IF NOT FOUND THEN
      mid := gen_random_uuid();
      INSERT INTO milestones (id, repo_id, title, created_at, updated_at)
      VALUES (mid, r.repo_id, 'import ' || mid, (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz);
      INSERT INTO import_items (import_repo_id, kind, source_id, row_id, run) VALUES (irid, 'milestone', x->>'id', mid, r.run);
    END IF;
    UPDATE milestones SET title = hagane_import_free_name(r.repo_id, 'milestone', mid, x->>'title', 100), description = x->>'description',
      due_on = (x->>'due_on')::date, state = x->>'state', closed_at = (x->>'closed_at')::timestamptz, updated_at = (x->>'updated_at')::timestamptz
    WHERE id = mid;
  END LOOP;
  RETURN (SELECT count(*) FROM milestones WHERE repo_id = r.repo_id);
END $$;

-- A page of issues, and the cursor after it: [{id, node, number, title,
-- body, state, state_reason, author, closed_by, labels, milestone,
-- assignees, locked, lock_reason, created_at, updated_at, closed_at,
-- comments, reactions}]. One that hasn't changed there keeps its body,
-- whose references are done.
CREATE FUNCTION hagane_import_issues(irid uuid, held uuid, rows_ jsonb, cursor_ text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos; x jsonb; t import_items; iid uuid;
BEGIN
  r := hagane_import_held(irid, held);
  IF r.id IS NULL THEN RETURN false; END IF;
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT * INTO t FROM import_items WHERE import_repo_id = irid AND kind = 'issue' AND source_id = x->>'id';
    iid := coalesce(t.row_id, gen_random_uuid());
    IF t.row_id IS NULL THEN
      INSERT INTO issues (id, repo_id, number, title, body, created_at, updated_at, imported_at)
      VALUES (iid, r.repo_id, (x->>'number')::bigint, x->>'title', x->>'body', (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz, now_at);
    END IF;
    IF t.row_id IS NULL OR t.changed_at IS DISTINCT FROM (x->>'updated_at')::timestamptz THEN
      UPDATE issues SET title = x->>'title', body = x->>'body', state = x->>'state', state_reason = x->>'state_reason',
        import_author_id = hagane_import_identity(r.import_id, x->'author', now_at),
        import_closed_by = hagane_import_identity(r.import_id, x->'closed_by', now_at),
        locked_at = CASE WHEN (x->>'locked')::boolean THEN (x->>'updated_at')::timestamptz END, lock_reason = x->>'lock_reason',
        created_at = (x->>'created_at')::timestamptz, updated_at = (x->>'updated_at')::timestamptz,
        closed_at = (x->>'closed_at')::timestamptz, imported_at = now_at, deleted_at = NULL
      WHERE id = iid;
      INSERT INTO import_items (import_repo_id, kind, source_id, row_id, number, node, changed_at, run)
      VALUES (irid, 'issue', x->>'id', iid, (x->>'number')::bigint, x->>'node', (x->>'updated_at')::timestamptz, r.run)
      ON CONFLICT (import_repo_id, kind, source_id) DO UPDATE SET number = excluded.number, changed_at = excluded.changed_at, linked = false;
    END IF;
    -- These can change without the issue's updated_at.
    UPDATE issues SET milestone_id = m.row_id
    FROM (SELECT (SELECT row_id FROM import_items WHERE import_repo_id = irid AND kind = 'milestone' AND source_id = x->>'milestone') AS row_id) m
    WHERE id = iid AND milestone_id IS DISTINCT FROM m.row_id;
    DELETE FROM issue_labels WHERE issue_id = iid AND label_id NOT IN
      (SELECT row_id FROM import_items WHERE import_repo_id = irid AND kind = 'label' AND source_id IN (SELECT jsonb_array_elements_text(x->'labels')));
    INSERT INTO issue_labels (issue_id, label_id)
      SELECT iid, row_id FROM import_items WHERE import_repo_id = irid AND kind = 'label' AND source_id IN (SELECT jsonb_array_elements_text(x->'labels'))
      ON CONFLICT DO NOTHING;
    DELETE FROM import_assignees WHERE issue_id = iid;
    INSERT INTO import_assignees (issue_id, identity_id)
      SELECT iid, w.id FROM (SELECT hagane_import_identity(r.import_id, a, now_at) AS id FROM jsonb_array_elements(x->'assignees') a) w
      WHERE w.id IS NOT NULL ON CONFLICT DO NOTHING;
    IF (x->>'reactions')::int = 0 THEN DELETE FROM reactions WHERE issue_id = iid AND comment_id IS NULL; END IF;
    UPDATE import_items SET run = r.run, comments = (x->>'comments')::int, reactions = (x->>'reactions')::int
    WHERE import_repo_id = irid AND kind = 'issue' AND source_id = x->>'id';
  END LOOP;
  UPDATE import_repos SET cursor = cursor_, attempts = 1, last_error = '', updated_at = now_at,
    last_number = greatest(last_number, (SELECT max((v->>'number')::bigint) FROM jsonb_array_elements(rows_) v))
  WHERE id = irid;
  RETURN true;
END $$;

-- Issues that were here and that this run's listing didn't have.
CREATE FUNCTION hagane_import_unseen(irid uuid, held uuid) RETURNS TABLE (source_id text, number bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT t.source_id, t.number FROM import_items t
  WHERE t.import_repo_id = r.id AND t.kind = 'issue' AND t.run <> r.run AND t.number IS NOT NULL ORDER BY t.number;
END $$;

-- One that is gone at the source goes here, with what was said on it.
CREATE FUNCTION hagane_import_gone(irid uuid, held uuid, source text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held); t import_items;
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  SELECT * INTO t FROM import_items WHERE import_repo_id = irid AND kind = 'issue' AND source_id = source;
  -- Its row stays, as any deleted issue's does: the embedder has to see it,
  -- and it has the number should the issue come back.
  UPDATE issues SET deleted_at = now_at, imported_at = now_at WHERE id = t.row_id;
  DELETE FROM reactions WHERE issue_id = t.row_id;
  DELETE FROM issue_refs WHERE source_issue = t.row_id;
  DELETE FROM issue_comments WHERE issue_id = t.row_id;
  DELETE FROM import_items WHERE import_repo_id = irid AND kind = 'comment' AND number = t.number;
  UPDATE import_items SET number = NULL, changed_at = NULL, comments = 0, reactions = 0, linked = true
  WHERE import_repo_id = irid AND kind = 'issue' AND source_id = source;
  RETURN true;
END $$;

-- A page of comments, and the cursor after it ('' keeps the one there is):
-- [{id, node, number, body, author, created_at, updated_at, reactions}].
-- One on what isn't an issue here is passed over: a pull request's.
CREATE FUNCTION hagane_import_comments(irid uuid, held uuid, rows_ jsonb, cursor_ text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos; x jsonb; t import_items; cid uuid; iid uuid;
BEGIN
  r := hagane_import_held(irid, held);
  IF r.id IS NULL THEN RETURN false; END IF;
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT row_id INTO iid FROM import_items WHERE import_repo_id = irid AND kind = 'issue' AND number = (x->>'number')::bigint;
    CONTINUE WHEN NOT FOUND;
    SELECT * INTO t FROM import_items WHERE import_repo_id = irid AND kind = 'comment' AND source_id = x->>'id';
    cid := coalesce(t.row_id, gen_random_uuid());
    IF t.row_id IS NULL THEN
      INSERT INTO issue_comments (id, issue_id, repo_id, import_author_id, body, created_at, updated_at, edited_at)
      VALUES (cid, iid, r.repo_id, hagane_import_identity(r.import_id, x->'author', now_at), x->>'body', (x->>'created_at')::timestamptz,
        (x->>'updated_at')::timestamptz, nullif((x->>'updated_at')::timestamptz, (x->>'created_at')::timestamptz));
    ELSIF t.changed_at IS DISTINCT FROM (x->>'updated_at')::timestamptz THEN
      UPDATE issue_comments SET import_author_id = hagane_import_identity(r.import_id, x->'author', now_at), body = x->>'body',
        updated_at = (x->>'updated_at')::timestamptz, edited_at = nullif((x->>'updated_at')::timestamptz, (x->>'created_at')::timestamptz)
      WHERE id = cid;
    END IF;
    IF (x->>'reactions')::int = 0 THEN DELETE FROM reactions WHERE comment_id = cid; END IF;
    INSERT INTO import_items (import_repo_id, kind, source_id, row_id, number, node, changed_at, reactions, run)
    VALUES (irid, 'comment', x->>'id', cid, (x->>'number')::bigint, x->>'node', (x->>'updated_at')::timestamptz, (x->>'reactions')::int, r.run)
    ON CONFLICT (import_repo_id, kind, source_id) DO UPDATE SET run = r.run, reactions = excluded.reactions, changed_at = excluded.changed_at,
      linked = import_items.linked AND import_items.changed_at = excluded.changed_at;
  END LOOP;
  UPDATE import_repos SET cursor = coalesce(nullif(cursor_, ''), cursor), attempts = 1, last_error = '', updated_at = now_at WHERE id = irid;
  RETURN true;
END $$;

-- Issues whose comments aren't what the source said: fewer or more seen in
-- this run, or some here that it didn't see.
CREATE FUNCTION hagane_import_uneven(irid uuid, held uuid, lim int) RETURNS TABLE (number bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT i.number FROM import_items i
  LEFT JOIN (SELECT c.number, count(*) FILTER (WHERE c.run = r.run) AS seen, count(*) AS here
    FROM import_items c WHERE c.import_repo_id = r.id AND c.kind = 'comment' GROUP BY c.number) c ON c.number = i.number
  WHERE i.import_repo_id = r.id AND i.kind = 'issue' AND (coalesce(c.seen, 0) <> i.comments OR coalesce(c.here, 0) <> i.comments)
  ORDER BY i.number LIMIT lim;
END $$;

-- An issue's comments are exactly ids, just listed and written.
CREATE FUNCTION hagane_import_even(irid uuid, held uuid, number_ bigint, ids text[], now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  WITH gone AS (DELETE FROM import_items WHERE import_repo_id = irid AND kind = 'comment' AND number = number_ AND NOT source_id = ANY(ids) RETURNING row_id)
  DELETE FROM issue_comments c USING gone WHERE c.id = gone.row_id;
  UPDATE import_items SET comments = cardinality(ids) WHERE import_repo_id = irid AND kind = 'issue' AND number = number_;
  RETURN true;
END $$;

-- The next things with reactions, after one ('kind id').
CREATE FUNCTION hagane_import_reacted(irid uuid, held uuid, after_ text, lim int) RETURNS TABLE (key text, node text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT t.kind || ' ' || t.source_id, t.node FROM import_items t
  WHERE t.import_repo_id = r.id AND t.kind IN ('issue', 'comment') AND t.reactions > 0 AND t.kind || ' ' || t.source_id COLLATE "C" > after_ COLLATE "C"
  ORDER BY (t.kind || ' ' || t.source_id) COLLATE "C" LIMIT lim;
END $$;

-- Sets the reactions of some: [{key, reactions: [{content, at, by}]}].
CREATE FUNCTION hagane_import_reactions(irid uuid, held uuid, rows_ jsonb, cursor_ text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held); x jsonb; t import_items; iid uuid; cid uuid;
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT * INTO t FROM import_items WHERE import_repo_id = irid AND kind = split_part(x->>'key', ' ', 1) AND source_id = split_part(x->>'key', ' ', 2);
    CONTINUE WHEN NOT FOUND;
    cid := CASE WHEN t.kind = 'comment' THEN t.row_id END;
    iid := CASE WHEN t.kind = 'issue' THEN t.row_id ELSE (SELECT c.issue_id FROM issue_comments c WHERE c.id = t.row_id) END;
    DELETE FROM reactions WHERE issue_id = iid AND comment_id IS NOT DISTINCT FROM cid;
    INSERT INTO reactions (repo_id, issue_id, comment_id, import_identity_id, content, created_at)
    SELECT r.repo_id, iid, cid, w.who, w.content, w.at
    FROM (SELECT hagane_import_identity(r.import_id, v->'by', now_at) AS who, v->>'content' AS content, (v->>'at')::timestamptz AS at
      FROM jsonb_array_elements(x->'reactions') v) w WHERE w.who IS NOT NULL ON CONFLICT DO NOTHING;
  END LOOP;
  UPDATE import_repos SET cursor = cursor_, attempts = 1, last_error = '', updated_at = now_at WHERE id = irid;
  RETURN true;
END $$;

-- The next texts whose references aren't done.
CREATE FUNCTION hagane_import_unlinked(irid uuid, held uuid, lim int) RETURNS TABLE (key text, number bigint, body text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT t.kind || ' ' || t.source_id, t.number, coalesce(i.body, c.body) FROM import_items t
  LEFT JOIN issues i ON t.kind = 'issue' AND i.id = t.row_id LEFT JOIN issue_comments c ON t.kind = 'comment' AND c.id = t.row_id
  WHERE t.import_repo_id = r.id AND t.kind IN ('issue', 'comment') AND NOT t.linked LIMIT lim;
END $$;

-- Which of these numbers are issues that came over.
CREATE FUNCTION hagane_import_numbers(irid uuid, held uuid, numbers bigint[]) RETURNS bigint[]
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN ARRAY(SELECT t.number FROM import_items t WHERE t.import_repo_id = r.id AND t.kind = 'issue' AND t.number = ANY(numbers));
END $$;

-- Writes texts back with their references: [{key, body, numbers}]. All in
-- this repo, which whoever runs the import can read. Dated as the text is,
-- since that is their order in a timeline.
CREATE FUNCTION hagane_import_link(irid uuid, held uuid, rows_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held); x jsonb; t import_items; iid uuid; cid uuid; who uuid; at_ timestamptz;
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT * INTO t FROM import_items WHERE import_repo_id = irid AND kind = split_part(x->>'key', ' ', 1) AND source_id = split_part(x->>'key', ' ', 2);
    CONTINUE WHEN NOT FOUND;
    IF t.kind = 'issue' THEN
      cid := NULL;
      UPDATE issues SET body = x->>'body', imported_at = now_at WHERE id = t.row_id AND body <> x->>'body';
      SELECT i.id, i.import_author_id, i.created_at INTO iid, who, at_ FROM issues i WHERE i.id = t.row_id;
    ELSE
      cid := t.row_id;
      UPDATE issue_comments SET body = x->>'body' WHERE id = t.row_id AND body <> x->>'body';
      SELECT c.issue_id, c.import_author_id, c.created_at INTO iid, who, at_ FROM issue_comments c WHERE c.id = t.row_id;
    END IF;
    DELETE FROM issue_refs WHERE source_issue = iid AND source_comment IS NOT DISTINCT FROM cid;
    INSERT INTO issue_refs (source_issue, source_comment, target_issue, import_actor_id, at)
    SELECT iid, cid, n.row_id, who, at_ FROM import_items n
    WHERE n.import_repo_id = irid AND n.kind = 'issue' AND n.row_id <> iid
      AND n.number IN (SELECT v::bigint FROM jsonb_array_elements_text(x->'numbers') v)
    ON CONFLICT DO NOTHING;
    UPDATE import_items SET linked = true WHERE import_repo_id = irid AND kind = t.kind AND source_id = t.source_id;
  END LOOP;
  UPDATE import_repos SET attempts = 1, last_error = '', updated_at = now_at WHERE id = irid;
  RETURN true;
END $$;

-- Where the row is, and what has come over so far. seen is this run's
-- issues; a reaction's source count is what each thing said it had.
CREATE FUNCTION hagane_import_progress(irid uuid, held uuid)
RETURNS TABLE (cursor_ text, seen int, issues int, comments_source int, comments int, reactions_source int, reactions int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  IF r.id IS NULL THEN RETURN; END IF;
  RETURN QUERY SELECT r.cursor, (count(*) FILTER (WHERE t.kind = 'issue' AND t.run = r.run))::int,
    (SELECT count(*) FROM issues i WHERE i.repo_id = r.repo_id AND i.deleted_at IS NULL)::int,
    (coalesce(sum(t.comments) FILTER (WHERE t.kind = 'issue'), 0))::int,
    (SELECT count(*) FROM issue_comments c WHERE c.repo_id = r.repo_id AND c.deleted_at IS NULL)::int,
    (coalesce(sum(t.reactions), 0))::int,
    (SELECT count(*) FROM reactions e WHERE e.repo_id = r.repo_id)::int
  FROM import_items t WHERE t.import_repo_id = irid;
END $$;

-- The source's highest number, an issue's or a pull request's.
CREATE FUNCTION hagane_import_last_number(irid uuid, held uuid, n bigint) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  UPDATE import_repos SET last_number = greatest(last_number, n) WHERE id = r.id;
  RETURN FOUND;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_import_identity_refs(uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_identity_refs(uuid[]) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_issue_assignees(uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_issue_assignees(uuid[]) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_held(uuid, uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_import_identity(uuid, jsonb, timestamptz) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_import_free_name(uuid, text, uuid, text, int) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_import_labels(uuid, uuid, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_labels(uuid, uuid, jsonb, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_milestones(uuid, uuid, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_milestones(uuid, uuid, jsonb, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_issues(uuid, uuid, jsonb, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_issues(uuid, uuid, jsonb, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_unseen(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_unseen(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_gone(uuid, uuid, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_gone(uuid, uuid, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_comments(uuid, uuid, jsonb, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_comments(uuid, uuid, jsonb, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_uneven(uuid, uuid, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_uneven(uuid, uuid, int) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_even(uuid, uuid, bigint, text[], timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_even(uuid, uuid, bigint, text[], timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_reacted(uuid, uuid, text, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_reacted(uuid, uuid, text, int) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_reactions(uuid, uuid, jsonb, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_reactions(uuid, uuid, jsonb, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_unlinked(uuid, uuid, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_unlinked(uuid, uuid, int) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_numbers(uuid, uuid, bigint[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_numbers(uuid, uuid, bigint[]) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_link(uuid, uuid, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_link(uuid, uuid, jsonb, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_progress(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_progress(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_last_number(uuid, uuid, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_last_number(uuid, uuid, bigint) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_issue_referrers(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_issue_referrers(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_import_last_number(uuid, uuid, bigint);
DROP FUNCTION hagane_import_progress(uuid, uuid);
DROP FUNCTION hagane_import_link(uuid, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_import_numbers(uuid, uuid, bigint[]);
DROP FUNCTION hagane_import_unlinked(uuid, uuid, int);
DROP FUNCTION hagane_import_reactions(uuid, uuid, jsonb, text, timestamptz);
DROP FUNCTION hagane_import_reacted(uuid, uuid, text, int);
DROP FUNCTION hagane_import_even(uuid, uuid, bigint, text[], timestamptz);
DROP FUNCTION hagane_import_uneven(uuid, uuid, int);
DROP FUNCTION hagane_import_comments(uuid, uuid, jsonb, text, timestamptz);
DROP FUNCTION hagane_import_gone(uuid, uuid, text, timestamptz);
DROP FUNCTION hagane_import_unseen(uuid, uuid);
DROP FUNCTION hagane_import_issues(uuid, uuid, jsonb, text, timestamptz);
DROP FUNCTION hagane_import_milestones(uuid, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_import_labels(uuid, uuid, jsonb, timestamptz);
DROP FUNCTION hagane_import_free_name(uuid, text, uuid, text, int);
DROP FUNCTION hagane_import_identity(uuid, jsonb, timestamptz);
DROP FUNCTION hagane_import_held(uuid, uuid);
DROP FUNCTION hagane_import_issue_assignees(uuid[]);
DROP FUNCTION hagane_import_identity_refs(uuid[]);
DROP FUNCTION hagane_issue_referrers(uuid);
DROP INDEX issues_embed;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_import_go(oid uuid, iid uuid, again boolean, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE n int;
BEGIN
  IF coalesce(hagane_import_lock(oid, iid), 'cancelled') IN ('planning', 'finished', 'cancelled') THEN
    RAISE EXCEPTION 'the import can''t run now' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE imports SET started_at = coalesce(started_at, now_at) WHERE id = iid;
  UPDATE import_repos SET phase = CASE WHEN state = 'imported' THEN 'git' ELSE phase END, state = 'importing',
    attempts = 0, last_error = '', not_before = now_at, lease = NULL, leased_until = NULL, updated_at = now_at
  WHERE import_id = iid AND (state IN ('planned', 'failed') OR (again AND state = 'imported'));
  GET DIAGNOSTICS n = ROW_COUNT;
  RETURN n;
END $$;
CREATE OR REPLACE FUNCTION hagane_import_open(oid uuid, iid uuid, irid uuid, tip text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos;
BEGIN
  IF hagane_import_lock(oid, iid) IS DISTINCT FROM 'imported' THEN
    RAISE EXCEPTION 'the import isn''t ready' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  SELECT * INTO r FROM import_repos x WHERE x.id = irid AND x.import_id = iid AND x.state = 'imported';
  IF NOT FOUND THEN
    RAISE EXCEPTION 'the repo hasn''t arrived' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE repos SET importing = false, import_generation = r.generation, archived = r.archived, updated_at = now_at, version = version + 1
  WHERE id = r.repo_id AND importing AND deleted_at IS NULL;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'the repo isn''t being imported' USING ERRCODE = 'object_not_in_prerequisite_state';
  END IF;
  UPDATE import_repos SET state = 'finished', updated_at = now_at WHERE id = irid;
  UPDATE imports i SET finished_at = now_at
  WHERE i.id = iid AND NOT EXISTS (SELECT 1 FROM import_repos x WHERE x.import_id = iid AND x.state <> 'finished');
  IF tip <> '' THEN
    INSERT INTO graph_builds (repo_id, branch, commit_id, queued_at, not_before)
    SELECT p.id, p.default_branch, tip, now_at, now_at FROM repos p WHERE p.id = r.repo_id
    ON CONFLICT (repo_id, branch) DO UPDATE SET commit_id = excluded.commit_id, not_before = excluded.not_before;
  END IF;
END $$;
CREATE OR REPLACE FUNCTION hagane_import_phase(irid uuid, held uuid, phase_ text, gen bigint, branch text, report_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE repos p SET default_branch = branch FROM import_repos r
  WHERE r.id = irid AND r.lease = held AND r.state = 'importing' AND p.id = r.repo_id AND p.importing AND branch <> '';
  UPDATE import_repos SET default_branch = coalesce(nullif(branch, ''), default_branch), phase = phase_, generation = greatest(generation, gen), report = report || report_, attempts = 1,
    last_error = '', updated_at = now_at
  WHERE id = irid AND lease = held AND state = 'importing';
  RETURN FOUND;
END $$;
CREATE OR REPLACE FUNCTION hagane_issues_changed(after_at timestamptz, after_id uuid, until_at timestamptz, lim_ integer)
RETURNS TABLE (id uuid, repo_id uuid, pull boolean, title text, body text, deleted boolean, updated_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT i.id, i.repo_id, i.kind = 'pull', i.title, i.body,
         i.deleted_at IS NOT NULL OR r.id IS NULL OR r.deleted_at IS NOT NULL, i.updated_at
  FROM issues i LEFT JOIN repos r ON r.id = i.repo_id
  WHERE (i.updated_at, i.id) > (after_at, after_id) AND i.updated_at < until_at
  ORDER BY i.updated_at, i.id
  LIMIT lim_;
END $$;
CREATE OR REPLACE FUNCTION hagane_issue_referrers(target uuid)
RETURNS TABLE (id uuid, at timestamptz, pos bigint, actor_id uuid, data jsonb)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH x AS (
    SELECT DISTINCT ON (f.source_issue) f.*, s.repo_id AS srepo, s.number, s.title, s.kind, s.state
    FROM issue_refs f JOIN issues s ON s.id = f.source_issue AND s.deleted_at IS NULL
      AND (NOT s.confidential OR hagane_request_sees_confidential(s.repo_id, s.id, s.author_id, s.on_behalf_of))
    LEFT JOIN issue_comments c ON c.id = f.source_comment
    LEFT JOIN pull_review_comments l ON l.id = f.source_line
    WHERE f.target_issue = target AND hagane_sees_issue(target) AND c.deleted_at IS NULL AND l.deleted_at IS NULL
      AND 'repo.issues.read' = ANY(hagane_request_repo_perms((SELECT i.repo_id FROM issues i WHERE i.id = target)))
    ORDER BY f.source_issue, f.at, f.pos
  ),
  pm AS (SELECT * FROM hagane_request_repos_perms(ARRAY(SELECT DISTINCT srepo FROM x)))
  SELECT x.id, x.at, x.pos, x.actor_id, jsonb_strip_nulls(jsonb_build_object('repository', o.login || '/' || r.name, 'number', x.number,
    'title', x.title, 'state', x.state, 'pull_request', x.kind = 'pull', 'merged', p.merged_at IS NOT NULL, 'comment_id', x.source_comment,
    'review_id', x.source_review, 'review_comment_id', x.source_line))
  FROM x JOIN pm ON pm.repo_id = x.srepo AND hagane_reads_kind(pm.perms, x.kind)
  JOIN repos r ON r.id = x.srepo AND r.deleted_at IS NULL JOIN orgs o ON o.id = r.org_id
  LEFT JOIN pulls p ON p.issue_id = x.source_issue
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_issue_referrers(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_issue_referrers(uuid) TO hagane_app;
CREATE INDEX issues_updated_id ON issues (updated_at, id);
DROP TABLE import_assignees;
DROP TABLE import_items;
ALTER TABLE import_repos DROP CONSTRAINT import_repos_phase_check;
UPDATE import_repos SET phase = 'git' WHERE phase NOT IN ('repo', 'git', 'scan');
ALTER TABLE import_repos ADD CONSTRAINT import_repos_phase_check CHECK (phase IN ('repo', 'git', 'scan')),
  DROP COLUMN run, DROP COLUMN cursor, DROP COLUMN last_number;
ALTER TABLE issue_refs DROP COLUMN import_actor_id;
DELETE FROM reactions WHERE principal_id IS NULL;
DROP INDEX reactions_one;
ALTER TABLE reactions DROP CONSTRAINT reactions_whose, DROP COLUMN import_identity_id, ALTER COLUMN principal_id SET NOT NULL;
CREATE UNIQUE INDEX reactions_one ON reactions (issue_id, coalesce(comment_id, '00000000-0000-0000-0000-000000000000'), principal_id, content);
ALTER TABLE issue_comments DROP COLUMN import_author_id;
ALTER TABLE issues DROP COLUMN import_author_id, DROP COLUMN import_closed_by, DROP COLUMN imported_at;
DROP TABLE import_identities;
