-- +goose Up
-- Confidential comments (docs/design/confidential-issues.md, P3): a comment
-- that only some of an issue's readers see, as GitLab's internal notes. They
-- are those who hold repo.issues.confidential.read and the comment's author.
-- The issue's own author and assignees aren't, unless they wrote it. The
-- flag is set when the comment is written, and never taken off.
ALTER TABLE issue_comments ADD COLUMN confidential boolean NOT NULL DEFAULT false;

-- +goose StatementBegin
-- Whether p, with credential c (null: p's own permissions), sees a
-- confidential comment in repo rid, written by author (or for behalf). As
-- with an issue, a narrowed credential must name the permission even for its
-- owner's own comment, and an agent holds it only when its credential does.
CREATE FUNCTION hagane_sees_confidential_comment(p uuid, c uuid, rid uuid, author uuid, behalf uuid) RETURNS boolean
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE perms text[] := hagane_effective_repo_perms(p, c, rid);
BEGIN
  IF NOT coalesce('repo.issues.read' = ANY(perms), false) THEN RETURN false; END IF;
  IF 'repo.issues.confidential.read' = ANY(perms) THEN RETURN true; END IF;
  RETURN coalesce(author = p OR behalf = p, false) AND hagane_own_confidential(p, c, rid, false);
END $$;

-- The same for the request.
CREATE FUNCTION hagane_request_sees_confidential_comment(rid uuid, author uuid, behalf uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT hagane_sees_confidential_comment(hagane_current_principal(), hagane_current_credential(), rid, author, behalf)
$$;

-- Whether confidentiality lets the request see comment cid. Whether it sees
-- the comment's issue is the caller's to check.
CREATE FUNCTION hagane_sees_comment(cid uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM issue_comments x WHERE x.id = cid
    AND (NOT x.confidential OR hagane_request_sees_confidential_comment(x.repo_id, x.author_id, x.on_behalf_of)))
$$;

-- Once confidential, always: an edit, or an import's sync, can't publish it.
CREATE FUNCTION hagane_comment_stays_confidential() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF OLD.confidential AND NOT NEW.confidential THEN
    RAISE EXCEPTION 'a confidential comment stays confidential' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_sees_confidential_comment(uuid, uuid, uuid, uuid, uuid) FROM PUBLIC;
REVOKE ALL ON FUNCTION hagane_request_sees_confidential_comment(uuid, uuid, uuid), hagane_sees_comment(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_request_sees_confidential_comment(uuid, uuid, uuid), hagane_sees_comment(uuid) TO hagane_app;

CREATE TRIGGER issue_comments_confidential BEFORE UPDATE OF confidential ON issue_comments
  FOR EACH ROW EXECUTE FUNCTION hagane_comment_stays_confidential();
-- issues.comments counts the ordinary ones only, which everyone sees.
DROP TRIGGER issue_comments_count ON issue_comments;
CREATE TRIGGER issue_comments_count AFTER INSERT OR DELETE OR UPDATE OF deleted_at, confidential ON issue_comments
  FOR EACH ROW EXECUTE FUNCTION hagane_issue_comment_count();

DROP POLICY issue_comments_read ON issue_comments;
CREATE POLICY issue_comments_read ON issue_comments FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id)
    AND (NOT confidential OR hagane_request_sees_confidential_comment(repo_id, author_id, on_behalf_of)));
DROP POLICY issue_comments_update ON issue_comments;
CREATE POLICY issue_comments_update ON issue_comments FOR UPDATE TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id)
    AND (NOT confidential OR hagane_request_sees_confidential_comment(repo_id, author_id, on_behalf_of)));
-- Who writes one must see it after: a token that doesn't name the
-- permission can't.
DROP POLICY issue_comments_insert ON issue_comments;
CREATE POLICY issue_comments_insert ON issue_comments FOR INSERT TO hagane_app
  WITH CHECK ('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_comments.issue_id AND i.repo_id = issue_comments.repo_id)
    AND (NOT confidential OR hagane_request_sees_confidential_comment(repo_id, author_id, on_behalf_of)));
DROP POLICY reactions_read ON reactions;
CREATE POLICY reactions_read ON reactions FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id)
    AND (comment_id IS NULL OR hagane_sees_comment(comment_id)));

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.hagane_issue_comment_count()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
DECLARE
  iid uuid := coalesce(NEW.issue_id, OLD.issue_id);
