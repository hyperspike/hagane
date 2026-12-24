-- +goose Up
-- Importing from GitLab (docs/design/importers.md, M5).

-- GitLab counts issues and merge requests apart, and a repo here counts them
-- together, so each gets a number here (§4). One is given once: a sync adds
-- to these and changes none. They outlive the import, as old commits and
-- addresses go by the old numbers. GitHub's repos have none.
CREATE TABLE import_numbers (
  import_repo_id uuid NOT NULL REFERENCES import_repos ON DELETE CASCADE,
  merge          boolean NOT NULL, -- a merge request's, not an issue's
  iid            bigint NOT NULL CHECK (iid > 0),
  number         bigint NOT NULL CHECK (number > 0),
  PRIMARY KEY (import_repo_id, merge, iid),
  UNIQUE (import_repo_id, number)
);
-- No policies: only the functions below read or write it.
ALTER TABLE import_numbers ENABLE ROW LEVEL SECURITY;

-- A commit written before this names issues by their old numbers.
ALTER TABLE import_repos ADD COLUMN finished_at timestamptz;
UPDATE import_repos SET finished_at = updated_at WHERE state = 'finished';

-- +goose StatementBegin
-- Adds [{merge, iid, number}]. One that has a number keeps it.
CREATE FUNCTION hagane_import_number(irid uuid, held uuid, rows_ jsonb) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  INSERT INTO import_numbers (import_repo_id, merge, iid, number)
  SELECT irid, (v->>'merge')::boolean, (v->>'iid')::bigint, (v->>'number')::bigint FROM jsonb_array_elements(rows_) v
  ON CONFLICT (import_repo_id, merge, iid) DO NOTHING;
  UPDATE import_repos SET last_number = greatest(last_number, (SELECT max(n.number) FROM import_numbers n WHERE n.import_repo_id = irid)) WHERE id = irid;
  RETURN true;
END $$;

-- Where a finished repo came from, if its numbers changed on the way.
CREATE FUNCTION hagane_imported_from(rid uuid) RETURNS TABLE (host text, source text, finished_at timestamptz)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT i.host, r.source, r.finished_at FROM import_repos r JOIN imports i ON i.id = r.import_id
  WHERE r.repo_id = rid AND r.state = 'finished' AND r.finished_at IS NOT NULL
    AND EXISTS (SELECT 1 FROM import_numbers n WHERE n.import_repo_id = r.id);
END $$;

-- The numbers here of a repo's old issues, or merge requests.
CREATE FUNCTION hagane_imported_numbers(rid uuid, merge_ boolean, iids bigint[]) RETURNS TABLE (iid bigint, number bigint)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT n.iid, n.number FROM import_numbers n JOIN import_repos r ON r.id = n.import_repo_id
  WHERE r.repo_id = rid AND r.state = 'finished' AND n.merge = merge_ AND n.iid = ANY(iids);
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
  -- Who was assigned or asked for a review there is here too, if they are
  -- mapped to someone who may read it.
  INSERT INTO issue_assignees (issue_id, principal_id)
  SELECT DISTINCT i.id, p.id FROM issues i JOIN import_assignees a ON a.issue_id = i.id
    JOIN import_identities w ON w.id = a.identity_id JOIN principals p ON p.id = w.mapped_to AND p.deleted_at IS NULL
  WHERE i.repo_id = r.repo_id AND i.deleted_at IS NULL
    AND ARRAY['repo.issues.read', CASE WHEN i.confidential THEN 'repo.issues.confidential.read' ELSE 'repo.issues.read' END]
        <@ hagane_effective_repo_perms(p.id, NULL, r.repo_id)
  ON CONFLICT DO NOTHING;
  INSERT INTO pull_review_requests (issue_id, principal_id, at)
  SELECT DISTINCT i.id, p.id, now_at FROM issues i JOIN import_reviewers a ON a.issue_id = i.id
    JOIN import_identities w ON w.id = a.identity_id JOIN principals p ON p.id = w.mapped_to AND p.deleted_at IS NULL
  WHERE i.repo_id = r.repo_id AND i.deleted_at IS NULL AND i.state = 'open' AND i.author_id IS DISTINCT FROM p.id
    AND 'repo.pulls.read' = ANY(hagane_effective_repo_perms(p.id, NULL, r.repo_id))
  ON CONFLICT DO NOTHING;
  -- Numbers go on after the source's highest, a pull request's too.
  INSERT INTO issue_numbers (repo_id, last)
  SELECT r.repo_id, greatest(r.last_number, (SELECT max(i.number) FROM issues i WHERE i.repo_id = r.repo_id), 0)
  ON CONFLICT (repo_id) DO UPDATE SET last = greatest(issue_numbers.last, excluded.last);
  UPDATE import_repos SET state = 'finished', finished_at = now_at, updated_at = now_at WHERE id = irid;
  UPDATE imports i SET finished_at = now_at
  WHERE i.id = iid AND NOT EXISTS (SELECT 1 FROM import_repos x WHERE x.import_id = iid AND x.state <> 'finished');
  IF tip <> '' THEN
    INSERT INTO graph_builds (repo_id, branch, commit_id, queued_at, not_before)
    SELECT p.id, p.default_branch, tip, now_at, now_at FROM repos p WHERE p.id = r.repo_id
    ON CONFLICT (repo_id, branch) DO UPDATE SET commit_id = excluded.commit_id, not_before = excluded.not_before;
  END IF;
