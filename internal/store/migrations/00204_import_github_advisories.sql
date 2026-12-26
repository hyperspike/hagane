-- +goose Up
-- GitHub's repository security advisories (docs/design/importers.md §7):
-- private vulnerability reports, drafts and closed ones come as
-- confidential issues; published ones as public issues. GitHub numbers
-- them nowhere, and keeps numbering its issues, so an advisory takes a
-- number past the highest, and moves on when GitHub gives that number to
-- an issue before the import is finished. Their items' source ids are
-- 'ghsa:' and the advisory's id.
-- +goose StatementBegin
-- Moves the advisory that has number n in r's repo, if one does, past
-- the highest number there.
CREATE FUNCTION hagane_import_bump(r import_repos, n bigint) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE a import_items; top bigint;
BEGIN
  SELECT t.* INTO a FROM import_items t WHERE t.import_repo_id = r.id AND t.kind = 'issue' AND t.number = n AND t.source_id LIKE 'ghsa:%';
  IF a.row_id IS NULL THEN RETURN; END IF;
  top := greatest(r.last_number, n, (SELECT max(i.number) FROM issues i WHERE i.repo_id = r.repo_id)) + 1;
  UPDATE issues SET number = top WHERE id = a.row_id;
  UPDATE import_items SET number = top WHERE import_repo_id = r.id AND kind = 'issue' AND source_id = a.source_id;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The numbers advisories have here, by their source ids; one past the
-- highest for each that has none yet, in the order given.
CREATE FUNCTION hagane_import_spare(irid uuid, held uuid, ids text[]) RETURNS TABLE (source_id text, number bigint)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held); top bigint;
BEGIN
  IF r.id IS NULL THEN RETURN; END IF;
  top := greatest(r.last_number, (SELECT max(i.number) FROM issues i WHERE i.repo_id = r.repo_id), 0);
  RETURN QUERY
  WITH given AS (SELECT a.id, a.ord, t.number AS had FROM unnest(ids) WITH ORDINALITY AS a(id, ord)
    LEFT JOIN import_items t ON t.import_repo_id = r.id AND t.kind = 'issue' AND t.source_id = a.id)
  SELECT g.id, coalesce(g.had, top + row_number() OVER (PARTITION BY g.had IS NULL ORDER BY g.ord))
  FROM given g ORDER BY g.ord;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
-- The source id of the issue that has a number here, if it is an advisory.
CREATE FUNCTION hagane_import_advisory(irid uuid, held uuid, number_ bigint) RETURNS text
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN coalesce((SELECT t.source_id FROM import_items t WHERE t.import_repo_id = r.id AND t.kind = 'issue' AND t.number = number_
    AND t.source_id LIKE 'ghsa:%'), '');
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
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
    IF t.row_id IS NULL AND x->>'id' NOT LIKE 'ghsa:%' THEN
      -- GitHub gave this number since an advisory took it here.
      PERFORM hagane_import_bump(r, (x->>'number')::bigint);
    END IF;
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

REVOKE ALL ON FUNCTION hagane_import_bump(import_repos, bigint), hagane_import_spare(uuid, uuid, text[]), hagane_import_advisory(uuid, uuid, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_spare(uuid, uuid, text[]), hagane_import_advisory(uuid, uuid, bigint) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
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

DROP FUNCTION hagane_import_advisory(uuid, uuid, bigint);
DROP FUNCTION hagane_import_spare(uuid, uuid, text[]);
DROP FUNCTION hagane_import_bump(import_repos, bigint);