BEGIN
  UPDATE issues SET comments = (SELECT count(*) FROM issue_comments WHERE issue_id = iid AND deleted_at IS NULL AND NOT confidential)
  WHERE id = iid;
  RETURN NULL;
END $function$
;

CREATE OR REPLACE FUNCTION public.hagane_reads_thread(p uuid, iid uuid, part text, part_id uuid)
 RETURNS boolean
 LANGUAGE sql
 STABLE SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
  SELECT EXISTS (SELECT 1 FROM issues i JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
    JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
    WHERE i.id = iid AND i.deleted_at IS NULL AND hagane_reads_kind(hagane_effective_repo_perms(p, NULL, i.repo_id), i.kind)
      AND (NOT i.confidential OR hagane_sees_confidential(p, NULL, i.repo_id, i.id, i.author_id, i.on_behalf_of))
      -- A confidential comment is told only to those who see it.
      AND (part IS DISTINCT FROM 'comment' OR NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = part_id AND c.confidential
        AND NOT hagane_sees_confidential_comment(p, NULL, c.repo_id, c.author_id, c.on_behalf_of))))
$function$
;

CREATE OR REPLACE FUNCTION public.hagane_issue_referrers(target uuid)
 RETURNS TABLE(id uuid, at timestamp with time zone, pos bigint, actor_id uuid, import_actor_id uuid, data jsonb)
 LANGUAGE sql
 STABLE SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
  WITH x AS (
    SELECT DISTINCT ON (f.source_issue) f.*, s.repo_id AS srepo, s.number, s.title, s.kind, s.state
    FROM issue_refs f JOIN issues s ON s.id = f.source_issue AND s.deleted_at IS NULL
      AND (NOT s.confidential OR hagane_request_sees_confidential(s.repo_id, s.id, s.author_id, s.on_behalf_of))
    LEFT JOIN issue_comments c ON c.id = f.source_comment
    LEFT JOIN pull_review_comments l ON l.id = f.source_line
    WHERE f.target_issue = target AND hagane_sees_issue(target) AND c.deleted_at IS NULL AND l.deleted_at IS NULL
      AND (c.id IS NULL OR NOT c.confidential OR hagane_request_sees_confidential_comment(c.repo_id, c.author_id, c.on_behalf_of))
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
$function$
;

CREATE OR REPLACE FUNCTION public.hagane_email_take(now_at timestamp with time zone)
 RETURNS TABLE(id uuid, reason text, event text, actor text, part text, part_id uuid, text_ text, address text, token uuid, issue_id uuid, owner text, repo text, number bigint, kind text, title text, confidential boolean)
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
DECLARE q email_queue; i issues; r repos; o orgs; addr text; tok uuid; full_ boolean;
BEGIN
  PERFORM hagane_worker_only();
  -- One at a time, so two servers don't each take part of a message.
  PERFORM pg_advisory_xact_lock(hashtext('hagane_email_take'));
  LOOP
    SELECT e.* INTO q FROM email_queue e WHERE e.due_at <= now_at ORDER BY e.due_at, e.seq LIMIT 1;
    IF NOT FOUND THEN RETURN; END IF;
    SELECT x.* INTO i FROM issues x WHERE x.id = q.issue_id;
    SELECT x.* INTO r FROM repos x WHERE x.id = i.repo_id;
    SELECT x.* INTO o FROM orgs x WHERE x.id = r.org_id;
    addr := hagane_email_address(q.principal_id, o.id);
    IF addr = '' OR q.attempts >= 8
       OR NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = q.principal_id AND p.deleted_at IS NULL)
       OR NOT EXISTS (SELECT 1 FROM notifications n WHERE n.principal_id = q.principal_id AND n.issue_id = i.id AND n.state = 'unread')
       OR EXISTS (SELECT 1 FROM issue_subscriptions s WHERE s.principal_id = q.principal_id AND s.issue_id = i.id AND s.level = 'muted')
       OR NOT hagane_reads_thread(q.principal_id, i.id, '', NULL) THEN
      DELETE FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id;
      CONTINUE;
    END IF;
    DELETE FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id
      AND (NOT hagane_reads_thread(q.principal_id, i.id, e.part, e.part_id)
        OR e.part = 'comment' AND NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = e.part_id AND c.deleted_at IS NULL)
        OR e.part = 'line' AND NOT EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = e.part_id AND l.deleted_at IS NULL AND NOT l.pending)
        OR e.part = 'review' AND NOT EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = e.part_id AND v.state <> 'pending'));
    IF NOT EXISTS (SELECT 1 FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id) THEN CONTINUE; END IF;
    UPDATE email_queue e SET attempts = q.attempts + 1, due_at = now_at + interval '5 minutes' * (1 << q.attempts)
    WHERE e.principal_id = q.principal_id AND e.issue_id = i.id;
    INSERT INTO email_unsubscribes AS u (principal_id, issue_id) VALUES (q.principal_id, i.id)
    ON CONFLICT ON CONSTRAINT email_unsubscribes_principal_id_issue_id_key DO UPDATE SET issue_id = excluded.issue_id
    RETURNING u.token INTO tok;
    -- The title and the text leave the database only when they may be sent.
    full_ := o.email_content = 'full' AND NOT i.confidential;
    RETURN QUERY SELECT e.id, e.reason, e.event, coalesce((SELECT a.login FROM principals a WHERE a.id = e.actor_id), ''), e.part, e.part_id,
      CASE WHEN NOT full_ THEN ''
        WHEN e.part = 'comment' THEN (SELECT CASE WHEN c.confidential THEN '' ELSE c.body END FROM issue_comments c WHERE c.id = e.part_id)
        WHEN e.part = 'line' THEN (SELECT l.body FROM pull_review_comments l WHERE l.id = e.part_id)
        WHEN e.part = 'review' THEN (SELECT v.body FROM pull_reviews v WHERE v.id = e.part_id)
        WHEN e.event IN ('issue.opened', 'pull.opened', 'issue.edited', 'pull.edited') THEN i.body
        ELSE '' END,
      addr, tok, i.id, o.login, r.name, i.number::bigint, i.kind, CASE WHEN full_ THEN i.title ELSE '' END, i.confidential
    FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id ORDER BY e.seq;
    RETURN;
  END LOOP;
