-- +goose Up
-- Importing pull requests (docs/design/importers.md §9, M3): their
-- branches, reviews and line comments, and the timeline of issues too.

ALTER TABLE pulls ADD COLUMN imported boolean NOT NULL DEFAULT false,
  -- owner/name of the source's fork its head was in, '' for none or one
  -- since deleted. The commits are here, at refs/pull/N/head.
  ADD COLUMN import_head_repo text NOT NULL DEFAULT '',
  ADD COLUMN import_merged_by uuid REFERENCES import_identities ON DELETE SET NULL;
-- An imported review counts toward no merge, whoever its author is mapped
-- to: imported says so, as an author since deleted leaves no identity.
ALTER TABLE pull_reviews ADD COLUMN imported boolean NOT NULL DEFAULT false,
  ADD COLUMN import_author_id uuid REFERENCES import_identities ON DELETE SET NULL,
  ADD COLUMN import_dismissed_by uuid REFERENCES import_identities ON DELETE SET NULL;
ALTER TABLE pull_review_comments ADD COLUMN import_author_id uuid REFERENCES import_identities ON DELETE SET NULL,
  ADD COLUMN import_resolved_by uuid REFERENCES import_identities ON DELETE SET NULL,
  -- The lines it is on, as the source had them: its commit may be gone.
  ADD COLUMN diff_hunk text NOT NULL DEFAULT '';
ALTER TABLE issue_events ADD COLUMN import_actor_id uuid REFERENCES import_identities ON DELETE SET NULL;
CREATE INDEX pulls_import_merged_by ON pulls (import_merged_by) WHERE import_merged_by IS NOT NULL;
CREATE INDEX pull_reviews_import_author ON pull_reviews (import_author_id) WHERE import_author_id IS NOT NULL;
CREATE INDEX pull_reviews_import_dismissed_by ON pull_reviews (import_dismissed_by) WHERE import_dismissed_by IS NOT NULL;
CREATE INDEX pull_review_comments_import_author ON pull_review_comments (import_author_id) WHERE import_author_id IS NOT NULL;
CREATE INDEX pull_review_comments_import_resolved_by ON pull_review_comments (import_resolved_by) WHERE import_resolved_by IS NOT NULL;
CREATE INDEX issue_events_import_actor ON issue_events (import_actor_id) WHERE import_actor_id IS NOT NULL;

-- Who was asked for a review there. Nobody is here until they are mapped.
CREATE TABLE import_reviewers (
  issue_id    uuid NOT NULL REFERENCES pulls ON DELETE CASCADE,
  identity_id uuid NOT NULL REFERENCES import_identities ON DELETE CASCADE,
  PRIMARY KEY (issue_id, identity_id)
);
CREATE INDEX import_reviewers_identity ON import_reviewers (identity_id);
ALTER TABLE import_reviewers ENABLE ROW LEVEL SECURITY;

-- A review's or line comment's source_id is its node id; number is its
-- pull request's.
ALTER TABLE import_items DROP CONSTRAINT import_items_kind_check;
ALTER TABLE import_items ADD CONSTRAINT import_items_kind_check CHECK (kind IN ('label', 'milestone', 'issue', 'comment', 'review', 'line')),
  ADD COLUMN reviews int NOT NULL DEFAULT 0, -- how many the source says a pull request has
  ADD COLUMN lines int NOT NULL DEFAULT 0;
DROP INDEX import_items_unlinked;
CREATE INDEX import_items_unlinked ON import_items (import_repo_id) WHERE NOT linked AND kind IN ('issue', 'comment', 'review', 'line');

ALTER TABLE import_repos DROP CONSTRAINT import_repos_phase_check;
ALTER TABLE import_repos ADD CONSTRAINT import_repos_phase_check
    CHECK (phase IN ('repo', 'git', 'labels', 'issues', 'comments', 'pulls', 'events', 'reactions', 'refs', 'scan'));