END $$;

-- Confidential issues (00104) come as such.
CREATE OR REPLACE FUNCTION hagane_import_issues(irid uuid, held uuid, rows_ jsonb, cursor_ text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos; x jsonb; t import_items; iid uuid; secret boolean;
BEGIN
  r := hagane_import_held(irid, held);
  IF r.id IS NULL THEN RETURN false; END IF;
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT * INTO t FROM import_items WHERE import_repo_id = irid AND kind = 'issue' AND source_id = x->>'id';
    iid := coalesce(t.row_id, gen_random_uuid());
    -- With the row, never after it, and true for one that doesn't say.
    secret := NOT (x->>'pull')::boolean AND coalesce((x->>'confidential')::boolean, true);
    IF t.row_id IS NULL THEN
      INSERT INTO issues (id, repo_id, number, kind, title, body, confidential, created_at, updated_at, imported_at)
      VALUES (iid, r.repo_id, (x->>'number')::bigint, CASE WHEN (x->>'pull')::boolean THEN 'pull' ELSE 'issue' END, x->>'title', x->>'body', secret, (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz, now_at);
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
    UPDATE issues SET confidential = secret, imported_at = now_at WHERE id = iid AND confidential <> secret;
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_import_number(uuid, uuid, jsonb), hagane_imported_from(uuid), hagane_imported_numbers(uuid, boolean, bigint[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_number(uuid, uuid, jsonb), hagane_imported_from(uuid), hagane_imported_numbers(uuid, boolean, bigint[]) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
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
  -- Who was assigned or asked for a review there is here too, if they are
  -- mapped to someone who may read it.
  INSERT INTO issue_assignees (issue_id, principal_id)
  SELECT DISTINCT i.id, p.id FROM issues i JOIN import_assignees a ON a.issue_id = i.id
    JOIN import_identities w ON w.id = a.identity_id JOIN principals p ON p.id = w.mapped_to AND p.deleted_at IS NULL
  WHERE i.repo_id = r.repo_id AND i.deleted_at IS NULL
    AND ARRAY['repo.issues.read', CASE WHEN i.confidential THEN 'repo.issues.confidential.read' ELSE 'repo.issues.read' END]
        <@ hagane_effective_repo_perms(p.id, NULL, r.repo_id)
  ON CONFLICT DO NOTHING;
  INSERT INTO pull_review_requests (issue_id, principal_id, at)
  SELECT DISTINCT i.id, p.id, now_at FROM issues i JOIN import_reviewers a ON a.issue_id = i.id
    JOIN import_identities w ON w.id = a.identity_id JOIN principals p ON p.id = w.mapped_to AND p.deleted_at IS NULL
  WHERE i.repo_id = r.repo_id AND i.deleted_at IS NULL AND i.state = 'open' AND i.author_id IS DISTINCT FROM p.id
    AND 'repo.pulls.read' = ANY(hagane_effective_repo_perms(p.id, NULL, r.repo_id))
  ON CONFLICT DO NOTHING;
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

CREATE OR REPLACE FUNCTION hagane_import_issues(irid uuid, held uuid, rows_ jsonb, cursor_ text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos; x jsonb; t import_items; iid uuid;
BEGIN
  r := hagane_import_held(irid, held);
  IF r.id IS NULL THEN RETURN false; END IF;
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT * INTO t FROM import_items WHERE import_repo_id = irid AND kind = 'issue' AND source_id = x->>'id';
    iid := coalesce(t.row_id, gen_random_uuid());
    IF t.row_id IS NULL THEN
      INSERT INTO issues (id, repo_id, number, kind, title, body, created_at, updated_at, imported_at)
      VALUES (iid, r.repo_id, (x->>'number')::bigint, CASE WHEN (x->>'pull')::boolean THEN 'pull' ELSE 'issue' END, x->>'title', x->>'body', (x->>'created_at')::timestamptz, (x->>'updated_at')::timestamptz, now_at);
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
-- +goose StatementEnd
DROP FUNCTION hagane_imported_numbers(uuid, boolean, bigint[]);
DROP FUNCTION hagane_imported_from(uuid);
DROP FUNCTION hagane_import_number(uuid, uuid, jsonb);
ALTER TABLE import_repos DROP COLUMN finished_at;
DROP TABLE import_numbers;