END $function$
;

CREATE OR REPLACE FUNCTION public.hagane_search_docs(shard_ integer, ids uuid[])
 RETURNS TABLE(id uuid, repo_id uuid, number bigint, kind text, title text, body text, comment_text text, state text, author_id uuid, assignees uuid[], labels text[], merged boolean, draft boolean, comments integer, created_at timestamp with time zone, updated_at timestamp with time zone, confidential boolean, on_behalf_of uuid)
 LANGUAGE plpgsql
 STABLE SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
DECLARE n integer := (SELECT x.shards FROM search_index x);
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT i.id, i.repo_id, i.number, i.kind, i.title, left(i.body, 20000),
    coalesce((SELECT left(string_agg(left(c.body, 20000), E'\n\n' ORDER BY c.created_at, c.pos), 1000000)
              FROM issue_comments c WHERE c.issue_id = i.id AND c.deleted_at IS NULL AND NOT c.confidential), ''),
    i.state, i.author_id,
    ARRAY(SELECT a.principal_id FROM issue_assignees a WHERE a.issue_id = i.id),
    ARRAY(SELECT lower(l.name) FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = i.id),
    p.merged_at IS NOT NULL, coalesce(p.draft, false), i.comments, i.created_at, i.updated_at, i.confidential, i.on_behalf_of
  FROM issues i LEFT JOIN pulls p ON p.issue_id = i.id
  WHERE i.id = ANY(ids) AND i.deleted_at IS NULL AND (i.kind = 'issue' OR p.issue_id IS NOT NULL)
    AND hagane_search_shard(i.repo_id, n) = shard_;
END $function$
;

CREATE OR REPLACE FUNCTION public.hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean, repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean, off_ integer, lim_ integer, only_ uuid[], confidential_ boolean, parent_ uuid, has_sub_ boolean, blocked_ boolean, blocking_ boolean, types_ text[], fields_ jsonb, project_ uuid)
 RETURNS TABLE(id uuid, score double precision, total integer)
 LANGUAGE plpgsql
 STABLE SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
DECLARE
  ids uuid[];
  pull_ids uuid[];