DROP FUNCTION hagane_import_progress(uuid, uuid);

-- +goose StatementBegin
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

CREATE OR REPLACE FUNCTION hagane_import_gone(irid uuid, held uuid, source text, now_at timestamptz) RETURNS boolean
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
  DELETE FROM issue_events WHERE issue_id = t.row_id;
  DELETE FROM pull_review_comments WHERE issue_id = t.row_id;
  DELETE FROM pull_reviews WHERE issue_id = t.row_id;
  DELETE FROM import_items WHERE import_repo_id = irid AND kind IN ('comment', 'review', 'line') AND number = t.number;
  UPDATE import_items SET number = NULL, changed_at = NULL, comments = 0, reactions = 0, reviews = 0, lines = 0, linked = true
  WHERE import_repo_id = irid AND kind = 'issue' AND source_id = source;
  RETURN true;
END $$;

CREATE OR REPLACE FUNCTION hagane_import_unlinked(irid uuid, held uuid, lim int) RETURNS TABLE (key text, number bigint, body text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT t.kind || ' ' || t.source_id, t.number, coalesce(i.body, c.body, v.body, l.body) FROM import_items t
  LEFT JOIN issues i ON t.kind = 'issue' AND i.id = t.row_id LEFT JOIN issue_comments c ON t.kind = 'comment' AND c.id = t.row_id
  LEFT JOIN pull_reviews v ON t.kind = 'review' AND v.id = t.row_id LEFT JOIN pull_review_comments l ON t.kind = 'line' AND l.id = t.row_id
  WHERE t.import_repo_id = r.id AND t.kind IN ('issue', 'comment', 'review', 'line') AND NOT t.linked LIMIT lim;
END $$;

CREATE OR REPLACE FUNCTION hagane_import_link(irid uuid, held uuid, rows_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held); x jsonb; t import_items; iid uuid; cid uuid; vid uuid; lid uuid; who uuid; at_ timestamptz;
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT * INTO t FROM import_items WHERE import_repo_id = irid AND kind = split_part(x->>'key', ' ', 1) AND source_id = split_part(x->>'key', ' ', 2);
    CONTINUE WHEN NOT FOUND;
    cid := NULL; vid := NULL; lid := NULL;
    IF t.kind = 'issue' THEN
      UPDATE issues SET body = x->>'body', imported_at = now_at WHERE id = t.row_id AND body <> x->>'body';
      SELECT i.id, i.import_author_id, i.created_at INTO iid, who, at_ FROM issues i WHERE i.id = t.row_id;
    ELSIF t.kind = 'comment' THEN
      cid := t.row_id;
      UPDATE issue_comments SET body = x->>'body' WHERE id = t.row_id AND body <> x->>'body';
      SELECT c.issue_id, c.import_author_id, c.created_at INTO iid, who, at_ FROM issue_comments c WHERE c.id = t.row_id;
    ELSIF t.kind = 'review' THEN
      vid := t.row_id;
      UPDATE pull_reviews SET body = x->>'body' WHERE id = t.row_id AND body <> x->>'body';
      SELECT v.issue_id, v.import_author_id, v.submitted_at INTO iid, who, at_ FROM pull_reviews v WHERE v.id = t.row_id;
    ELSE
      lid := t.row_id;
      UPDATE pull_review_comments SET body = x->>'body' WHERE id = t.row_id AND body <> x->>'body';
      SELECT l.issue_id, l.import_author_id, l.created_at INTO iid, who, at_ FROM pull_review_comments l WHERE l.id = t.row_id;
    END IF;
    DELETE FROM issue_refs WHERE source_issue = iid AND source_comment IS NOT DISTINCT FROM cid AND source_review IS NOT DISTINCT FROM vid
      AND source_line IS NOT DISTINCT FROM lid;
    INSERT INTO issue_refs (source_issue, source_comment, source_review, source_line, target_issue, import_actor_id, closes, at)
    SELECT iid, cid, vid, lid, n.row_id, who, t.kind = 'issue' AND x->'closes' @> to_jsonb(n.number)
      AND EXISTS (SELECT 1 FROM issues i WHERE i.id = iid AND i.kind = 'pull'), at_ FROM import_items n
    WHERE n.import_repo_id = irid AND n.kind = 'issue' AND n.row_id <> iid
      AND n.number IN (SELECT v::bigint FROM jsonb_array_elements_text(x->'numbers') v)
    ON CONFLICT DO NOTHING;
    UPDATE import_items SET linked = true WHERE import_repo_id = irid AND kind = t.kind AND source_id = t.source_id;
  END LOOP;
  UPDATE import_repos SET attempts = 1, last_error = '', updated_at = now_at WHERE id = irid;
  RETURN true;
END $$;

-- Where the row is, and what has come over so far. seen is this run's
-- issues and seen_pulls its pull requests; a source count is what each
-- thing said it had.
CREATE FUNCTION hagane_import_progress(irid uuid, held uuid)
RETURNS TABLE (cursor_ text, seen int, seen_pulls int, issues int, pulls int, comments_source int, comments int, reviews_source int, reviews int,
               lines_source int, lines int, reactions_source int, reactions int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  IF r.id IS NULL THEN RETURN; END IF;
  RETURN QUERY SELECT r.cursor,
    (count(*) FILTER (WHERE t.kind = 'issue' AND t.run = r.run AND i.kind = 'issue'))::int,
    (count(*) FILTER (WHERE t.kind = 'issue' AND t.run = r.run AND i.kind = 'pull'))::int,
    (count(*) FILTER (WHERE i.kind = 'issue' AND i.deleted_at IS NULL))::int,
    (count(*) FILTER (WHERE i.kind = 'pull' AND i.deleted_at IS NULL))::int,
    (coalesce(sum(t.comments), 0))::int,
    (SELECT count(*) FROM issue_comments c WHERE c.repo_id = r.repo_id AND c.deleted_at IS NULL)::int,
    (coalesce(sum(t.reviews), 0))::int, (SELECT count(*) FROM pull_reviews v WHERE v.repo_id = r.repo_id)::int,
    (coalesce(sum(t.lines), 0))::int, (SELECT count(*) FROM pull_review_comments l WHERE l.repo_id = r.repo_id AND l.deleted_at IS NULL)::int,
    (coalesce(sum(t.reactions), 0))::int, (SELECT count(*) FROM reactions e WHERE e.repo_id = r.repo_id)::int
  FROM import_items t LEFT JOIN issues i ON t.kind = 'issue' AND i.id = t.row_id WHERE t.import_repo_id = irid;
END $$;

-- The next issues and pull requests, or pull requests alone, after one.
CREATE FUNCTION hagane_import_nodes(irid uuid, held uuid, only_pulls boolean, after_ bigint, lim int)
RETURNS TABLE (key text, number bigint, node text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT t.source_id, t.number, t.node FROM import_items t JOIN issues i ON i.id = t.row_id
  WHERE t.import_repo_id = r.id AND t.kind = 'issue' AND t.number > after_ AND (i.kind = 'pull' OR NOT only_pulls)
  ORDER BY t.number LIMIT lim;
END $$;

-- A page of pull requests' own parts, and the cursor after it: [{key,
-- head_ref, base_ref, head_sha, base_sha, draft, merged_at, merged_by,
-- merge_commit, cross, head_repo, reviewers, reviews: [{id, state, body,
-- author, commit, at, updated_at, dismissed_at, dismissed_by,
-- dismiss_message, reactions}], lines: [{id, review, root, author, path,
-- line, start_line, side, commit, body, hunk, created_at, updated_at,
-- resolved_at, resolved_by, reactions}], review_count, line_count}], a thread's first comment before
-- its replies. All of a pull request's, so that what isn't there any more
-- goes.
CREATE FUNCTION hagane_import_pulls(irid uuid, held uuid, rows_ jsonb, cursor_ text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held); x jsonb; y jsonb; t import_items; u import_items; vid uuid; root_ uuid; here uuid[];
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT * INTO t FROM import_items WHERE import_repo_id = irid AND kind = 'issue' AND source_id = x->>'key' AND number IS NOT NULL;
    CONTINUE WHEN NOT FOUND;
    INSERT INTO pulls (issue_id, repo_id, head_ref, base_ref, head_sha, base_sha, draft, merged_at, merge_commit_sha, cross_repo, imported, import_head_repo, import_merged_by)
    VALUES (t.row_id, r.repo_id, x->>'head_ref', x->>'base_ref', x->>'head_sha', x->>'base_sha', (x->>'draft')::boolean, (x->>'merged_at')::timestamptz,
      x->>'merge_commit', (x->>'cross')::boolean, true, x->>'head_repo', hagane_import_identity(r.import_id, x->'merged_by', now_at))
    ON CONFLICT (issue_id) DO UPDATE SET head_ref = excluded.head_ref, base_ref = excluded.base_ref, head_sha = excluded.head_sha, base_sha = excluded.base_sha,
      draft = excluded.draft, merged_at = excluded.merged_at, merge_commit_sha = excluded.merge_commit_sha, cross_repo = excluded.cross_repo,
      import_head_repo = excluded.import_head_repo, import_merged_by = excluded.import_merged_by;
    -- Merged there since the last run: nothing here is to be restacked for it.
    DELETE FROM pull_restacks WHERE issue_id = t.row_id;
    DELETE FROM import_reviewers WHERE issue_id = t.row_id;
    INSERT INTO import_reviewers (issue_id, identity_id)
      SELECT t.row_id, w.id FROM (SELECT hagane_import_identity(r.import_id, a, now_at) AS id FROM jsonb_array_elements(x->'reviewers') a) w
      WHERE w.id IS NOT NULL ON CONFLICT DO NOTHING;

    DELETE FROM import_items WHERE import_repo_id = irid AND number = t.number AND (
      (kind = 'line' AND source_id NOT IN (SELECT v->>'id' FROM jsonb_array_elements(x->'lines') v))
      OR (kind = 'review' AND source_id NOT IN (SELECT v->>'id' FROM jsonb_array_elements(x->'reviews') v)));
    here := ARRAY(SELECT row_id FROM import_items WHERE import_repo_id = irid AND number = t.number AND kind IN ('review', 'line'));
    -- What hung on one that is gone is let go of first, or it goes too.
    UPDATE pull_review_comments SET in_reply_to = NULL WHERE issue_id = t.row_id AND NOT in_reply_to = ANY(here);
    UPDATE pull_review_comments SET review_id = NULL WHERE issue_id = t.row_id AND NOT review_id = ANY(here);
    DELETE FROM pull_review_comments WHERE issue_id = t.row_id AND NOT id = ANY(here);
    DELETE FROM pull_reviews WHERE issue_id = t.row_id AND NOT id = ANY(here);

    FOR y IN SELECT v FROM jsonb_array_elements(x->'reviews') v LOOP
      SELECT * INTO u FROM import_items WHERE import_repo_id = irid AND kind = 'review' AND source_id = y->>'id';
      IF u.row_id IS NULL THEN
        u.row_id := gen_random_uuid();
        INSERT INTO pull_reviews (id, issue_id, repo_id, state, body, commit_sha, submitted_at, imported)
        VALUES (u.row_id, t.row_id, r.repo_id, y->>'state', y->>'body', y->>'commit', (y->>'at')::timestamptz, true);
      ELSIF u.changed_at IS DISTINCT FROM (y->>'updated_at')::timestamptz THEN
        UPDATE pull_reviews SET body = y->>'body' WHERE id = u.row_id;
      END IF;
      UPDATE pull_reviews SET state = y->>'state', commit_sha = y->>'commit', submitted_at = (y->>'at')::timestamptz,
        import_author_id = hagane_import_identity(r.import_id, y->'author', now_at), dismissed_at = (y->>'dismissed_at')::timestamptz,
        import_dismissed_by = hagane_import_identity(r.import_id, y->'dismissed_by', now_at), dismiss_message = coalesce(y->>'dismiss_message', '')
      WHERE id = u.row_id;
      INSERT INTO import_items (import_repo_id, kind, source_id, row_id, number, changed_at, reactions, run)
      VALUES (irid, 'review', y->>'id', u.row_id, t.number, (y->>'updated_at')::timestamptz, (y->>'reactions')::int, r.run)
      ON CONFLICT (import_repo_id, kind, source_id) DO UPDATE SET run = r.run, reactions = excluded.reactions, changed_at = excluded.changed_at,
        linked = import_items.linked AND import_items.changed_at = excluded.changed_at;
    END LOOP;

    FOR y IN SELECT v FROM jsonb_array_elements(x->'lines') v LOOP
      SELECT * INTO u FROM import_items WHERE import_repo_id = irid AND kind = 'line' AND source_id = y->>'id';
      SELECT row_id INTO vid FROM import_items WHERE import_repo_id = irid AND kind = 'review' AND source_id = y->>'review';
      SELECT row_id INTO root_ FROM import_items WHERE import_repo_id = irid AND kind = 'line' AND source_id = y->>'root';
      IF u.row_id IS NULL THEN
        u.row_id := gen_random_uuid();
        INSERT INTO pull_review_comments (id, issue_id, repo_id, path, line, side, commit_sha, body, created_at, updated_at)
        VALUES (u.row_id, t.row_id, r.repo_id, y->>'path', (y->>'line')::int, y->>'side', y->>'commit', y->>'body', (y->>'created_at')::timestamptz, (y->>'updated_at')::timestamptz);
      ELSIF u.changed_at IS DISTINCT FROM (y->>'updated_at')::timestamptz THEN
        UPDATE pull_review_comments SET body = y->>'body' WHERE id = u.row_id;
      END IF;
      UPDATE pull_review_comments SET review_id = vid, in_reply_to = root_, import_author_id = hagane_import_identity(r.import_id, y->'author', now_at),
        path = y->>'path', line = (y->>'line')::int, start_line = (y->>'start_line')::int, side = y->>'side', commit_sha = y->>'commit', diff_hunk = y->>'hunk',
        created_at = (y->>'created_at')::timestamptz, updated_at = (y->>'updated_at')::timestamptz,
        edited_at = nullif((y->>'updated_at')::timestamptz, (y->>'created_at')::timestamptz),
        resolved_at = (y->>'resolved_at')::timestamptz, import_resolved_by = hagane_import_identity(r.import_id, y->'resolved_by', now_at)
      WHERE id = u.row_id;
      INSERT INTO import_items (import_repo_id, kind, source_id, row_id, number, changed_at, reactions, run)
      VALUES (irid, 'line', y->>'id', u.row_id, t.number, (y->>'updated_at')::timestamptz, (y->>'reactions')::int, r.run)
      ON CONFLICT (import_repo_id, kind, source_id) DO UPDATE SET run = r.run, reactions = excluded.reactions, changed_at = excluded.changed_at,
        linked = import_items.linked AND import_items.changed_at = excluded.changed_at;
    END LOOP;
    UPDATE import_items SET reviews = (x->>'review_count')::int, lines = (x->>'line_count')::int WHERE import_repo_id = irid AND kind = 'issue' AND source_id = t.source_id;
  END LOOP;
  UPDATE import_repos SET cursor = cursor_, attempts = 1, last_error = '', updated_at = now_at WHERE id = irid;
  RETURN true;
END $$;

-- A page of timelines, and the cursor after it: [{key, events: [{kind, at,
-- by, data, review}]}], the oldest first. A merge and the reviews come from
-- what is here already. Everything on an issue that is being imported is
-- the import's, so the whole is written anew.
CREATE FUNCTION hagane_import_events(irid uuid, held uuid, rows_ jsonb, cursor_ text, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held); x jsonb; iid uuid; p pulls;
BEGIN
  IF r.id IS NULL THEN RETURN false; END IF;
  FOR x IN SELECT v FROM jsonb_array_elements(rows_) v LOOP
    SELECT row_id INTO iid FROM import_items WHERE import_repo_id = irid AND kind = 'issue' AND source_id = x->>'key' AND number IS NOT NULL;
    CONTINUE WHEN NOT FOUND;
    SELECT * INTO p FROM pulls WHERE issue_id = iid;
    DELETE FROM issue_events WHERE issue_id = iid;
    INSERT INTO issue_events (issue_id, repo_id, kind, import_actor_id, data, at)
    SELECT iid, r.repo_id, e.kind, e.who, e.data, e.at FROM (
      SELECT v->>'kind' AS kind, hagane_import_identity(r.import_id, v->'by', now_at) AS who, (v->>'at')::timestamptz AS at, n AS ord,
        (v->'data') || CASE WHEN k.row_id IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('review_id', k.row_id) END AS data
      FROM jsonb_array_elements(x->'events') WITH ORDINALITY AS a(v, n)
      LEFT JOIN import_items k ON k.import_repo_id = irid AND k.kind = 'review' AND k.source_id = v->>'review'
      -- Merging closes: GitHub tells both, and here it is one.
      WHERE NOT (v->>'kind' = 'closed' AND p.merged_at IS NOT NULL AND (v->>'at')::timestamptz > p.merged_at - interval '5 seconds')
      UNION ALL
      SELECT 'merged', p.import_merged_by, p.merged_at, 0, jsonb_build_object('sha', p.merge_commit_sha, 'base', p.base_ref) WHERE p.merged_at IS NOT NULL
      UNION ALL
      -- One that says nothing itself only held replies to another's thread.
      SELECT 'reviewed', w.import_author_id, w.submitted_at, 0, jsonb_build_object('review_id', w.id, 'state', w.state, 'commit_sha', w.commit_sha)
      FROM pull_reviews w WHERE w.issue_id = iid AND (w.state <> 'commented' OR w.body <> '' OR w.dismissed_at IS NOT NULL
        OR EXISTS (SELECT 1 FROM pull_review_comments c WHERE c.review_id = w.id AND c.in_reply_to IS NULL))
    ) e ORDER BY e.at, e.ord;
  END LOOP;
  UPDATE import_repos SET cursor = cursor_, attempts = 1, last_error = '', updated_at = now_at WHERE id = irid;
  RETURN true;
END $$;

-- The numbers of the open pull requests, whose heads have to be here.
CREATE FUNCTION hagane_import_open_pulls(irid uuid, held uuid) RETURNS bigint[]
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN ARRAY(SELECT i.number FROM pulls p JOIN issues i ON i.id = p.issue_id
    WHERE p.repo_id = r.repo_id AND i.state = 'open' AND i.deleted_at IS NULL ORDER BY i.number);
END $$;

-- Who was asked for a review at the source, on pull requests the caller may see.
CREATE FUNCTION hagane_import_pull_reviewers(ids uuid[]) RETURNS TABLE (issue_id uuid, identity_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT a.issue_id, a.identity_id FROM import_reviewers a JOIN import_identities i ON i.id = a.identity_id JOIN pulls p ON p.issue_id = a.issue_id
  WHERE a.issue_id = ANY(ids) AND 'repo.pulls.read' = ANY(hagane_request_repo_perms(p.repo_id)) ORDER BY lower(i.login)
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_import_progress(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_progress(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_nodes(uuid, uuid, boolean, bigint, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_nodes(uuid, uuid, boolean, bigint, int) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_pulls(uuid, uuid, jsonb, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_pulls(uuid, uuid, jsonb, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_events(uuid, uuid, jsonb, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_events(uuid, uuid, jsonb, text, timestamptz) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_open_pulls(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_open_pulls(uuid, uuid) TO hagane_app;
REVOKE ALL ON FUNCTION hagane_import_pull_reviewers(uuid[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_pull_reviewers(uuid[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_import_pull_reviewers(uuid[]);
DROP FUNCTION hagane_import_open_pulls(uuid, uuid);
DROP FUNCTION hagane_import_events(uuid, uuid, jsonb, text, timestamptz);
DROP FUNCTION hagane_import_pulls(uuid, uuid, jsonb, text, timestamptz);
DROP FUNCTION hagane_import_nodes(uuid, uuid, boolean, bigint, int);
DROP FUNCTION hagane_import_progress(uuid, uuid);
DELETE FROM import_items WHERE kind IN ('review', 'line');
-- What only an import has: none of it can stand without its columns.
DELETE FROM issues i USING pulls p WHERE p.issue_id = i.id AND p.imported;
DELETE FROM issue_events WHERE import_actor_id IS NOT NULL;
-- +goose StatementBegin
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
CREATE OR REPLACE FUNCTION hagane_import_gone(irid uuid, held uuid, source text, now_at timestamptz) RETURNS boolean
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
CREATE OR REPLACE FUNCTION hagane_import_unlinked(irid uuid, held uuid, lim int) RETURNS TABLE (key text, number bigint, body text)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE r import_repos := hagane_import_held(irid, held);
BEGIN
  RETURN QUERY SELECT t.kind || ' ' || t.source_id, t.number, coalesce(i.body, c.body) FROM import_items t
  LEFT JOIN issues i ON t.kind = 'issue' AND i.id = t.row_id LEFT JOIN issue_comments c ON t.kind = 'comment' AND c.id = t.row_id
  WHERE t.import_repo_id = r.id AND t.kind IN ('issue', 'comment') AND NOT t.linked LIMIT lim;
END $$;
CREATE OR REPLACE FUNCTION hagane_import_link(irid uuid, held uuid, rows_ jsonb, now_at timestamptz) RETURNS boolean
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_import_progress(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_import_progress(uuid, uuid) TO hagane_app;
DROP TABLE import_reviewers;
UPDATE import_repos SET phase = 'git' WHERE phase IN ('pulls', 'events');
ALTER TABLE import_repos DROP CONSTRAINT import_repos_phase_check;
ALTER TABLE import_repos ADD CONSTRAINT import_repos_phase_check
    CHECK (phase IN ('repo', 'git', 'labels', 'issues', 'comments', 'reactions', 'refs', 'scan'));
DROP INDEX import_items_unlinked;
ALTER TABLE import_items DROP CONSTRAINT import_items_kind_check, DROP COLUMN reviews, DROP COLUMN lines;
ALTER TABLE import_items ADD CONSTRAINT import_items_kind_check CHECK (kind IN ('label', 'milestone', 'issue', 'comment'));
CREATE INDEX import_items_unlinked ON import_items (import_repo_id) WHERE NOT linked AND kind IN ('issue', 'comment');
ALTER TABLE issue_events DROP COLUMN import_actor_id;
ALTER TABLE pull_review_comments DROP COLUMN import_author_id, DROP COLUMN import_resolved_by, DROP COLUMN diff_hunk;
ALTER TABLE pull_reviews DROP COLUMN imported, DROP COLUMN import_author_id, DROP COLUMN import_dismissed_by;
ALTER TABLE pulls DROP COLUMN imported, DROP COLUMN import_head_repo, DROP COLUMN import_merged_by;