BEGIN
  SELECT coalesce(array_agg(r.id), '{}'), coalesce(array_agg(r.id) FILTER (WHERE 'repo.pulls.read' = ANY(rp.perms)), '{}')
  INTO ids, pull_ids
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_));
  IF cardinality(ids) = 0 OR (project_ IS NOT NULL AND NOT 'project.read' = ANY(hagane_request_project_perms(project_))) THEN
    RETURN;
  END IF;
  RETURN QUERY EXECUTE $q$
  WITH q AS MATERIALIZED (SELECT websearch_to_tsquery('simple', $1) AS tsq),
  matched AS (
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NULL AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NOT NULL AND i.id = ANY($15) AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 <> '' AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
      AND hagane_issue_search(i.title, i.body) @@ websearch_to_tsquery('simple', $1)
    UNION
    SELECT c.issue_id FROM issue_comments c
    WHERE $1 <> '' AND c.deleted_at IS NULL AND NOT c.confidential AND c.repo_id = ANY($13)
      AND hagane_comment_search(c.body) @@ websearch_to_tsquery('simple', $1)
  ),
  hits AS (
    SELECT i.id, i.number, i.created_at, i.updated_at, i.comments, lower(o.login) AS owner, lower(r.name) AS name,
           CASE WHEN $1 = '' THEN 0 ELSE ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q)) END::float8 AS score
    FROM matched m
    JOIN issues i ON i.id = m.id AND i.deleted_at IS NULL AND i.repo_id = ANY($13) AND ($15 IS NULL OR i.id = ANY($15))
    JOIN repos r ON r.id = i.repo_id
    JOIN orgs o ON o.id = r.org_id
    LEFT JOIN pulls p ON p.issue_id = i.id
    WHERE (i.kind = 'issue' OR (i.repo_id = ANY($14) AND p.issue_id IS NOT NULL))
      AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of))
      AND ($16 IS NULL OR i.confidential = $16)
      AND ($2 = '' OR i.kind = $2)
      AND ($3 = '' OR i.state = $3)
      AND ($4 IS NULL OR (p.merged_at IS NOT NULL) = $4)
      AND ($5 IS NULL OR p.draft = $5)
      AND ($6 IS NULL OR i.author_id = $6)
      AND ($7 IS NULL OR EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = $7))
      AND (cardinality($8) = 0 OR (
        SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
        WHERE il.issue_id = i.id AND lower(l.name) = ANY($8)) = cardinality($8))
      AND ($17 IS NULL OR i.parent_id = $17)
      AND (NOT $18 OR EXISTS (SELECT 1 FROM issues c WHERE c.parent_id = i.id AND c.deleted_at IS NULL AND hagane_reads_issue(c.id)))
      AND (NOT $19 OR EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.source_id
        WHERE l.target_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id)))
      AND (NOT $20 OR (i.state = 'open' AND EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.target_id
        WHERE l.source_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id))))
      AND (cardinality($21) = 0 OR EXISTS (SELECT 1 FROM issue_types t WHERE t.id = i.type_id AND lower(t.name) = ANY($21)))
      AND ($22 IS NULL OR hagane_issue_fields_match(i.id, $22))
      AND ($23 IS NULL OR EXISTS (SELECT 1 FROM project_items pi WHERE pi.project_id = $23 AND pi.issue_id = i.id))
  )
  SELECT h.id, h.score, (count(*) OVER ())::integer
  FROM hits h
  ORDER BY
    CASE WHEN $9 = 'best-match' THEN h.score END DESC,
    CASE WHEN $9 = 'created' AND $10 THEN h.created_at END DESC,
    CASE WHEN $9 = 'created' AND NOT $10 THEN h.created_at END ASC,
    CASE WHEN $9 = 'updated' AND $10 THEN h.updated_at END DESC,
    CASE WHEN $9 = 'updated' AND NOT $10 THEN h.updated_at END ASC,
    CASE WHEN $9 = 'comments' AND $10 THEN h.comments END DESC,
    CASE WHEN $9 = 'comments' AND NOT $10 THEN h.comments END ASC,
    h.created_at DESC, h.number DESC, h.owner, h.name
  LIMIT $12 OFFSET $11
  $q$ USING text_, kind_, state_, merged_, draft_, author_, assignee_, labels_, sort_, descending_, off_, lim_, ids, pull_ids, only_,
    confidential_, parent_, coalesce(has_sub_, false), coalesce(blocked_, false), coalesce(blocking_, false),
    coalesce(types_, '{}'), fields_, project_;
END $function$
;

CREATE OR REPLACE FUNCTION public.hagane_import_comments(irid uuid, held uuid, rows_ jsonb, cursor_ text, now_at timestamp with time zone)
 RETURNS boolean
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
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
      INSERT INTO issue_comments (id, issue_id, repo_id, import_author_id, body, created_at, updated_at, edited_at, confidential)
      VALUES (cid, iid, r.repo_id, hagane_import_identity(r.import_id, x->'author', now_at), x->>'body', (x->>'created_at')::timestamptz,
        (x->>'updated_at')::timestamptz, nullif((x->>'updated_at')::timestamptz, (x->>'created_at')::timestamptz),
        coalesce((x->>'confidential')::boolean, false));
    ELSIF t.changed_at IS DISTINCT FROM (x->>'updated_at')::timestamptz THEN
      UPDATE issue_comments SET import_author_id = hagane_import_identity(r.import_id, x->'author', now_at), body = x->>'body',
        updated_at = (x->>'updated_at')::timestamptz, edited_at = nullif((x->>'updated_at')::timestamptz, (x->>'created_at')::timestamptz),
        -- Never made public again by a sync.
        confidential = confidential OR coalesce((x->>'confidential')::boolean, false)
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
END $function$
;
-- +goose StatementEnd

-- +goose Down
DROP POLICY reactions_read ON reactions;
CREATE POLICY reactions_read ON reactions FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id));
DROP POLICY issue_comments_insert ON issue_comments;
CREATE POLICY issue_comments_insert ON issue_comments FOR INSERT TO hagane_app
  WITH CHECK ('repo.issues.create' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_comments.issue_id AND i.repo_id = issue_comments.repo_id));
DROP POLICY issue_comments_update ON issue_comments;
CREATE POLICY issue_comments_update ON issue_comments FOR UPDATE TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id));
DROP POLICY issue_comments_read ON issue_comments;
CREATE POLICY issue_comments_read ON issue_comments FOR SELECT TO hagane_app
  USING ('repo.issues.read' = ANY(hagane_request_repo_perms(repo_id)) AND hagane_sees_issue(issue_id));
DROP TRIGGER issue_comments_count ON issue_comments;
CREATE TRIGGER issue_comments_count AFTER INSERT OR DELETE OR UPDATE OF deleted_at ON issue_comments
  FOR EACH ROW EXECUTE FUNCTION hagane_issue_comment_count();
DROP TRIGGER issue_comments_confidential ON issue_comments;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.hagane_issue_comment_count()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
DECLARE
  iid uuid := coalesce(NEW.issue_id, OLD.issue_id);
BEGIN
  UPDATE issues SET comments = (SELECT count(*) FROM issue_comments WHERE issue_id = iid AND deleted_at IS NULL)
  WHERE id = iid;
  RETURN NULL;
END $function$
;

CREATE OR REPLACE FUNCTION public.hagane_reads_thread(p uuid, iid uuid, part text, part_id uuid)
 RETURNS boolean
 LANGUAGE sql
 STABLE SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
  SELECT EXISTS (SELECT 1 FROM issues i JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL
    JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
    WHERE i.id = iid AND i.deleted_at IS NULL AND hagane_reads_kind(hagane_effective_repo_perms(p, NULL, i.repo_id), i.kind)
      AND (NOT i.confidential OR hagane_sees_confidential(p, NULL, i.repo_id, i.id, i.author_id, i.on_behalf_of)))
$function$
;

CREATE OR REPLACE FUNCTION public.hagane_issue_referrers(target uuid)
 RETURNS TABLE(id uuid, at timestamp with time zone, pos bigint, actor_id uuid, import_actor_id uuid, data jsonb)
 LANGUAGE sql
 STABLE SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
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
$function$
;

CREATE OR REPLACE FUNCTION public.hagane_email_take(now_at timestamp with time zone)
 RETURNS TABLE(id uuid, reason text, event text, actor text, part text, part_id uuid, text_ text, address text, token uuid, issue_id uuid, owner text, repo text, number bigint, kind text, title text, confidential boolean)
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
DECLARE q email_queue; i issues; r repos; o orgs; addr text; tok uuid; full_ boolean;
BEGIN
  PERFORM hagane_worker_only();
  -- One at a time, so two servers don't each take part of a message.
  PERFORM pg_advisory_xact_lock(hashtext('hagane_email_take'));
  LOOP
    SELECT e.* INTO q FROM email_queue e WHERE e.due_at <= now_at ORDER BY e.due_at, e.seq LIMIT 1;
    IF NOT FOUND THEN RETURN; END IF;
    SELECT x.* INTO i FROM issues x WHERE x.id = q.issue_id;
    SELECT x.* INTO r FROM repos x WHERE x.id = i.repo_id;
    SELECT x.* INTO o FROM orgs x WHERE x.id = r.org_id;
    addr := hagane_email_address(q.principal_id, o.id);
    IF addr = '' OR q.attempts >= 8
       OR NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = q.principal_id AND p.deleted_at IS NULL)
       OR NOT EXISTS (SELECT 1 FROM notifications n WHERE n.principal_id = q.principal_id AND n.issue_id = i.id AND n.state = 'unread')
       OR EXISTS (SELECT 1 FROM issue_subscriptions s WHERE s.principal_id = q.principal_id AND s.issue_id = i.id AND s.level = 'muted')
       OR NOT hagane_reads_thread(q.principal_id, i.id, '', NULL) THEN
      DELETE FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id;
      CONTINUE;
    END IF;
    DELETE FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id
      AND (NOT hagane_reads_thread(q.principal_id, i.id, e.part, e.part_id)
        OR e.part = 'comment' AND NOT EXISTS (SELECT 1 FROM issue_comments c WHERE c.id = e.part_id AND c.deleted_at IS NULL)
        OR e.part = 'line' AND NOT EXISTS (SELECT 1 FROM pull_review_comments l WHERE l.id = e.part_id AND l.deleted_at IS NULL AND NOT l.pending)
        OR e.part = 'review' AND NOT EXISTS (SELECT 1 FROM pull_reviews v WHERE v.id = e.part_id AND v.state <> 'pending'));
    IF NOT EXISTS (SELECT 1 FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id) THEN CONTINUE; END IF;
    UPDATE email_queue e SET attempts = q.attempts + 1, due_at = now_at + interval '5 minutes' * (1 << q.attempts)
    WHERE e.principal_id = q.principal_id AND e.issue_id = i.id;
    INSERT INTO email_unsubscribes AS u (principal_id, issue_id) VALUES (q.principal_id, i.id)
    ON CONFLICT ON CONSTRAINT email_unsubscribes_principal_id_issue_id_key DO UPDATE SET issue_id = excluded.issue_id
    RETURNING u.token INTO tok;
    -- The title and the text leave the database only when they may be sent.
    full_ := o.email_content = 'full' AND NOT i.confidential;
    RETURN QUERY SELECT e.id, e.reason, e.event, coalesce((SELECT a.login FROM principals a WHERE a.id = e.actor_id), ''), e.part, e.part_id,
      CASE WHEN NOT full_ THEN ''
        WHEN e.part = 'comment' THEN (SELECT c.body FROM issue_comments c WHERE c.id = e.part_id)
        WHEN e.part = 'line' THEN (SELECT l.body FROM pull_review_comments l WHERE l.id = e.part_id)
        WHEN e.part = 'review' THEN (SELECT v.body FROM pull_reviews v WHERE v.id = e.part_id)
        WHEN e.event IN ('issue.opened', 'pull.opened', 'issue.edited', 'pull.edited') THEN i.body
        ELSE '' END,
      addr, tok, i.id, o.login, r.name, i.number::bigint, i.kind, CASE WHEN full_ THEN i.title ELSE '' END, i.confidential
    FROM email_queue e WHERE e.principal_id = q.principal_id AND e.issue_id = i.id ORDER BY e.seq;
    RETURN;
  END LOOP;
END $function$
;

CREATE OR REPLACE FUNCTION public.hagane_search_docs(shard_ integer, ids uuid[])
 RETURNS TABLE(id uuid, repo_id uuid, number bigint, kind text, title text, body text, comment_text text, state text, author_id uuid, assignees uuid[], labels text[], merged boolean, draft boolean, comments integer, created_at timestamp with time zone, updated_at timestamp with time zone, confidential boolean, on_behalf_of uuid)
 LANGUAGE plpgsql
 STABLE SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
DECLARE n integer := (SELECT x.shards FROM search_index x);
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT i.id, i.repo_id, i.number, i.kind, i.title, left(i.body, 20000),
    coalesce((SELECT left(string_agg(left(c.body, 20000), E'\n\n' ORDER BY c.created_at, c.pos), 1000000)
              FROM issue_comments c WHERE c.issue_id = i.id AND c.deleted_at IS NULL), ''),
    i.state, i.author_id,
    ARRAY(SELECT a.principal_id FROM issue_assignees a WHERE a.issue_id = i.id),
    ARRAY(SELECT lower(l.name) FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = i.id),
    p.merged_at IS NOT NULL, coalesce(p.draft, false), i.comments, i.created_at, i.updated_at, i.confidential, i.on_behalf_of
  FROM issues i LEFT JOIN pulls p ON p.issue_id = i.id
  WHERE i.id = ANY(ids) AND i.deleted_at IS NULL AND (i.kind = 'issue' OR p.issue_id IS NOT NULL)
    AND hagane_search_shard(i.repo_id, n) = shard_;
END $function$
;

CREATE OR REPLACE FUNCTION public.hagane_search_issues(text_ text, kind_ text, state_ text, merged_ boolean, draft_ boolean, repos_ text[], orgs_ text[], author_ uuid, assignee_ uuid, labels_ text[], sort_ text, descending_ boolean, off_ integer, lim_ integer, only_ uuid[], confidential_ boolean, parent_ uuid, has_sub_ boolean, blocked_ boolean, blocking_ boolean, types_ text[], fields_ jsonb, project_ uuid)
 RETURNS TABLE(id uuid, score double precision, total integer)
 LANGUAGE plpgsql
 STABLE SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
DECLARE
  ids uuid[];
  pull_ids uuid[];
BEGIN
  SELECT coalesce(array_agg(r.id), '{}'), coalesce(array_agg(r.id) FILTER (WHERE 'repo.pulls.read' = ANY(rp.perms)), '{}')
  INTO ids, pull_ids
  FROM repos r JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  JOIN hagane_request_repos_perms(NULL) rp ON rp.repo_id = r.id
  WHERE r.deleted_at IS NULL AND 'repo.issues.read' = ANY(rp.perms)
    AND (cardinality(repos_) = 0 OR lower(o.login) || '/' || lower(r.name) = ANY(repos_))
    AND (cardinality(orgs_) = 0 OR lower(o.login) = ANY(orgs_));
  IF cardinality(ids) = 0 OR (project_ IS NOT NULL AND NOT 'project.read' = ANY(hagane_request_project_perms(project_))) THEN
    RETURN;
  END IF;
  RETURN QUERY EXECUTE $q$
  WITH q AS MATERIALIZED (SELECT websearch_to_tsquery('simple', $1) AS tsq),
  matched AS (
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NULL AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 = '' AND $15 IS NOT NULL AND i.id = ANY($15) AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
    UNION
    SELECT i.id FROM issues i
    WHERE $1 <> '' AND i.deleted_at IS NULL AND i.repo_id = ANY($13)
      AND hagane_issue_search(i.title, i.body) @@ websearch_to_tsquery('simple', $1)
    UNION
    SELECT c.issue_id FROM issue_comments c
    WHERE $1 <> '' AND c.deleted_at IS NULL AND c.repo_id = ANY($13)
      AND hagane_comment_search(c.body) @@ websearch_to_tsquery('simple', $1)
  ),
  hits AS (
    SELECT i.id, i.number, i.created_at, i.updated_at, i.comments, lower(o.login) AS owner, lower(r.name) AS name,
           CASE WHEN $1 = '' THEN 0 ELSE ts_rank(hagane_issue_search(i.title, i.body), (SELECT tsq FROM q)) END::float8 AS score
    FROM matched m
    JOIN issues i ON i.id = m.id AND i.deleted_at IS NULL AND i.repo_id = ANY($13) AND ($15 IS NULL OR i.id = ANY($15))
    JOIN repos r ON r.id = i.repo_id
    JOIN orgs o ON o.id = r.org_id
    LEFT JOIN pulls p ON p.issue_id = i.id
    WHERE (i.kind = 'issue' OR (i.repo_id = ANY($14) AND p.issue_id IS NOT NULL))
      AND (NOT i.confidential OR hagane_request_sees_confidential(i.repo_id, i.id, i.author_id, i.on_behalf_of))
      AND ($16 IS NULL OR i.confidential = $16)
      AND ($2 = '' OR i.kind = $2)
      AND ($3 = '' OR i.state = $3)
      AND ($4 IS NULL OR (p.merged_at IS NOT NULL) = $4)
      AND ($5 IS NULL OR p.draft = $5)
      AND ($6 IS NULL OR i.author_id = $6)
      AND ($7 IS NULL OR EXISTS (SELECT 1 FROM issue_assignees a WHERE a.issue_id = i.id AND a.principal_id = $7))
      AND (cardinality($8) = 0 OR (
        SELECT count(DISTINCT lower(l.name)) FROM issue_labels il JOIN labels l ON l.id = il.label_id
        WHERE il.issue_id = i.id AND lower(l.name) = ANY($8)) = cardinality($8))
      AND ($17 IS NULL OR i.parent_id = $17)
      AND (NOT $18 OR EXISTS (SELECT 1 FROM issues c WHERE c.parent_id = i.id AND c.deleted_at IS NULL AND hagane_reads_issue(c.id)))
      AND (NOT $19 OR EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.source_id
        WHERE l.target_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id)))
      AND (NOT $20 OR (i.state = 'open' AND EXISTS (SELECT 1 FROM issue_links l JOIN issues b ON b.id = l.target_id
        WHERE l.source_id = i.id AND l.kind = 'blocks' AND b.state = 'open' AND hagane_reads_issue(b.id))))
      AND (cardinality($21) = 0 OR EXISTS (SELECT 1 FROM issue_types t WHERE t.id = i.type_id AND lower(t.name) = ANY($21)))
      AND ($22 IS NULL OR hagane_issue_fields_match(i.id, $22))
      AND ($23 IS NULL OR EXISTS (SELECT 1 FROM project_items pi WHERE pi.project_id = $23 AND pi.issue_id = i.id))
  )
  SELECT h.id, h.score, (count(*) OVER ())::integer
  FROM hits h
  ORDER BY
    CASE WHEN $9 = 'best-match' THEN h.score END DESC,
    CASE WHEN $9 = 'created' AND $10 THEN h.created_at END DESC,
    CASE WHEN $9 = 'created' AND NOT $10 THEN h.created_at END ASC,
    CASE WHEN $9 = 'updated' AND $10 THEN h.updated_at END DESC,
    CASE WHEN $9 = 'updated' AND NOT $10 THEN h.updated_at END ASC,
    CASE WHEN $9 = 'comments' AND $10 THEN h.comments END DESC,
    CASE WHEN $9 = 'comments' AND NOT $10 THEN h.comments END ASC,
    h.created_at DESC, h.number DESC, h.owner, h.name
  LIMIT $12 OFFSET $11
  $q$ USING text_, kind_, state_, merged_, draft_, author_, assignee_, labels_, sort_, descending_, off_, lim_, ids, pull_ids, only_,
    confidential_, parent_, coalesce(has_sub_, false), coalesce(blocked_, false), coalesce(blocking_, false),
    coalesce(types_, '{}'), fields_, project_;
END $function$
;

CREATE OR REPLACE FUNCTION public.hagane_import_comments(irid uuid, held uuid, rows_ jsonb, cursor_ text, now_at timestamp with time zone)
 RETURNS boolean
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'public', 'pg_temp'
AS $function$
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
END $function$
;
-- +goose StatementEnd

DROP FUNCTION hagane_comment_stays_confidential();
DROP FUNCTION hagane_sees_comment(uuid);
DROP FUNCTION hagane_request_sees_confidential_comment(uuid, uuid, uuid);
DROP FUNCTION hagane_sees_confidential_comment(uuid, uuid, uuid, uuid, uuid);
ALTER TABLE issue_comments DROP COLUMN confidential;
UPDATE issues i SET comments = (SELECT count(*) FROM issue_comments c WHERE c.issue_id = i.id AND c.deleted_at IS NULL)
WHERE i.comments <> (SELECT count(*) FROM issue_comments c WHERE c.issue_id = i.id AND c.deleted_at IS NULL);
